# bash slot-wsl.sh MODE START, the WSL part of slot.sh: the rehearsal and
# Parts A to D of D058 in its order, into ~/me-1c/MODE, from the builds of
# build.sh. START is the epoch second at which the passing check of D053
# started; 75 minutes after it the slot stops after the part that is
# running. No nice, no taskset, GOMAXPROCS at its default; the harness pins
# its matcher to vCPU 2 and its drainer to vCPU 3, and the replay pins its
# thread to vCPU 2.
#
# MODE slot is the slot; slot2 the one new complete slot D058 allows after
# a slot that stopped for another reason after its first measured run; dry
# a run outside any slot that times and publishes nothing (below).
#
# Each part writes MODE/PART/done.txt last. A call runs the rehearsal, then
# every part without done.txt, so a slot stopped at 75 minutes resumes at
# the next part, after a new check. A part that started and has no done.txt
# was interrupted: then nothing runs in MODE again, and slot2 runs all four
# parts once. If a run of this book in Part A, with messages in runs or one
# per call, audit or perf, is not VALID or has another hash than the
# published one, the parts after A do not run (D058 as 02dd1f7 words it),
# and MODE/stop-rule.txt says why; a failure of CppTrader or Kautenja goes
# to Part A's summary as D055 says. A rehearsal in which a run of this book
# fails stops the call before any measured run.
#
# dry: QUIET and HEAVY must not exist; nice 10, GOMAXPROCS=4, and the
# environment chooses the size: DRY_PARTS (default "A B C D"), DRY_ROUNDS
# (rounds of A, B and C, default 1), DRY_SCENARIOS (default "normal"),
# DRY_D_ROUNDS (default 1). ~/me-1c/dry is removed first.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/env.sh"
mode=${1:-} start=${2:-}
P=$here/../../../../../pm-notes-wt
t() { date -u +%FT%TZ; }
HS=$R/scripts/harness.sh
nice=
rounds=10 croundsets=2 drounds=10 scen="static normal swing-25 swing-40 flash-crash" cscen="normal swing-25"
parts="A B C D"
case $mode in
slot | slot2)
	if [ ! -e $P/QUIET ] || ! grep -q 'me-1c slot' $P/QUIET; then echo "QUIET does not exist or does not name me-1c slot; nothing runs"; exit 3; fi
	if [ -e $P/HEAVY ]; then echo "HEAVY exists, nothing runs"; exit 3; fi
	unset GOMAXPROCS GOFLAGS GOGC GODEBUG
	;;
dry)
	if [ -e $P/QUIET ] || [ -e $P/HEAVY ]; then echo "QUIET or HEAVY exists, nothing runs"; exit 3; fi
	export GOMAXPROCS=4
	nice="nice -n 10"
	rounds=${DRY_ROUNDS:-1} croundsets=${DRY_ROUNDS:-1} drounds=${DRY_D_ROUNDS:-1}
	scen=${DRY_SCENARIOS:-normal} cscen=$scen parts=${DRY_PARTS:-A B C D}
	rm -rf $H/dry
	sed "s/^scenarios=(.*)$/scenarios=($scen)/" $HS > $H/harness-dry.sh
	HS=$H/harness-dry.sh
	;;
*) echo "usage: bash slot-wsl.sh slot|slot2|dry START"; exit 2 ;;
esac
if ! [[ $start =~ ^[0-9]+$ ]]; then echo "START must be an epoch second"; exit 2; fi
OUT=$H/$mode
elapsed() { echo $((($(date +%s) - start) / 60)); }

# The state of MODE: what ran before and whether anything may run now.
if [ -e $OUT/stop-rule.txt ]; then echo "$(cat $OUT/stop-rule.txt); nothing runs"; exit 2; fi
for p in A B C D; do
	if [ -d $OUT/$p ] && [ ! -e $OUT/$p/done.txt ]; then
		echo "part $p of $mode was interrupted; nothing runs in $mode again (D058: one new complete slot, slot2)"
		exit 2
	fi
done
if [ $mode = slot2 ]; then
	broken=
	for p in A B C D; do [ -d $H/slot/$p ] && [ ! -e $H/slot/$p/done.txt ] && broken=1; done
	if [ -z "$broken" ] && [ ! -d $OUT ]; then echo "slot2 runs only after a slot with an interrupted part; nothing runs"; exit 2; fi
fi
todo=
for p in $parts; do [ -e $OUT/$p/done.txt ] || todo="$todo $p"; done
if [ -z "$todo" ]; then echo "every part of $mode is done; nothing runs"; exit 2; fi

# The builds are those of builds.txt, and main's head has LD's code.
if ! (cd $H && grep -E '^[0-9a-f]{64}  ' $here/builds.txt | sha256sum --quiet -c); then
	echo "the builds differ from builds.txt; run build.sh"; exit 2
fi
head=$(git -C $R rev-parse HEAD)
for p in cmd internal go.mod go.sum; do
	if [ "$(git -C $R rev-parse HEAD:$p)" != "$(git -C $R rev-parse f138e3a:$p)" ]; then echo "$p at $head differs from f138e3a's; nothing runs"; exit 2; fi
done

mkdir -p $OUT
n=1
while [ -e $OUT/call-$n ]; do n=$((n + 1)); done
C=$OUT/call-$n
mkdir -p $C
{
	echo "mode: $mode, call $n, parts to run:$todo, started $(t), minutes counted from $(date -u -d @$start +%FT%TZ), the start of the check"
	echo "code: main's head $head, tree $(git -C $R rev-parse 'HEAD^{tree}'), uncommitted changes: $(git -C $R status --porcelain | wc -l) files"
	for e in D055:Limits D058:Alternatives; do
		echo "protocol: ${e%:*}, last changed in $(TZ=UTC git -C $R log -1 -s --format='%H %cd' --date=format-local:%FT%TZ -L "/^## ${e%:*} /,/^- ${e#*:}:/:docs/DECISIONS.md")"
	done
	echo "builds: B ce354a5, L 42a1ba7, D ce354a5 with bench-results/level-reuse/direct-reports.diff, LD f138e3a; SHA-256 as builds.txt"
	echo "pinning: harness matcher vCPU 2, drainer vCPU 3; replay vCPU 2; ${nice:-no nice}, no taskset; GOMAXPROCS ${GOMAXPROCS:-default}"
	echo "go: $(go version); gcc: $(gcc --version | head -1)"
	echo "os: $(uname -srm), $(nproc) CPUs allowed, cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2> /dev/null)"
	echo "kernel boot id: $(cat /proc/sys/kernel/random/boot_id)"
	echo "clock source: $(cat /sys/devices/system/clocksource/clocksource0/current_clocksource)"
	echo "loadavg at start: $(cat /proc/loadavg)"
	echo "memory: $(free -m | awk '/^Mem:/ {print $2 " MiB total, " $7 " MiB available"}')"
	lscpu
} > $C/env.txt

# book_ok DIR exits 1 and names the run if a run of this book in DIR, perf
# or audit, has no result JSON, is not VALID or has another hash than the
# published one.
book_ok() {
	python3 -I - "$1" <<-'EOF'
		import glob, json, os, sys
		d = sys.argv[1]
		files = glob.glob(os.path.join(d, "runs", "matching-engine", "*", "*.txt"))
		files += glob.glob(os.path.join(d, "runs", "matching-engine-single", "*", "*.txt"))
		files += glob.glob(os.path.join(d, "audits", "matching-engine-*.txt"))
		bad = []
		for f in sorted(files):
		    j = f[:-4] + ".json"
		    if not os.path.exists(j):
		        bad.append(f"{f}: no result JSON")
		        continue
		    r = json.load(open(j))
		    c = r.get("correctness", {})
		    if r.get("verdict") != "VALID" or c.get("computed_hash") != c.get("expected_hash"):
		        bad.append(f"{f}: verdict {r.get('verdict')}, hash {c.get('computed_hash')}, published {c.get('expected_hash')}")
		print(f"{len(files)} runs of this book, {len(bad)} not VALID or with another hash")
		print("\n".join(bad))
		sys.exit(1 if bad or not files else 0)
	EOF
}

partA() { # OUT ROUNDS AUDITS
	export ENGINES="matching-engine matching-engine-single cpptrader kautenja"
	mkdir -p $1
	if [ $3 = yes ]; then
		echo "A audits start $(t)"
		$nice bash $HS audit $D $1 > $1/audit.log 2>&1
		echo "A audits exit $? end $(t)"
	fi
	$nice bash $HS perf $D $1 1 $2
	echo "A perf exit $? end $(t)"
	if [ $3 = yes ]; then PERF_RUNS=$2 bash $HS summary $1 > $1/summary.txt 2>&1; fi
}

partB() { # OUT ROUNDS
	export ENGINES="matching-engine-B matching-engine-L matching-engine-D matching-engine-LD"
	mkdir -p $1
	$nice bash $HS perf $D $1 1 $2
	echo "B perf exit $? end $(t)"
}

partC() { # OUT
	local r s b f st rc order hash
	mkdir -p $1
	for ((r = 1; r <= croundsets; r++)); do
		if [ $r = 1 ]; then order="B L D LD"; else order="LD D L B"; fi
		for s in $cscen; do
			hash=$(sed -n "s/^\([0-9a-f]\{64\}\)  ${s}_seed23_count1000000_reports\.txt$/\1/p" $D/bench/reference/correctness_hash.txt)
			for b in $order; do
				f=$1/$b/$s/$r.txt
				mkdir -p ${f%/*}
				st=$(t) rc=0
				ME_PROF_WORKLOAD=$D/bench/orders_${s}_s23_n1000000.bin ME_PROF_HASH=$hash ME_PROF_PASSES=6 \
					ME_PROF_WIRE=alt ME_PROF_PIN=2 $nice $X/replay-$b.test -test.run '^TestProfReplay$' -test.count=1 > $f 2>&1 || rc=$?
				echo "exit $rc" >> $f
				echo "$b/$s/$r $st $(t)" >> $1/runs.txt
			done
		done
	done
	echo "C exits: $(grep -rh '^exit ' $1 | sort | uniq -c | paste -sd ' ') end $(t)"
}

partD() { # OUT
	local r st rc
	mkdir -p $1
	for ((r = 1; r <= drounds; r++)); do
		st=$(t) rc=0
		BIN=$X $nice $R/bench-results/core-reuse/run.sh $1 $r $r B L || rc=$?
		echo "round-$r $st $(t)" >> $1/runs.txt
		if [ $rc != 0 ]; then echo "D round $r exit $rc"; fi
	done
	echo "D end $(t)"
}

# runs_of PREFIX FILE appends FILE's runs, named PREFIX/NAME, to MODE/runs.txt
# for scripts/hostcpu.py.
runs_of() { [ -e $2 ] && sed "s|^|$1/|" $2 >> $OUT/runs.txt; }

echo "rehearsal start $(t), minute $(elapsed)"
partA $C/rehearsal/A 1 no
partB $C/rehearsal/B 1
runs_of call-$n/rehearsal/A $C/rehearsal/A/runs.txt
runs_of call-$n/rehearsal/B $C/rehearsal/B/runs.txt
if ! book_ok $C/rehearsal/A > $C/rehearsal/book.txt; then
	cat $C/rehearsal/book.txt
	echo "a run of this book failed in the rehearsal; no measured run started"
	exit 6
fi
echo "rehearsal end $(t), minute $(elapsed)"

for p in $todo; do
	echo "part $p start $(t), minute $(elapsed)"
	case $p in
	A) partA $OUT/A $rounds yes ;;
	B) partB $OUT/B $rounds ;;
	C) partC $OUT/C ;;
	D) partD $OUT/D ;;
	esac
	runs_of $p $OUT/$p/runs.txt
	echo "complete $(t), call $n" > $OUT/$p/done.txt
	echo "part $p end $(t), minute $(elapsed)"
	if [ $p = A ] && ! book_ok $OUT/A > $OUT/A/book.txt; then
		cat $OUT/A/book.txt
		{
			echo "stopped $(t): a run of this book in Part A is not VALID or has another hash (A/book.txt)"
			echo "not run:${todo#* A}"
		} > $OUT/stop-rule.txt
		cat $OUT/stop-rule.txt
		exit 4
	fi
	rest=${todo#*$p}
	if [ -n "$rest" ] && [ $(($(date +%s) - start)) -gt 4500 ]; then
		echo "stopped $(t) at minute $(elapsed), past 75 minutes, after part $p; not run in call $n:$rest" | tee $C/not-run.txt
		exit 5
	fi
done
echo "verdicts: $(grep -rh '^Verdict:' $OUT/A/runs $OUT/A/audits $OUT/B/runs 2> /dev/null | sort | uniq -c | paste -sd ' ')"
[ -e $OUT/A/summary.txt ] && grep -E '^result|^batch rule|^the book|claim:' $OUT/A/summary.txt
echo "complete $(t), minute $(elapsed)" > $C/done.txt
cat $C/done.txt
