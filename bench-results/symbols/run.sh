# Throughput and memory from 1 to 10,000 symbols (D069, on the machine of
# D100). Run from a clone of this repository at the commit to measure:
#
#   bash bench-results/symbols/run.sh
#
# Everything goes under ~/me-symbols (SYMBOLS_HOME): Go's caches, the test
# binary, the data directories and out. In order:
#   1. go test -c of internal/engine with GOTOOLCHAIN=go1.27.5.
#   2. Throughput: 10 rounds of BenchmarkSymbols and BenchmarkEngineSymbols,
#      uniform and zipf, at every count; round r starts at the r-th count.
#      With OLD, the source of an earlier version, its engine runs each case
#      too, right before the other in odd rounds and right after it in even.
#   3. Memory: BenchmarkSymbolsMemory and BenchmarkEngineSymbolsMemory at
#      every count, resting and empty, 3 runs; the engine with resting
#      orders once per count.
#   4. Idle CPU: BenchmarkEngineIdle, 3 runs of 60 s.
# Each run is a process of its own, stopped after 30 minutes (memory) or 15
# (the rest); a run that is stopped is recorded with its exit code like any
# other. out gets env-N.txt for the N-th call, runs.txt (each run with its
# UTC start and end and exit code), logs/ (each run's output), the benchmark
# lines of the runs that exited 0 in {uniform,zipf}.txt of book/, engine/ and,
# for OLD, engine-old/, and in memory/{book,engine,idle}.txt, and done.txt
# last. The call exits 1 if any run exited with a code other than 0 and 75, a
# void run (D100).
#
# The same command after a call that was cut short goes on with the first
# run that runs.txt does not have, and nothing in it is run again.
#
# Settings: COUNTS (symbol counts), ROUNDS (10), MEMRUNS (3) and IDLE (60s),
# whose smaller values check the script and give no results; UNTIL, in Unix
# seconds, after which no round of any of them starts, which not-run.txt
# then lists; and HOST_RECORD, a file to which bench-results/rented/host.py
# writes what others took of the machine during each run.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../.." && pwd)
B=${SYMBOLS_HOME:-$HOME/me-symbols}
t() { date -u +%FT%TZ; }
read -ra counts <<< "${COUNTS:-1 10 100 1000 3000 10000}"
rounds=${ROUNDS:-10} memruns=${MEMRUNS:-3} idle=${IDLE:-60s}
if [ $# != 0 ]; then echo "usage: bash run.sh" >&2; exit 2; fi

mkdir -p "$B/bin" "$B/tmp" "$B/run"
exec 9> "$B/lock"
if ! flock -n 9; then echo "run.sh already runs"; exit 3; fi
export GOTOOLCHAIN=go1.27.5 GOPATH=$B/gopath GOCACHE=$B/gocache GOFLAGS=-mod=readonly TMPDIR=$B/tmp
unset GOMAXPROCS GOGC GODEBUG
OUT=$B/out
if [ -e "$OUT/done.txt" ]; then echo "complete before; nothing runs"; exit 0; fi
mkdir -p "$OUT/logs" "$OUT/book" "$OUT/engine" "$OUT/memory" ${OLD:+"$OUT/engine-old"}
rm -rf "${TMPDIR:?}"/*

# A symbol holds up to two files open (D072).
most=$(printf '%s\n' "${counts[@]}" | sort -n | tail -1)
soft=$(ulimit -Sn) hard=$(ulimit -Hn)
if [ "$hard" != unlimited ] && [ "$hard" -lt $((2 * most + 88)) ]; then
	echo "the hard limit on open files is $hard, below the $((2 * most + 88)) that $most symbols and 32 connections need; raise it and start again"
	exit 2
fi

echo "build $(t)"
if ! { (cd "$R" && go version && go test -c -o "$B/bin/engine.test" ./internal/engine) &&
	{ [ -z "${OLD:-}" ] || (cd "$OLD" && go test -c -o "$B/bin/engine-old.test" ./internal/engine); }; } > "$OUT/build.txt" 2>&1; then
	cat "$OUT/build.txt"
	echo "the build failed; nothing runs"
	exit 2
fi

n=1
while [ -e "$OUT/env-$n.txt" ]; do n=$((n + 1)); done
{
	echo "call $n, started $(t); counts ${counts[*]}, $rounds rounds, $memruns runs of memory and idle, idle for $idle"
	echo "code: head $(git -C "$R" rev-parse HEAD), tree $(git -C "$R" rev-parse 'HEAD^{tree}'), uncommitted changes: $(git -C "$R" status --porcelain | wc -l) files"
	echo "go: $(go version), GOTOOLCHAIN=$GOTOOLCHAIN; binary sha256 $(sha256sum "$B/bin/engine.test" | cut -d' ' -f1)"
	[ -z "${OLD:-}" ] || echo "old: $OLD, binary sha256 $(sha256sum "$B/bin/engine-old.test" | cut -d' ' -f1)"
	echo "GOMAXPROCS: unset, the default, $(getconf _NPROCESSORS_ONLN) here; GOGC: unset, the default 100"
	echo "os: $(uname -srm), $(nproc) CPUs allowed, cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2> /dev/null)"
	echo "kernel boot id: $(cat /proc/sys/kernel/random/boot_id)"
	echo "clock source: $(cat /sys/devices/system/clocksource/clocksource0/current_clocksource)"
	echo "loadavg at start: $(cat /proc/loadavg)"
	echo "memory: $(free -m | awk '/^Mem:/ {print $2 " MiB total, " $7 " MiB available"}')"
	echo "data: $TMPDIR on $(findmnt -no SOURCE,FSTYPE,OPTIONS -T "$TMPDIR")"
	echo "open files: soft $soft, hard $hard (Go raises the soft limit to the hard one)"
	echo "threads-max: $(cat /proc/sys/kernel/threads-max)"
	echo "transparent huge pages: enabled $(cat /sys/kernel/mm/transparent_hugepage/enabled 2> /dev/null), defrag $(cat /sys/kernel/mm/transparent_hugepage/defrag 2> /dev/null); $(grep -E '^HugePages_Total' /proc/meminfo)"
	lscpu
} > "$OUT/env-$n.txt"

# run PART FILE ROUND PATTERN [ARGS]: one benchmark case in a process of
# its own, its output to logs/PART, its benchmark line to FILE if it exits 0.
# A run in runs.txt is not run again. A run that exits 0 without a benchmark
# line is recorded with exit 9. A run still going after its time limit gets
# SIGQUIT, which writes every goroutine's stack to its log, and is recorded
# with exit 124. The limit is set by timeout, as -test.timeout does not cover
# benchmarks; the slowest runs took under 3 minutes (memory) and 1 minute
# (the rest) in a test container.
run() {
	local part=$1 file=$2 round=$3 pat=$4 log st rc=0 to=15m label bin=engine
	local -a host=()
	shift 4
	label="$part ${pat//[\$^]/} round $round"
	grep -qsF -- "$label start" "$OUT/runs.txt" && return
	[ -z "${HOST_RECORD:-}" ] || host=(python3 -I "$R/bench-results/rented/host.py" run "$HOST_RECORD" "symbols $label")
	[ "$part" = memory ] && to=30m
	[ "$part" = engine-old ] && bin=engine-old
	mkdir -p "$OUT/logs/$part"
	log=$OUT/logs/$part/$(echo "${pat//[\$^]/}" | tr '/' '-')-$round.txt
	st=$(t)
	(cd "$B/run" && "${host[@]}" timeout -s QUIT -k 1m "$to" "$B/bin/$bin.test" -test.run '^$' -test.bench "$pat" -test.benchtime 1x -test.count 1 "$@") > "$log" 2>&1 || rc=$?
	[ -s "$file" ] || grep -E '^(goos|goarch|pkg|cpu):' "$log" > "$file"
	if [ $rc = 0 ]; then grep -E '^Benchmark.* ns/op' "$log" >> "$file" || rc=9; fi
	echo "$label start $st end $(t) exit $rc" >> "$OUT/runs.txt"
	rm -rf "${TMPDIR:?}"/*
	return $rc
}
case_of() { echo "^$1\$/^S=$2\$/^$3\$"; } # BENCH COUNT KEY=VALUE

# late PART ROUND: past UNTIL, no round starts.
late() {
	[ "$(date +%s)" -ge "${UNTIL:-9999999999}" ] || return
	echo "stopped $(t) before round $2 of $1, past the time for it" | tee -a "$OUT/not-run.txt"
}

engines=(engine engine)
[ -z "${OLD:-}" ] || engines=("engine engine-old" "engine-old engine")
for ((r = 1; r <= rounds; r++)); do
	late throughput $r && break
	echo "throughput round $r of $rounds $(t)"
	for ((k = 0; k < ${#counts[@]}; k++)); do
		s=${counts[$(((r - 1 + k) % ${#counts[@]}))]}
		for d in uniform zipf; do
			run book "$OUT/book/$d.txt" $r "$(case_of BenchmarkSymbols $s dist=$d)"
			for e in ${engines[r % 2]}; do
				run "$e" "$OUT/$e/$d.txt" $r "$(case_of BenchmarkEngineSymbols $s dist=$d)"
			done
		done
	done
done
for ((r = 1; r <= memruns; r++)); do
	late memory $r && break
	echo "memory round $r of $memruns $(t)"
	for s in "${counts[@]}"; do
		for shape in resting empty; do
			run memory "$OUT/memory/book.txt" $r "$(case_of BenchmarkSymbolsMemory $s shape=$shape)"
			if [ $shape = empty ] || [ $r = 1 ]; then
				run memory "$OUT/memory/engine.txt" $r "$(case_of BenchmarkEngineSymbolsMemory $s shape=$shape)"
			fi
		done
	done
	run idle "$OUT/memory/idle.txt" $r '^BenchmarkEngineIdle$/^S=10000$' -idle-time="$idle"
done
echo "exits: $(awk '{print $NF}' "$OUT/runs.txt" | sort | uniq -c | paste -sd ' ')"
echo "complete $(t), call $n" | tee "$OUT/done.txt"
if awk '$NF != 0 && $NF != 75 { bad = 1 } END { exit !bad }' "$OUT/runs.txt"; then
	echo "a run failed (runs.txt)"
	exit 1
fi
