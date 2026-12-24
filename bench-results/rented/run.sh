#!/usr/bin/env bash
# Measures version 0.4.0 beside 0.3.0 on a rented Linux machine under the
# rules of D100 and D124:
#
#   bash bench-results/rented/run.sh          start, or go on after a restart
#   bash bench-results/rented/run.sh status   how far it is
#
# It needs root on Ubuntu 24.04 (amd64) with git, curl and python3, as
# runpod/base has them, at least 4 CPUs, 14 GB of memory, 20 GB of disk and a
# clone with its history, whose cmd/, book/, internal/, go.mod and go.sum are
# those of 0.4.0. Everything goes under ~/me-rented (RENTED_HOME). Go and the
# C++ headers come from pinned files with their SHA-256; Go checks its
# modules against go.sum, and the other sources are git commits.
#
# In order: the gate of host.py, up to three times, 5 minutes apart, which
# ends the run unless the machine is quiet and its disk syncs; then
#   symbols   bench-results/symbols/run.sh (D069)
#   latency   10 rounds at 10,000 requests/s for 300 s, one symbol
#   sweep     5 rounds from 5,000 to 71,429 requests/s, 30 s each
#   restart   bench-results/restart/run.sh (D075), of 0.4.0 alone
# and, only if PARTS names them, as book/ is that of 0.3.0,
#   core      10 rounds of the matching core's benchmarks
#   harness   the flash1-dev benchmark, 20 audits and 10 rounds, which needs
#             cmake and g++ too
# PARTS lists the parts in their order, the one that matters most first: what
# the deadline leaves out is the last. All but restart and harness run 0.4.0
# beside an earlier version, the one that goes first changing each round. In
# latency and sweep the engine has one half of the CPUs and loadgen the other
# (host.py layout); the rest has them all. Only harness chooses CPUs itself,
# the two that host.py gives it.
#
# out gets env-N.txt (the machine, for the N-th call), gate.txt, progress.txt,
# host.jsonl (a line for each run: its times, exit code, what others took of
# the CPUs, and whether that voids it), each part's files and summary.txt.
# After each part and at the end, out is packed into rented.tar.xz, whose size
# and SHA-256 stand in archive.txt; done.txt comes last.
#
# The same command goes on after a restart: a run that host.jsonl or a part's
# runs.txt has is not run again. The first call sets the deadline, HOURS (5)
# later; whatever runs then is stopped, and what is there is packed.
#
# TRIAL=1 goes through the four parts in about 5 minutes with short runs and
# few of them, in ~/me-rented-trial. Its times are not results.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../.." && pwd)
trial=${TRIAL:-}
B=${RENTED_HOME:-${HOME:-/root}/me-rented${trial:+-trial}}
OUT=$B/out
new=0.4.0 new_commit=0df6ba1791941409ef71c4e5093e59b4776f2ae2
old=0.3.0 old_commit=1397d8c6eb889b9742013df1a0dcbe3ffd80d7c2
core=cb54d8d core_commit=cb54d8d9ccfbd40e6eb0cd3ee52d07f7572895d1
go_url=https://go.dev/dl/go1.27.5.linux-amd64.tar.gz
go_sum=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91
# Boost and {fmt} as Ubuntu 24.04 was released with them; only their headers
# are used.
debs=(
	"http://archive.ubuntu.com/ubuntu/pool/main/b/boost1.83/libboost1.83-dev_1.83.0-2.1ubuntu3_amd64.deb 747b364a7d578babed9efa4c40446be4ba3470ac5b2c9951b0e3bde3d7bb47d6"
	"http://archive.ubuntu.com/ubuntu/pool/universe/f/fmtlib/libfmt-dev_9.1.0+ds1-2_amd64.deb cc05cae4b7c6e541b6871e3333329605c0d90312a852f2c3b507ad5c30dd9914"
)
parts=" ${PARTS:-symbols latency sweep restart} "
hours=${HOURS:-5} idle=60 pause=300
latency_rounds=10 latency_window=300s sweep_rounds=5 warmup=10s sweep_window=30s
rates=(5000 10000 15000 20000 25000 30000 40000 50000 60000 71429)
core_rounds=10 harness_rounds=10
# Seconds before the deadline after which a part starts no round: a little
# more than one round takes.
declare -A reserve=([symbols]=600 [latency]=780 [sweep]=960 [restart]=900 [core]=180 [harness]=300)
if [ -n "$trial" ]; then
	hours=${HOURS:-1} idle=10 pause=10
	latency_rounds=2 latency_window=5s sweep_rounds=1 warmup=2s sweep_window=3s rates=(5000 20000)
	core_rounds=1 harness_rounds=1
	reserve=([latency]=0 [sweep]=0 [symbols]=0 [restart]=0 [core]=0 [harness]=0)
	export COUNTS="1 1000" ROUNDS=1 MEMRUNS=1 IDLE=2s FULLS=1
	export JUDGED="capped-k1:capped:1:1" REPORTED="capped-s1000-k1:capped:1000:1"
fi

t() { date -u +%FT%TZ; }
say() { echo "$(t) $*" | tee -a "$OUT/progress.txt"; }

if [ "${1:-}" = status ]; then
	[ -e "$OUT/progress.txt" ] || { echo "nothing under $OUT yet"; exit 1; }
	[ ! -e "$B/deadline" ] || echo "now $(t), deadline $(date -u -d "@$(cat "$B/deadline")" +%FT%TZ)"
	[ ! -e "$OUT/host.jsonl" ] || echo "runs: $(wc -l < "$OUT/host.jsonl"), of them void: $(grep -c '"void": true' "$OUT/host.jsonl")"
	tail -n 5 "$OUT/progress.txt"
	for f in symbols restart; do [ ! -e "$OUT/$f.log" ] || echo "$f: $(tail -n 1 "$OUT/$f.log")"; done
	[ ! -e "$B/archive.txt" ] || cat "$B/archive.txt"
	exit 0
elif [ $# != 0 ] && [ "$1" != work ]; then
	echo "usage: bash run.sh [status]" >&2
	exit 2
fi

# pack makes the archive, also of a part cut short. It is under 1 MB: without
# the logs of the parts if it is larger with them, as their figures stand in
# the parts' own files.
pack() {
	local f=$B/rented.tar.xz p
	for p in symbols restart; do
		[ ! -d "$B/$p/out" ] || { rm -rf "${OUT:?}/$p" && cp -a "$B/$p/out" "$OUT/$p"; }
	done
	python3 -I "$here/summary.py" "$OUT" > "$OUT/summary.txt" 2>&1
	tar -C "$B" --exclude='*.engine.log' -cJf "$f.new" out
	[ "$(stat -c %s "$f.new")" -lt 1000000 ] || tar -C "$B" --exclude='*.engine.log' --exclude=logs -cJf "$f.new" out
	mv "$f.new" "$f"
	echo "$f $(stat -c %s "$f") bytes, sha256 $(sha256sum "$f" | cut -d' ' -f1), packed $(t)" > "$B/archive.txt"
}

if [ "${1:-}" != work ]; then
	mkdir -p "$OUT"
	exec 9> "$B/lock"
	if ! flock -n 9; then echo "it already runs: bash $0 status"; exit 3; fi
	if [ -e "$OUT/done.txt" ]; then cat "$OUT/done.txt" "$B/archive.txt"; exit 0; fi
	unset RUNPOD_API_KEY # no program here needs it
	[ -e "$B/deadline" ] || echo $(($(date +%s) + hours * 3600)) > "$B/deadline"
	left=$(($(cat "$B/deadline") - $(date +%s)))
	code=0
	if [ $left -gt 0 ]; then
		# In a session of its own, so that at the deadline nothing of it is left.
		setsid timeout -k 10 "$left" bash "$here/run.sh" work &
		pid=$!
		wait $pid
		code=$?
		pkill -KILL -s $pid
	fi
	if [ "$(date +%s)" -ge "$(cat "$B/deadline")" ]; then
		say "stopped at the deadline"
		t > "$OUT/done.txt"
	elif [ $code = 0 ]; then
		say "complete"
		t > "$OUT/done.txt"
	else
		say "stopped with exit $code; the same command goes on"
	fi
	pack
	cat "$B/archive.txt"
	exit $code
fi

export HOST_RECORD=$OUT/host.jsonl
deadline=$(cat "$B/deadline")
host() { python3 -I "$here/host.py" "$@"; }
# due PART WHAT: whether there is time to start WHAT; not-run.txt gets it if not.
due() {
	[ "$(date +%s)" -lt $((deadline - reserve[$1])) ] && return
	echo "$1 $2, not started: past the time for it at $(t)" | tee -a "$OUT/not-run.txt"
	return 1
}
# measure LABEL COMMAND...: one run under host.py, unless host.jsonl has it.
ran() { grep -qsF "\"label\": \"$1\"" "$HOST_RECORD"; }
measure() {
	local label=$1
	shift
	ran "$label" || host run "$HOST_RECORD" "$label" "$@"
}
has() { [[ $parts = *" $1 "* ]]; }
fetch() { # URL SHA256 FILE
	if ! echo "$2  $3" | sha256sum -c --status 2> /dev/null; then
		curl -fsSL --retry 5 --retry-all-errors -o "$3" "$1" && echo "$2  $3" | sha256sum -c --quiet
	fi
}

setup() {
	local url sum v
	mkdir -p "$B/dl" "$B/src" "$B/bin" "$B/tmp"
	git -C "$R" diff --quiet "$new_commit" -- cmd book internal go.mod go.sum || { echo "the code here is not that of $new"; return 1; }
	fetch "$go_url" "$go_sum" "$B/dl/go.tgz" || return 1
	if [ ! -e "$B/go" ]; then
		rm -rf "$B/unpack" && mkdir "$B/unpack" && tar -C "$B/unpack" -xzf "$B/dl/go.tgz" && mv "$B/unpack/go" "$B/go" || return 1
	fi
	if has harness; then
		for v in "${debs[@]}"; do
			read -r url sum <<< "$v"
			fetch "$url" "$sum" "$B/dl/$(basename "$url")" && dpkg -x "$B/dl/$(basename "$url")" "$B/include" || return 1
		done
	fi
	[ -e "$B/bin/ready" ] && return
	for v in "$old $old_commit" "$core $core_commit"; do
		read -r v sum <<< "$v"
		[ "$v" != $core ] || has core || continue
		rm -rf "$B/src/$v"
		mkdir -p "$B/src/$v"
		git -C "$R" archive "$sum" | tar -x -C "$B/src/$v" || return 1
	done
	# The engines as the Dockerfile builds them for the published images.
	engine() { (cd "$1" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=v$2" -o "$B/bin/$3" "$4"); }
	engine "$R" $new engine-$new ./cmd/engine && engine "$R" $new loadgen ./cmd/loadgen &&
		engine "$B/src/$old" $old engine-$old ./cmd/engine &&
		{ ! has core || { (cd "$R" && go test -c -o "$B/bin/book.$new.test" ./book) &&
			(cd "$B/src/$core" && go test -c -o "$B/bin/book.$core.test" ./internal/book); }; } &&
		(cd "$B/bin" && sha256sum *) > "$OUT/builds.txt" &&
		touch "$B/bin/ready"
}

env_txt() {
	echo "call at $(t); head $(git -C "$R" rev-parse HEAD); $new is $new_commit, $old is $old_commit$(! has core || echo ", $core is $core_commit")"
	echo "go: $(go version), GOTOOLCHAIN=$GOTOOLCHAIN; g++: $(g++ --version | head -1)"
	echo "CPUs: $cpus; engine $engine, loadgen $loadgen; harness: matcher $matcher, drainer $drainer, in $caches L3 cache(s); other threads of their cores: ${outside:-none}"
	echo "CPU, L3 cache and core: $place"
	echo "os: $(uname -srm), $(nproc) CPUs allowed, clock source $(cat /sys/devices/system/clocksource/clocksource0/current_clocksource)"
	echo "kernel boot id: $(cat /proc/sys/kernel/random/boot_id); data centre: ${RUNPOD_DC_ID:-unknown}"
	echo "cgroup: $(cd /sys/fs/cgroup && grep -Hs . cpu.max memory.max pids.max cpu/cpu.cfs_quota_us cpu/cpu.shares memory/memory.limit_in_bytes pids/pids.max | paste -sd ' ')"
	echo "memory: $(free -m | awk '/^Mem:/ {print $2 " MiB total, " $7 " MiB available"}') on the whole machine"
	echo "data: $B on $(findmnt -no SOURCE,FSTYPE,OPTIONS -T "$B"), $(df --output=avail -BG "$B" | tail -1 | tr -d ' ') free"
	echo "open files: soft $(ulimit -Sn), hard $(ulimit -Hn)"
	echo "transparent huge pages: $(cat /sys/kernel/mm/transparent_hugepage/enabled 2> /dev/null); governor: $(cat "/sys/devices/system/cpu/cpu${matcher}/cpufreq/scaling_governor" 2> /dev/null)"
	(cd /proc/sys && grep -Hs . net/core/somaxconn net/ipv4/tcp_rmem net/ipv4/tcp_wmem vm/dirty_ratio vm/dirty_background_ratio vm/swappiness kernel/threads-max)
	lscpu
}

# e2e PART ROUND RATE WINDOW VERSION: one run of loadgen on a fresh engine.
e2e() {
	local label="$1 $2 $3 $5" d=$OUT/$1/$2/$5 v=$5
	ran "$label" && return
	rm -f "$d/rate-$3-1".*
	measure "$label" env ENGINE="$B/bin/engine-$v" LOADGEN="$B/bin/loadgen" ENGINE_CPUS="$engine" LOADGEN_CPUS="$loadgen" \
		COMMIT="$v" WARMUP=$warmup DURATION="$4" REPEATS=1 "$R/scripts/e2e.sh" "$d" "$3" > "$B/e2e.log" 2>&1
	# The metrics that the summary reads, and no curves of the sweep.
	sed -i -n -E '/^(process_|go_gc_duration_seconds_(sum|count))/p' "$d/rate-$3-1.metrics.txt"
	[ "$1" = latency ] || python3 -I -c '
import json, sys
r = json.load(open(sys.argv[1]))
for s in r["latency_us"].values():
    s.pop("curve", None)
json.dump(r, open(sys.argv[1], "w"), indent=1)' "$d/rate-$3-1.json"
}
# turns N: the two versions, the older first when N is odd.
turns() { if [ $(($1 % 2)) = 1 ]; then echo "$old $new"; else echo "$new $old"; fi; }

part_latency() {
	local r v
	for ((r = 1; r <= latency_rounds; r++)); do
		due latency "round $r" || break
		say "latency round $r of $latency_rounds"
		for v in $(turns $r); do e2e latency $r 10000 $latency_window "$v"; done
	done
}
part_sweep() {
	local r i v
	for ((r = 1; r <= sweep_rounds; r++)); do
		due sweep "round $r" || break
		say "sweep round $r of $sweep_rounds"
		for i in "${!rates[@]}"; do
			for v in $(turns $((r + i))); do e2e sweep $r "${rates[i]}" $sweep_window "$v"; done
		done
	done
}
part_symbols() {
	# Up to 32 log fsyncs run at once here, and the kernel's work for them
	# counts as that of others.
	HOST_LIMIT=0.25 OLD=$B/src/$old SYMBOLS_HOME=$B/symbols UNTIL=$((deadline - reserve[symbols])) bash "$R/bench-results/symbols/run.sh" >> "$OUT/symbols.log" 2>&1
}
part_restart() {
	RESTART_HOME=$B/restart UNTIL=$((deadline - reserve[restart])) bash "$R/bench-results/restart/run.sh" >> "$OUT/restart.log" 2>&1
}
part_core() {
	local r
	for ((r = 1; r <= core_rounds; r++)); do
		ran "core $r" && continue
		due core "round $r" || break
		say "core round $r of $core_rounds"
		rm -rf "$OUT/core/$r"
		BIN=$B/bin measure "core $r" "$R/bench-results/core-reuse/run.sh" "$OUT/core/$r" $r $r $core $new >> "$OUT/core.log" 2>&1
	done
	return 0 # host.jsonl has the exit code of each
}
part_harness() {
	local r e d=$OUT/harness h=$R/scripts/harness.sh
	due harness setup || return
	export CC=gcc CXX=g++ JOBS=4 ENGINES="matching-engine matching-engine-single cpptrader kautenja"
	export BOOST_ROOT=$B/include/usr CPLUS_INCLUDE_PATH=$B/include/usr/include
	export HARNESS_FLAGS="--matcher-core $matcher --drainer-core $drainer"
	mkdir -p "$d"
	if [ ! -e "$B/flash/ready" ]; then
		say "harness setup"
		"$h" setup "$B/flash" > "$OUT/harness-setup.log" 2>&1 || return 2
		touch "$B/flash/ready"
	fi
	say "harness audits"
	measure "harness audits" "$h" audit "$B/flash" "$d" > "$d/audits.log" 2>&1
	for ((r = 1; r <= harness_rounds; r++)); do
		ran "harness $r" && continue
		due harness "round $r" || break
		say "harness round $r of $harness_rounds"
		[ ! -e "$d/runs.txt" ] || sed -i "\\|/$r |d" "$d/runs.txt" # of a round cut short
		measure "harness $r" "$h" perf "$B/flash" "$d" $r $r >> "$OUT/harness.log" 2>&1
	done
	# An audit that the benchmark's limit of 120 s on Liquibook's run stopped
	# says nothing of the engine: the engine's audits run once more.
	for e in $(grep -l '^Harness exit code: 3$' "$d"/audits/*.txt | sed -E 's|.*/||; s/-(static|normal|swing-25|swing-40|flash-crash)\.txt$//' | sort -u); do
		say "harness audits of $e again"
		ENGINES=$e measure "harness audits of $e again" "$h" audit "$B/flash" "$d" >> "$d/audits.log" 2>&1
	done
	PERF_RUNS=$harness_rounds "$h" summary "$d" > "$d/summary.txt" 2>&1
}

rm -rf "${B:?}/tmp"
mkdir -p "$B/tmp"
export HOME=${HOME:-/root} GOTOOLCHAIN=local GOPATH=$B/gopath GOCACHE=$B/gocache GOFLAGS=-mod=readonly TMPDIR=$B/tmp PATH=$B/go/bin:$PATH
unset GOMAXPROCS GOGC GODEBUG GOMEMLIMIT
hard=$(ulimit -Hn)
if [ -z "$trial" ] && [ "$hard" != unlimited ] && [ "$hard" -lt 20088 ]; then say "the hard limit on open files is $hard, and 10,000 symbols need 20,088 (D072)"; exit 2; fi
if [ -z "$trial" ] && [ ! -e "$B/bin/ready" ] && [ "$(df --output=avail -BG "$B" | tail -1 | tr -dc 0-9)" -lt 20 ]; then say "under 20 GB free under $B"; exit 2; fi
layout=$(host layout) || exit 2
eval "$layout"
taskset -pc "$cpus" $$ > /dev/null
say "setup"
setup > "$OUT/setup.log" 2>&1 || { say "setup failed (setup.log): $(tail -n 1 "$OUT/setup.log")"; exit 2; }
n=1
while [ -e "$OUT/env-$n.txt" ]; do n=$((n + 1)); done
env_txt > "$OUT/env-$n.txt"
if [ -z "$trial" ] && [ "$(sort -u <(grep -h '^Model name' "$OUT"/env-*.txt) | wc -l)" != 1 ]; then say "another CPU than before (env-*.txt); the runs of two machines do not mix"; exit 2; fi

pass=
for attempt in 1 2 3; do
	[ $attempt = 1 ] || sleep $pause
	say "gate, attempt $attempt"
	echo "== call $n, attempt $attempt, $(t)" >> "$OUT/gate.txt"
	if host gate "$B/tmp" $idle >> "$OUT/gate.txt" 2>&1 || [ -n "$trial" ]; then pass=1; break; fi
done
if [ -z "$pass" ]; then say "the machine did not pass the gate (gate.txt): $(tail -n 1 "$OUT/gate.txt")"; exit 1; fi

for part in $parts; do
	[ -e "$OUT/$part.done" ] && continue
	say "part $part"
	"part_$part"
	code=$?
	[ $code = 0 ] || say "part $part ended with exit $code"
	# 2 and 3: it could not start, so the next call tries it again.
	case $code in 2 | 3) unfinished=1 ;; *) t > "$OUT/$part.done" ;; esac
	pack
done
[ -z "${unfinished:-}" ] || exit 5
