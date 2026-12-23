#!/usr/bin/env bash
# Runs the flash1-dev matching engine benchmark against the matching core
# (cmd/harness-adapter) and reference engines on one machine.
#
#   scripts/harness.sh setup DIR              clone and build everything in DIR
#   scripts/harness.sh cases DIR OUT          conformance cases, into OUT
#   scripts/harness.sh audit DIR OUT          state audits of the five scenarios
#   scripts/harness.sh perf DIR OUT FROM TO   perf rounds FROM to TO, into OUT
#   scripts/harness.sh seeds DIR OUT N|all|@FILE  published seeds, into OUT/seeds
#   scripts/harness.sh seed-audits DIR OUT JSON   state audits of a seeds run
#   scripts/harness.sh summary OUT            medians and worst cases of OUT
#
# The environment chooses the engines and tools:
#   ENGINES      default "matching-engine liquibook cpptrader geseq"; also
#                kautenja and matching-engine-single, this engine with one
#                message per call (bench-results/harness/adapter/no-batch.diff)
#   CC, CXX      the compilers of the benchmark's harness and generator,
#                default clang and clang++; the reference adapters are built
#                by the benchmark's scripts with the g++ first on PATH
#   JOBS         parallel builds and seed runs, default 2
#   SAMPLE_SEED  the draw of `seeds N`, default 20261205 (D054)
#   HARNESS_FLAGS  further flags of the harness for audit and perf, such as
#                `--matcher-core 4 --drainer-core 5`, default 2 and 3
#
# setup clones the benchmark at a pinned commit and builds its harness and
# generator, Liquibook (the state audit's baseline) and every engine in
# ENGINES: the reference engines with the benchmark's own build scripts,
# which pin their commits, and this repository's adapter. It needs git,
# cmake, g++, Go, python3, patch, the Boost headers (the harness's
# transport) and, for CppTrader, the {fmt} library that CppCommon includes.
# It also writes the 34 cases of the benchmark's
# scripts/conformance_check.py as workload files.
#
# cases runs every case with every engine and writes each canonical report
# stream to DIR/canonical/ENGINE/CASE.txt, then runs the state audit, which
# compares the queried book with Liquibook's at 64 messages the harness
# picks at random (at every message of a shorter case), for every engine
# but Liquibook (its own audit needs QuantCup, which is not built).
# OUT/conformance.txt lists, per case, whether the references (Liquibook
# and every engine in ENGINES not named matching-engine*) agree, whether
# each matching-engine* engine matches Liquibook, and each audit's
# verdict. The cases have no published hash, so the harness calls their
# runs INVALID; the canonical output and the audit verdict are what count.
#
# audit runs the state audit of every engine but Liquibook on the five
# scenarios at seed 23, into OUT/audits/ENGINE-SCENARIO.txt, ended by the
# harness's exit code, with the result JSON the harness wrote beside it.
#
# perf runs each engine on each of the five scenarios once per round, at
# the canonical seed 23, starting each round one engine later, and keeps
# the harness output in OUT/runs/ENGINE/SCENARIO/ROUND.txt, ended by the
# harness's exit code, with the result JSON beside it, a line per run
# in OUT/runs.txt (ENGINE/SCENARIO/ROUND and its UTC start and end, which
# scripts/hostcpu.py reads), and what the builds were made from in
# OUT/versions.txt: for this repository's adapters, the commit and Go
# version that go build stamped into them, and whether the tree had
# uncommitted changes. Rounds can be run in several calls.
#
# seeds runs the benchmark's scripts/validate_seeds.py for every engine in
# ENGINES with --fail-fast, JOBS jobs and GOMAXPROCS=2: on N seeds drawn
# with SAMPLE_SEED (OUT/seeds/ENGINE-N.json), on the seeds listed in FILE
# (OUT/seeds/ENGINE-NAME.json, NAME being FILE's base name), or on every
# published seed in 20 chunks of 500 seeds (OUT/seeds/all/ENGINE-NN.json).
# A run that passed leaves ENGINE-....key beside its JSON: the SHA-256 of
# the adapter, the arguments, and the SHA-256 of FILE or the chunk's list.
# A run whose JSON passed with the same key is skipped, so a stopped run
# resumes; any other runs again, and one that does not pass stops the
# script. Each call appends what the builds were made from to
# OUT/seeds/versions.txt.
#
# seed-audits runs the state audit of every engine but Liquibook on every
# seed and scenario of the validate_seeds JSON report JSON, into
# OUT/seed-audits/ENGINE/SEED-SCENARIO.txt, and prints each verdict. A
# finished audit is skipped while the engine's adapter, Liquibook's and the
# harness are those that made it (OUT/seed-audits/ENGINE/key); otherwise
# that engine's audits are removed and run again. It exits 1 if any audit
# of the report is not VALID.
#
# summary of a directory that perf made (it has runs.txt) decides as D055
# and the benchmark's scripts/run_challenge.py do. Each run's throughput is
# the throughput_msgs_per_s of its result JSON; a run without one is an
# ERROR. A scenario is VALID if it has PERF_RUNS runs (default 10), each
# VALID and exited 0, with one report hash over them and the audit, and an
# audit VALID and exited 0. It prints each engine and scenario with its
# median, range and verdict; each engine's result, the lowest scenario
# median, or INVALID if a scenario is not VALID; the batch rule and the
# build that gives the book's result; and, against CppTrader and Kautenja,
# the pairs each side won per scenario and the claim D055 allows. A run or
# audit without its exit code stops it, naming the file.
#
# summary of any other directory prints, per engine and scenario, the
# median throughput over the rounds, its range, how many runs' report
# streams had the published hash and how many the harness called VALID (it
# also gates a run on, among others, how long its audit queries took); then
# each engine's worst scenario; this engine against CppTrader, and against
# Kautenja and its one-message-per-call build where they ran, round by
# round; per engine, the largest over the smallest run of each scenario;
# where both builds of this engine ran, whether the batch rule lets the
# figure in runs stand; and the verdicts in OUT/audits.
set -euo pipefail

bench_url=https://github.com/flash1-dev/matching-engine-benchmark.git
bench_ref=424e4e5649652febb5b0c4c80859d74c4654131e
read -ra engines <<< "${ENGINES:-matching-engine liquibook cpptrader geseq}"
scenarios=(static normal swing-25 swing-40 flash-crash)
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cc=${CC:-clang}
cxx=${CXX:-clang++}
jobs=${JOBS:-2}
sample_seed=${SAMPLE_SEED:-20261205}
read -ra harness_flags <<< "${HARNESS_FLAGS:-}"

usage() {
	sed -n '4,11p' "$0" >&2
	exit 2
}

# ours lists the engines built from this repository, refs the others.
ours=() refs=()
for e in "${engines[@]}"; do
	case $e in
	matching-engine*) ours+=("$e") ;;
	*) refs+=("$e") ;;
	esac
done

go_adapter() { # SRC OUT
	(cd "$1" && go build -tags harness -buildvcs=true -buildmode=c-shared -o "$2" ./cmd/harness-adapter)
	rm -f "${2%.so}.h"
}

build_engine() {
	local e=$1 tmp
	case $e in
	matching-engine) go_adapter "$repo" "$PWD/matching-engine_adapter.so" ;;
	matching-engine-single)
		tmp=$(mktemp -d)
		cp -a "$repo/." "$tmp"
		patch -s -d "$tmp" -p1 < "$repo/bench-results/harness/adapter/no-batch.diff"
		go_adapter "$tmp" "$PWD/matching-engine-single_adapter.so"
		rm -rf "$tmp"
		;;
	liquibook) bash scripts/build_baselines.sh liquibook ;;
	*) bash "additional_references/${e}_adapter/build.sh" ;;
	esac
}

setup() {
	local dir=$1 e
	mkdir -p "$dir"
	dir=$(cd "$dir" && pwd)
	if [ ! -d "$dir/bench/.git" ]; then
		git clone --quiet "$bench_url" "$dir/bench"
	fi
	git -C "$dir/bench" reset --hard --quiet "$bench_ref"
	cd "$dir/bench"
	rm -rf build # CMake keeps the compiler of an earlier configure
	CC=$cc CXX=$cxx cmake -S . -B build -DCMAKE_BUILD_TYPE=Release > /dev/null
	cmake --build build -j "$jobs" > /dev/null
	build_engine liquibook
	for e in "${engines[@]}"; do
		[ "$e" = liquibook ] || build_engine "$e"
	done
	# The cases as the benchmark defines them, one workload file each, and
	# their names and lengths in cases.txt.
	python3 -I - "$dir/bench" > cases.txt <<-'EOF'
		import importlib.util, os, sys
		bench = sys.argv[1]
		spec = importlib.util.spec_from_file_location("cc", os.path.join(bench, "scripts/conformance_check.py"))
		cc = importlib.util.module_from_spec(spec)
		spec.loader.exec_module(cc)
		for case, msgs in cc.EDGE_CASES.items():
		    scen = cc.scen_name(case)
		    cc.write_bin(os.path.join(bench, f"orders_{scen}_s0_n{len(msgs)}.bin"), msgs)
		    print(scen, len(msgs))
	EOF
	echo "setup done: $(wc -l < cases.txt) cases"
}

cases() {
	local dir=$1 out=$2 scen n e ref
	mkdir -p "$out"
	out=$(cd "$out" && pwd)
	dir=$(cd "$dir" && pwd)
	local can=$dir/canonical
	cd "$dir/bench"
	for e in liquibook "${engines[@]}"; do
		mkdir -p "$can/$e"
	done
	: > "$out/conformance.txt"
	while read -r scen n; do
		for e in liquibook "${engines[@]}"; do
			rm -f "$can/$e/$scen.txt" # a failed run leaves nothing to compare
			./harness --engine "./${e}_adapter.so" --scenario "$scen" --seed 0 --count "$n" \
				--mode perf --write-canonical-output "$can/$e/$scen.txt" > /dev/null || true
		done
		ref=none # no reference but Liquibook ran
		for e in "${refs[@]}"; do
			[ "$e" != liquibook ] || continue
			[ "$ref" != none ] || ref=agree
			cmp -s "$can/liquibook/$scen.txt" "$can/$e/$scen.txt" || ref=differ
		done
		printf '%-50s references %-6s' "$scen" "$ref" >> "$out/conformance.txt"
		for e in "${ours[@]}"; do
			if cmp -s "$can/liquibook/$scen.txt" "$can/$e/$scen.txt"; then
				printf ' %s %-8s' "$e" matches >> "$out/conformance.txt"
			else
				printf ' %s %-8s' "$e" differs >> "$out/conformance.txt"
			fi
		done
		for e in "${engines[@]}"; do
			[ "$e" != liquibook ] || continue
			printf ' %s %s' "$e" "$(./harness --engine "./${e}_adapter.so" --scenario "$scen" --seed 0 --count "$n" \
				--mode audit | sed -n 's/^ *State audit: \([A-Z]*\).*/\1/p')" >> "$out/conformance.txt"
		done
		echo >> "$out/conformance.txt"
	done < cases.txt
	cat "$out/conformance.txt"
}

audit() {
	local dir=$1 out=$2 s e
	mkdir -p "$out/audits"
	out=$(cd "$out" && pwd)
	cd "$dir/bench"
	for s in "${scenarios[@]}"; do
		for e in "${engines[@]}"; do
			[ "$e" != liquibook ] || continue
			run_harness "$out/audits/$e-$s.txt" --engine "./${e}_adapter.so" --scenario "$s" --mode audit
		done
	done
	grep -H -e 'Status:' -e 'State audit:' -e 'Verdict:' -e 'Harness exit code:' "$out"/audits/*.txt
}

# run_harness OUTPUT ARGS... runs the harness into OUTPUT, ends OUTPUT with
# its exit code, and copies the result JSON it names to OUTPUT's name with
# .json. A crash leaves the exit code; the JSON may then be missing.
run_harness() {
	local f=$1 rc=0 res
	shift
	./harness "$@" "${harness_flags[@]}" > "$f" || rc=$?
	printf '\nHarness exit code: %s\n' "$rc" >> "$f"
	res=$(sed -n 's/^Result file: //p' "$f" | tail -1)
	if [ -n "$res" ] && [ -f "$res" ]; then
		cp "$res" "${f%.txt}.json"
	fi
}

# versions prints what the builds in the current directory, the
# benchmark's, were made from: for this repository's adapters, the commit
# and Go version that go build stamped into them, and whether the tree had
# uncommitted changes; the reference engines' pinned commits; the compiler
# CMake used for the harness; and each adapter's SHA-256.
versions() {
	local e rev mod hc
	for e in "${ours[@]}"; do
		rev=$(go version -m "${e}_adapter.so" | sed -n 's/.*vcs\.revision=//p')
		mod=$(go version -m "${e}_adapter.so" | sed -n 's/.*vcs\.modified=//p')
		echo "$e: ${rev:0:7}, uncommitted changes when built: $mod"
	done
	echo "benchmark: $bench_ref"
	grep -h '^LIQUIBOOK_REF=' scripts/build_baselines.sh
	for e in "${refs[@]}"; do
		[ "$e" = liquibook ] || grep -h '^[A-Z_]*_REF=' "additional_references/${e}_adapter/build.sh"
	done
	for e in "${engines[@]}"; do
		go version "${e}_adapter.so" 2> /dev/null || true
	done
	hc=$(sed -n 's/^CMAKE_CXX_COMPILER:[A-Z]*=//p' build/CMakeCache.txt)
	echo "harness: $hc, $("$hc" --version | head -1); adapters: $(command -v g++), $(g++ --version | head -1)"
	echo "boost: $(header_version boost/version.hpp BOOST_LIB_VERSION)"
	echo "fmt: $(header_version fmt/core.h FMT_VERSION)"
	echo "os: $(uname -srm)"
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
	for e in liquibook "${engines[@]}"; do
		sha256sum "${e}_adapter.so"
	done | sort -u -k2
}

perf() {
	local dir=$1 out=$2 from=$3 to=$4 r k s e start
	mkdir -p "$out"
	out=$(cd "$out" && pwd)
	cd "$dir/bench"
	versions > "$out/versions.txt"
	for ((r = from; r <= to; r++)); do
		for s in "${scenarios[@]}"; do
			for ((k = 0; k < ${#engines[@]}; k++)); do
				e=${engines[$(((k + r) % ${#engines[@]}))]}
				mkdir -p "$out/runs/$e/$s"
				start=$(date -u +%FT%TZ)
				run_harness "$out/runs/$e/$s/$r.txt" --engine "./${e}_adapter.so" --scenario "$s" --mode perf
				echo "$e/$s/$r $start $(date -u +%FT%TZ)" >> "$out/runs.txt"
			done
		done
		echo "round $r done $(date -u +%FT%TZ)"
	done
}

# header_version HEADER MACRO prints MACRO as g++ expands it and the header
# it came from, or "not found".
header_version() {
	local h
	h=$(printf '#include <%s>\n' "$1" | g++ -E -x c++ - 2> /dev/null | sed -n "s|^# 1 \"\(.*/$1\)\".*|\1|p" | head -1)
	if [ -z "$h" ]; then
		echo "not found"
		return
	fi
	echo "$(printf '#include <%s>\n%s\n' "$1" "$2" | g++ -E -P -x c++ - | tail -1) ($h)"
}

# passed JSON exits 0 if the validate_seeds report JSON exists and passed.
passed() {
	[ -s "$1" ] && python3 -I -c 'import json, sys; sys.exit(not json.load(open(sys.argv[1]))["summary"]["passed"])' "$1"
}

# run_key ENGINE ARGS... prints what a validate run depends on: the
# adapter's SHA-256, the arguments, and the SHA-256 of a seed list.
run_key() {
	local e=$1 a
	shift
	sha256sum "./${e}_adapter.so"
	for a in "$@"; do
		echo "$a"
		case $a in @*) sha256sum "${a#@}" ;; esac
	done
}

validate() { # ENGINE JSON ARGS...
	local e=$1 json=$2 key
	shift 2
	key=$(run_key "$e" "$@")
	if passed "$json" && [ "$key" = "$(cat "${json%.json}.key" 2> /dev/null)" ]; then
		echo "$json passed before with this adapter and these seeds, skipped"
		return
	fi
	rm -f "${json%.json}.key"
	GOMAXPROCS=2 python3 -I scripts/validate_seeds.py --engine "./${e}_adapter.so" --fail-fast --jobs "$jobs" \
		--json "$json" --junit "${json%.json}.xml" "$@"
	echo "$key" > "${json%.json}.key"
}

seeds() {
	local dir=$1 out=$2 spec=$3 e c name
	mkdir -p "$out/seeds"
	out=$(cd "$out" && pwd)
	case $spec in @*) spec=@$(cd "$(dirname "${spec#@}")" && pwd)/$(basename "${spec#@}") ;; esac
	cd "$dir/bench"
	{
		echo "== $(date -u +%FT%TZ) seeds $spec, ENGINES=${engines[*]}"
		versions
	} >> "$out/seeds/versions.txt"
	case $spec in
	all)
		# Every seed published for all five scenarios but the canonical 23,
		# as validate_seeds.py takes them, in chunks of 500 seeds.
		mkdir -p "$out/seeds/all/chunks"
		python3 -I - "$out/seeds/all/chunks" <<-'EOF'
			import os, re, sys
			cells = {}
			for line in open("reference/correctness_hash.txt"):
			    m = re.match(r"^[0-9a-f]{64}  ([a-z0-9-]+)_seed(\d+)_count1000000_reports\.txt$", line.strip())
			    if m:
			        cells.setdefault(int(m.group(2)), set()).add(m.group(1))
			five = {"static", "normal", "swing-25", "swing-40", "flash-crash"}
			pool = sorted(s for s, sc in cells.items() if sc >= five and s != 23)
			for i in range(0, len(pool), 500):
			    with open(os.path.join(sys.argv[1], f"{i // 500 + 1:02d}.txt"), "w") as f:
			        f.write("".join(f"{s}\n" for s in pool[i:i + 500]))
			print(f"{len(pool)} seeds in {(len(pool) + 499) // 500} chunks")
		EOF
		for c in "$out"/seeds/all/chunks/*.txt; do
			for e in "${engines[@]}"; do
				validate "$e" "$out/seeds/all/$e-$(basename "$c" .txt).json" --seed-list "@$c"
			done
		done
		;;
	@*)
		name=$(basename "${spec#@}")
		name=${name%.*}
		for e in "${engines[@]}"; do
			validate "$e" "$out/seeds/$e-$name.json" --seed-list "$spec"
		done
		;;
	*[!0-9]* | '') usage ;;
	*)
		for e in "${engines[@]}"; do
			validate "$e" "$out/seeds/$e-$spec.json" --seeds "$spec" --sample-seed "$sample_seed"
		done
		;;
	esac
}

seed_audits() {
	local dir=$1 out=$2 json=$3 seed s e f key bad=0
	local -a seeds
	mkdir -p "$out/seed-audits"
	out=$(cd "$out" && pwd)
	json=$(cd "$(dirname "$json")" && pwd)/$(basename "$json")
	cd "$dir/bench"
	read -ra seeds <<< "$(python3 -I -c 'import json, sys; print(*json.load(open(sys.argv[1]))["seeds"])' "$json")"
	for e in "${engines[@]}"; do
		[ "$e" != liquibook ] || continue
		mkdir -p "$out/seed-audits/$e"
		key=$(sha256sum "./${e}_adapter.so" ./liquibook_adapter.so ./harness)
		if [ "$key" != "$(cat "$out/seed-audits/$e/key" 2> /dev/null)" ]; then
			rm -f "$out/seed-audits/$e"/*.txt
			echo "$key" > "$out/seed-audits/$e/key"
		fi
	done
	for seed in "${seeds[@]}"; do
		for s in "${scenarios[@]}"; do
			for e in "${engines[@]}"; do
				[ "$e" != liquibook ] || continue
				f=$out/seed-audits/$e/$seed-$s.txt
				if ! grep -q 'Verdict:' "$f" 2> /dev/null; then
					./harness --engine "./${e}_adapter.so" --scenario "$s" --seed "$seed" --count 1000000 \
						--mode audit > "$f.part" || true
					mv "$f.part" "$f"
				fi
				echo "$e $seed $s: $(sed -n 's/^ *\(Status: [A-Z]*\|State audit: [A-Z]*\|Verdict: [A-Z]*\).*/\1/p' "$f" | paste -sd ' ')"
				grep -q '^Verdict: VALID' "$f" || bad=$((bad + 1))
			done
			rm -f "orders_${s}_s${seed}_n1000000.bin"
		done
		echo "seed $seed done $(date -u +%FT%TZ)"
	done
	if [ "$bad" -gt 0 ]; then
		echo "seed-audits: $bad audits not VALID" >&2
		exit 1
	fi
}

summary() {
	local out=$1
	if [ -e "$out/runs.txt" ]; then
		summary_d055 "$out"
		return
	fi
	python3 -I - "$out" "${scenarios[@]}" <<-'EOF'
		import glob, os, re, statistics, sys
		out, scenarios = sys.argv[1], sys.argv[2:]
		# Throughput is messages over wall time: the harness prints it only to
		# 0.01M msgs/s, too coarse for a slow engine and for medians, which the
		# benchmark's own scripts/run_challenge.py takes at full precision.
		runs, worst = {}, {}
		print(f"{'engine':16} {'scenario':12} {'runs':>4} {'median M/s':>10} {'min':>6} {'max':>6}  hash  VALID")
		for e in sorted(os.listdir(os.path.join(out, "runs"))):
		    for s in scenarios:
		        files = glob.glob(os.path.join(out, "runs", e, s, "*.txt"))
		        if not files:
		            continue
		        mps, ok, valid = [], 0, 0
		        for f in files:
		            t = open(f).read()
		            ok += "Status: PASS" in t
		            valid += "Verdict: VALID" in t
		            n = re.search(r"Messages processed: +([0-9]+)", t)
		            secs = re.search(r"Wall time: +([0-9.]+) s", t)
		            if not (n and secs):
		                sys.exit(f"{f}: no 'Messages processed' or 'Wall time' line in the harness output")
		            mps.append(int(n.group(1)) / float(secs.group(1)) / 1e6)
		            runs[e, s, os.path.basename(f)] = mps[-1]
		        med = statistics.median(mps)
		        print(f"{e:16} {s:12} {len(mps):4} {med:10.2f} {min(mps):6.2f} {max(mps):6.2f}  {ok:2}/{len(mps)} {valid:2}/{len(mps)}")
		        if e not in worst or med < worst[e][1]:
		            worst[e] = (s, med)
		print()
		for e, (s, med) in sorted(worst.items(), key=lambda kv: -kv[1][1]):
		    print(f"worst case {e:16} {med:6.2f} M msgs/s ({s})")
		print()
		engines = {e for e, _, _ in runs}
		for other in ["cpptrader", "kautenja", "matching-engine-single"]:
		    if other != "cpptrader" and other not in engines:
		        continue
		    print(f"matching-engine against {other}, run by run (same round, same scenario):")
		    for s in scenarios:
		        rounds = [r for (e, sc, r) in runs if e == "matching-engine" and sc == s and (other, s, r) in runs]
		        if not rounds:
		            continue
		        ratio = [runs["matching-engine", s, r] / runs[other, s, r] for r in rounds]
		        faster = sum(x > 1 for x in ratio)
		        print(f"  {s:12} faster in {faster}/{len(ratio)} rounds; ratio {min(ratio):.2f} to {max(ratio):.2f}, median {statistics.median(ratio):.2f}")
		print("largest over smallest of the runs of one scenario:")
		for e in ["matching-engine", "cpptrader", "liquibook", "geseq", "kautenja", "matching-engine-single"]:
		    spread = []
		    for s in scenarios:
		        x = [v for (en, sc, _), v in runs.items() if en == e and sc == s]
		        if x:
		            spread.append(max(x) / min(x))
		    if spread:
		        print(f"  {e:16} {min(spread):.2f} to {max(spread):.2f}")
		# The benchmark's batch rule: a figure from messages in runs stands only
		# if it beats the same engine with one message per call by more than
		# 0.1M msgs/s.
		if "matching-engine" in worst and "matching-engine-single" in worst:
		    runs_, single = worst["matching-engine"][1], worst["matching-engine-single"][1]
		    verdict = "stands" if runs_ - single > 0.1 else "does not stand"
		    print(f"batch rule: worst case in runs {runs_:.2f}, one message per call {single:.2f} M msgs/s; "
		          f"the figure in runs {verdict} (difference {runs_ - single:.2f}, rule more than 0.10)")
		audits = sorted(glob.glob(os.path.join(out, "audits", "*.txt")))
		if audits:
		    print("audits (seed 23):")
		for f in audits:
		    t = open(f).read()
		    got = [re.search(p + r" +([A-Z]+)", t) for p in ("Status:", "State audit:", "Verdict:")]
		    if not all(got):
		        sys.exit(f"{f}: no 'Status', 'State audit' or 'Verdict' line in the harness output")
		    name = os.path.basename(f)[:-4]
		    print(f"  {name:36} hash {got[0].group(1):5} state {got[1].group(1):5} verdict {got[2].group(1)}")
	EOF
}

summary_d055() {
	local out=$1
	PERF_RUNS=${PERF_RUNS:-10} python3 -I - "$out" "${scenarios[@]}" <<-'EOF'
		import glob, json, os, re, statistics, sys
		out, scenarios = sys.argv[1], sys.argv[2:]
		need = int(os.environ["PERF_RUNS"])
		def result(f):
		    # A run as run_challenge.py reads it: its result JSON, or ERROR
		    # where the harness left none, with the harness's exit code.
		    m = re.search(r"^Harness exit code: (-?[0-9]+)$", open(f).read(), re.M)
		    if not m:
		        sys.exit(f"{f}: no 'Harness exit code' line in the harness output")
		    j = {"verdict": "ERROR"}
		    if os.path.exists(f[:-4] + ".json"):
		        try:
		            j = json.load(open(f[:-4] + ".json"))
		        except json.JSONDecodeError:
		            pass
		    j["_returncode"] = int(m.group(1))
		    return j
		def ok(j):
		    return j["verdict"] == "VALID" and j["_returncode"] == 0
		engines = sorted(os.listdir(os.path.join(out, "runs")))
		tput, median, why = {}, {}, {}
		print(f"{'engine':22} {'scenario':12} {'runs':>4} {'median M/s':>10} {'min':>7} {'max':>7}  verdict")
		for e in engines:
		    for s in scenarios:
		        perf = {os.path.basename(f)[:-4]: result(f) for f in glob.glob(os.path.join(out, "runs", e, s, "*.txt"))}
		        a = os.path.join(out, "audits", f"{e}-{s}.txt")
		        audit = result(a) if os.path.exists(a) else None
		        x = []
		        for r, j in perf.items():
		            if j["verdict"] in ("VALID", "INVALID") and "throughput_msgs_per_s" in j:
		                tput[e, s, r] = j["throughput_msgs_per_s"] / 1e6
		                x.append(tput[e, s, r])
		        w = []
		        if len(perf) != need:
		            w.append(f"{len(perf)} perf runs, {need} needed")
		        if len(x) < len(perf):
		            w.append(f"{len(perf) - len(x)} perf runs without a throughput")
		        bad = sum(not ok(j) for j in perf.values())
		        if bad:
		            w.append(f"{bad} perf runs not VALID or not exited 0")
		        if audit is None:
		            w.append("no audit")
		        else:
		            if audit["verdict"] != "VALID":
		                w.append(f"audit {audit['verdict']}")
		            if audit["_returncode"] != 0:
		                w.append(f"audit exited {audit['_returncode']}")
		        hashes = {j.get("correctness", {}).get("computed_hash", "?") for j in [*perf.values(), *([audit] if audit else [])]}
		        if len(hashes) > 1:
		            w.append(f"{len(hashes)} report hashes")
		        why[e, s] = w
		        median[e, s] = statistics.median(x) if x else None
		        fig = f"{median[e, s]:10.3f} {min(x):7.3f} {max(x):7.3f}" if x else f"{'-':>10} {'-':>7} {'-':>7}"
		        print(f"{e:22} {s:12} {len(perf):4} {fig}  " + ("INVALID: " + "; ".join(w) if w else "VALID"))
		print()
		res = {}
		for e in engines:
		    bad = [s for s in scenarios if why[e, s]]
		    if bad:
		        res[e] = None
		        print(f"result {e:22} INVALID ({', '.join(bad)} not VALID)")
		        continue
		    s = min(scenarios, key=lambda s: median[e, s])
		    res[e] = median[e, s]
		    print(f"result {e:22} {res[e]:7.3f} M msgs/s, worst case {s}")
		book = "matching-engine-single" if "matching-engine-single" in res else "matching-engine"
		if "matching-engine" in res and "matching-engine-single" in res:
		    a, b = res["matching-engine"], res["matching-engine-single"]
		    if a is None or b is None:
		        print("batch rule: not applied, a build of the book is INVALID")
		    else:
		        if a - b > 0.1:
		            book = "matching-engine"
		        print(f"batch rule: in runs {a:.3f}, one message per call {b:.3f} M msgs/s; the figure in runs "
		              f"{'stands' if book == 'matching-engine' else 'does not stand'} (difference {a - b:.3f}, rule more than 0.100)")
		if book in res:
		    print(f"the book's result: {book}, " + ("INVALID" if res[book] is None else f"{res[book]:.3f} M msgs/s"))
		for other in ["cpptrader", "kautenja"]:
		    if book not in res or other not in res:
		        continue
		    print(f"{book} against {other}, pairs of one round and one scenario won by a strictly higher throughput:")
		    book_all = other_all = True
		    for s in scenarios:
		        rounds = [r for (e, sc, r) in tput if e == book and sc == s and (other, s, r) in tput]
		        won = sum(tput[book, s, r] > tput[other, s, r] for r in rounds)
		        lost = sum(tput[book, s, r] < tput[other, s, r] for r in rounds)
		        book_all &= won >= 8
		        other_all &= lost >= 8
		        print(f"  {s:12} {book} won {won}/{len(rounds)}, {other} won {lost}/{len(rounds)}")
		    if res[book] is None or res[other] is None:
		        claim = "none, an INVALID result takes part in no claim"
		    elif book_all:
		        claim = f"the book is faster than {other} on this laptop"
		    elif other_all:
		        claim = f"{other} is faster than the book on this laptop"
		    else:
		        claim = "none, neither side won at least 8 of 10 pairs in every scenario"
		    print(f"  claim: {claim}")
	EOF
}

case ${1:-} in
setup) [ $# -eq 2 ] || usage; setup "$2" ;;
cases) [ $# -eq 3 ] || usage; cases "$2" "$3" ;;
audit) [ $# -eq 3 ] || usage; audit "$2" "$3" ;;
perf) [ $# -eq 5 ] || usage; perf "$2" "$3" "$4" "$5" ;;
seeds) [ $# -eq 4 ] || usage; seeds "$2" "$3" "$4" ;;
seed-audits) [ $# -eq 4 ] || usage; seed_audits "$2" "$3" "$4" ;;
summary) [ $# -eq 2 ] || usage; summary "$2" ;;
*) usage ;;
esac
