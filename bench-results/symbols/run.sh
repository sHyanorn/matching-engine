# The slot of D069 in WSL2 on the laptop of D053: throughput and memory
# from 1 to 10,000 symbols. Run from a clone of this repository at the
# commit to measure, which must hold D069:
#
#   bash bench-results/symbols/run.sh       the slot (below)
#   bash bench-results/symbols/run.sh dry   outside any slot: no check and
#        one round; DRY_ROUNDS, DRY_COUNTS and DRY_IDLE change the size.
#        Its times are not results. It exits 1 if any run exited non-zero.
#   bash bench-results/symbols/run.sh probe  before the slot: makes once,
#        through WSL, the reads of the check (5 s of processor time), and
#        reads the power scheme, prints each value and whether it parsed,
#        and exits 1 if one did not. It writes nothing under ~/me-s3/out
#        and takes no lock; it is not a slot.
#
# Everything goes under ~/me-s3 (SYMBOLS_HOME): Go's caches, the test
# binary, the data directories and out/MODE, MODE being slot, slot2 or dry.
# In order:
#   1. go test -c of internal/engine with GOTOOLCHAIN=go1.27.5.
#   2. The start rule for exclusive slots (WSL's 1-minute load below 0.5
#      and 5-minute load below 1.0, read every 30 s for up to 20 minutes),
#      then the check of D053: WSL's 1-minute load below 0.5, mains power,
#      Windows' processors below 10% busy over 60 s, up to three attempts
#      5 minutes apart. The slot's minutes count from the passing attempt.
#      precheck.txt also gets Windows' power scheme and its sleep and
#      hibernate timeouts on mains power, read only.
#   3. A rehearsal at 10 symbols, not a result; a failure stops the call.
#   4. Memory: BenchmarkSymbolsMemory and BenchmarkEngineSymbolsMemory at
#      every count, resting and empty, 3 runs; the engine with resting
#      orders once per count.
#   5. Idle CPU: BenchmarkEngineIdle, 3 runs of 60 s.
#   6. Throughput: 10 rounds of BenchmarkSymbols and BenchmarkEngineSymbols,
#      uniform and zipf, at every count; round r starts at the r-th count.
#      No round starts past minute 75; the rounds not run are listed in
#      not-run.txt.
# Each run is a process of its own, stopped after 30 minutes (memory) or 15
# (the rest); a run that is stopped is recorded with its exit code like any
# other and the slot goes on. out/MODE gets env.txt, precheck.txt,
# runs.txt (each run with its UTC start and end and exit code), logs/ (each
# run's output), the benchmark lines in book/ and engine/{uniform,zipf}.txt
# and memory/{book,engine,idle}.txt, and done.txt last. On exit, whatever
# the outcome, all of out/ is packed into ~/me-s3/symbols-out-TIME.tgz and
# copied to the Windows user's Downloads folder.
#
# Interrupted: a call that stops before the first measured run (during the
# build, the check or the rehearsal) leaves nothing measured, and the same
# command starts the slot again. A slot that stops after it is marked
# interrupted.txt, and the same command, in a new quiet hour, runs slot2,
# the one new complete slot D055 allows; both are published. After that,
# or once a slot is complete, nothing runs.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../.." && pwd)
B=${SYMBOLS_HOME:-$HOME/me-s3}
t() { date -u +%FT%TZ; }
PS=/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe
TP=/mnt/c/Windows/System32/typeperf.exe
PC=/mnt/c/Windows/System32/powercfg.exe
num='^[0-9]+(\.[0-9]+)?$'

# The reads of the check of D053, through WSL's interop with Windows.
power_online() { "$PS" -NoProfile -Command '(Get-CimInstance -Namespace root/wmi -ClassName BatteryStatus).PowerOnline' 2>&1 | tr -d '\r'; }
# cpu_sample CSV SECONDS: Windows' processor time, one sample a second.
cpu_sample() { "$TP" '\Processor Information(_Total)\% Processor Time' -si 1 -sc "$2" 2>&1 | tr -d '\r' > "$1"; }
# cpu_mean CSV MIN: the mean of the samples in CSV, empty below MIN samples;
# cpu_samples CSV: how many samples it holds.
cpu_mean() { awk -F'","' -v min="$2" 'NR > 1 && NF == 2 { gsub(/"/, "", $2); if ($2 ~ /^[0-9.]+$/) { s += $2; n++ } } END { if (n >= min) printf "%.2f", s / n }' "$1"; }
cpu_samples() { awk -F'","' 'NR > 1 && NF == 2 { gsub(/"/, "", $2); if ($2 ~ /^[0-9.]+$/) n++ } END { print n + 0 }' "$1"; }
# idle_after ALIAS: seconds of idle before Windows sleeps (STANDBYIDLE) or
# hibernates (HIBERNATEIDLE) on mains power, 0 for never. In powercfg's
# answer the last two numbers are the AC and DC values, in any language.
idle_after() { "$PC" /query SCHEME_CURRENT SUB_SLEEP "$1" 2> /dev/null | tr -d '\r' | grep -o '0x[0-9a-fA-F]*' | tail -2 | head -1 | { read -r v && echo $((v)); }; }
# power_settings: the active scheme and the two timeouts on mains power.
power_settings() {
	local s
	echo "power scheme: $("$PC" /getactivescheme 2>&1 | tr -d '\r')"
	for s in STANDBYIDLE HIBERNATEIDLE; do echo "$s on mains power, seconds (0: never): $(idle_after $s)"; done
}

counts=(1 10 100 1000 3000 10000)
rounds=10 memruns=3 idle=60s cap=4500 mode=slot
case ${1:-} in
"") ;;
dry)
	mode=dry rounds=${DRY_ROUNDS:-1} memruns=1 idle=${DRY_IDLE:-5s}
	read -ra counts <<< "${DRY_COUNTS:-${counts[*]}}"
	;;
probe) ;;
*) echo "usage: bash run.sh [dry|probe]" >&2; exit 2 ;;
esac

# probe: the reads of the check once, before any slot. It writes only a
# temporary file, outside ~/me-s3.
if [ "${1:-}" = probe ]; then
	. "$R/bench-results/harness-laptop/slot/check.sh"
	ok=1
	# say LABEL VALUE PATTERN prints a value and whether it parsed.
	say() {
		if [[ $2 =~ $3 ]]; then echo "$1: '$2', parsed"; else echo "$1: '$2', NOT PARSED"; ok=; fi
	}
	echo "probe at $(t), from $(git -C "$R" rev-parse HEAD)"
	read -r l1 _ < /proc/loadavg
	say "WSL 1-minute load" "$l1" "$num"
	power=$(power_online)
	say "mains power" "$power" '^(True|False)$'
	csv=$(mktemp)
	cpu_sample "$csv" 5
	cpu=$(cpu_mean "$csv" 4)
	say "Windows busy over 5 s, mean % of $(cpu_samples "$csv") samples" "$cpu" "$num"
	rm -f "$csv"
	if check_pass "$l1" "$cpu" "$power"; then echo "the check would pass on these values"; else echo "the check would fail on these values"; fi
	echo "power scheme: $("$PC" /getactivescheme 2>&1 | tr -d '\r')"
	sleep_s=$(idle_after STANDBYIDLE) hib_s=$(idle_after HIBERNATEIDLE)
	say "sleep after, seconds" "$sleep_s" '^[0-9]+$'
	say "hibernate after, seconds" "$hib_s" '^[0-9]+$'
	for v in "$sleep_s" "$hib_s"; do
		if [[ $v =~ ^[0-9]+$ ]] && [ "$v" -gt 0 ]; then echo "Windows sleeps or hibernates after $v s idle on mains power: set both to Never for the slot"; fi
	done
	win=$("$PS" -NoProfile -Command '[Environment]::GetFolderPath("UserProfile")' 2> /dev/null | tr -d '\r')
	if [ -n "$win" ] && [ -d "$(wslpath "$win" 2> /dev/null)/Downloads" ]; then echo "the archive goes to $win\\Downloads"; else echo "no Windows Downloads folder found ('$win'); the archive stays in $B"; ok=; fi
	echo "open files: soft $(ulimit -Sn), hard $(ulimit -Hn)"
	if [ -n "$ok" ]; then echo "probe: every read parsed"; exit 0; fi
	echo "probe: a read did not parse; tell the PM before any slot"
	exit 1
fi

mkdir -p "$B/out" "$B/bin" "$B/tmp" "$B/run"
exec 9> "$B/lock"
if ! flock -n 9; then echo "run.sh already runs"; exit 3; fi
export GOTOOLCHAIN=go1.27.5 GOPATH=$B/gopath GOCACHE=$B/gocache GOFLAGS=-mod=readonly TMPDIR=$B/tmp
unset GOMAXPROCS GOGC GODEBUG
# The laptop's Go of D055, unless a go is on PATH; it fetches go1.27.5.
command -v go > /dev/null || export PATH=$HOME/me-s1/opt/go/bin:$PATH
if ! command -v go > /dev/null; then echo "no go on PATH or in ~/me-s1/opt/go/bin; nothing runs"; exit 2; fi

# The tarball of out/ on every exit.
pack() {
	local stamp f win
	stamp=$(date -u +%Y%m%dT%H%M%SZ)
	f=$B/symbols-out-$stamp.tgz
	tar -C "$B" -czf "$f" out
	echo "packed $f"
	win=$("$PS" -NoProfile -Command '[Environment]::GetFolderPath("UserProfile")' 2> /dev/null | tr -d '\r')
	if [ -n "$win" ] && cp "$f" "$(wslpath "$win")/Downloads/" 2> /dev/null; then echo "copied to $win\\Downloads"; fi
}

# The state of a slot directory: done, measured (a measured run started
# and the slot did not finish) or none.
state() {
	if [ -e "$1/done.txt" ]; then echo done; elif [ -e "$1/measured" ]; then echo measured; else echo none; fi
}
if [ $mode = slot ]; then
	case $(state "$B/out/slot") in
	done) echo "the slot is complete (out/slot/done.txt); nothing runs"; exit 2 ;;
	measured)
		[ -e "$B/out/slot/interrupted.txt" ] || echo "interrupted: found at $(t) with measured runs and no done.txt" > "$B/out/slot/interrupted.txt"
		case $(state "$B/out/slot2") in
		done) echo "slot2 is complete; nothing runs"; exit 2 ;;
		measured) echo "slot2 was interrupted too; D055 allows one new slot only, so nothing runs"; exit 2 ;;
		esac
		mode=slot2
		;;
	esac
fi
OUT=$B/out/$mode
[ $mode = dry ] && rm -rf "$OUT"
mkdir -p "$OUT/logs" "$OUT/book" "$OUT/engine" "$OUT/memory"
trap pack EXIT
echo "mode $mode, out $OUT, call at $(t)" | tee -a "$OUT/calls.txt"

# The commit holds D069 and nothing is changed in the clone.
head=$(git -C "$R" rev-parse HEAD)
if ! grep -q '^## D069 ' "$R/docs/DECISIONS.md"; then echo "docs/DECISIONS.md at $head has no D069; nothing runs"; exit 2; fi
if [ $mode != dry ] && [ -n "$(git -C "$R" status --porcelain)" ]; then echo "the clone has uncommitted changes; nothing runs"; exit 2; fi

# 10,000 symbols hold up to two files open each.
soft=$(ulimit -Sn) hard=$(ulimit -Hn)
if [ "$hard" != unlimited ] && [ "$hard" -lt 20088 ]; then
	echo "the hard limit on open files is $hard, below the 20,088 that 10,000 symbols and 32 connections need (D072); raise it and start again"
	exit 2
fi

echo "build $(t)"
if ! (cd "$R" && go version && go test -c -o "$B/bin/engine.test" ./internal/engine) > "$OUT/build.txt" 2>&1; then
	cat "$OUT/build.txt"
	echo "the build failed; nothing runs"
	exit 2
fi

. "$R/bench-results/harness-laptop/slot/check.sh"
start=$(date +%s)
if [ $mode != dry ]; then
	calm=
	for ((i = 0; i <= 40; i++)); do
		read -r l1 l5 _ < /proc/loadavg
		echo "load wait $(t): WSL 1-minute load $l1, 5-minute load $l5" | tee -a "$OUT/precheck.txt"
		if awk -v a="$l1" -v b="$l5" 'BEGIN { exit !(a < 0.5 && b < 1.0) }'; then calm=1; break; fi
		[ $i = 40 ] || sleep 30
	done
	if [ -z "$calm" ]; then echo "WSL's load stayed at or above 0.5 or 1.0 for 20 minutes; nothing runs"; exit 1; fi
	power_settings | tee -a "$OUT/precheck.txt"
	pass=
	for ((attempt = 1; attempt <= 3; attempt++)); do
		[ $attempt = 1 ] || sleep 300
		start=$(date +%s)
		at=$(date -u -d @"$start" +%FT%TZ)
		csv=$OUT/precheck-${at//:/}.csv
		{
			echo "== attempt $attempt at $at"
			load=$(cat /proc/loadavg)
			echo "WSL loadavg: $load"
			power=$(power_online)
			echo "mains power: $power"
			cpu_sample "$csv" 60
			cpu=$(cpu_mean "$csv" 55)
			echo "Windows busy over 60 s, mean %: ${cpu:-none} ($(cpu_samples "$csv") samples)"
			if check_pass "${load%% *}" "$cpu" "$power"; then echo pass; else echo fail; fi
		} 2>&1 | tee -a "$OUT/precheck.txt"
		if [ "$(tail -1 "$OUT/precheck.txt")" = pass ]; then pass=1; break; fi
	done
	if [ -z "$pass" ]; then echo "three failures: nothing runs"; exit 1; fi
	echo "minutes count from $at, the start of attempt $attempt" >> "$OUT/precheck.txt"
fi
elapsed() { echo $((($(date +%s) - start) / 60)); }

n=1
while [ -e "$OUT/env-$n.txt" ]; do n=$((n + 1)); done
{
	echo "mode: $mode, call $n, started $(t), minutes counted from $(date -u -d @"$start" +%FT%TZ)"
	echo "code: head $head, tree $(git -C "$R" rev-parse 'HEAD^{tree}'), uncommitted changes: $(git -C "$R" status --porcelain | wc -l) files"
	echo "protocol: D069, last changed in $(TZ=UTC git -C "$R" log -1 -s --format='%H %cd' --date=format-local:%FT%TZ -L '/^## D069 /,/^- Alternatives:/:docs/DECISIONS.md')"
	echo "go: $(go version), GOTOOLCHAIN=$GOTOOLCHAIN; binary sha256 $(sha256sum "$B/bin/engine.test" | cut -d' ' -f1)"
	echo "GOMAXPROCS: unset, the default, $(getconf _NPROCESSORS_ONLN) here; GOGC: unset, the default 100; no nice, no taskset"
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
# its own, its output to logs/PART, its benchmark line to FILE. A run that
# exits 0 without a benchmark line is recorded with exit 9. A run still
# going after its time limit gets SIGQUIT, which writes every goroutine's
# stack to its log, and is recorded with exit 124. The limit is set by
# timeout, as -test.timeout does not cover benchmarks; the slowest runs
# took under 3 minutes (memory) and 1 minute (the rest) in a test container.
run() {
	local part=$1 file=$2 round=$3 pat=$4 log st rc=0 to=15m
	shift 4
	[ "$part" = memory ] && to=30m
	mkdir -p "$OUT/logs/$part"
	log=$OUT/logs/$part/$(echo "${pat//[\$^]/}" | tr '/' '-')-$round.txt
	st=$(t)
	(cd "$B/run" && timeout -s QUIT -k 1m "$to" "$B/bin/engine.test" -test.run '^$' -test.bench "$pat" -test.benchtime 1x -test.count 1 "$@") > "$log" 2>&1 || rc=$?
	[ -s "$file" ] || grep -E '^(goos|goarch|pkg|cpu):' "$log" > "$file"
	grep -E '^Benchmark.* ns/op' "$log" >> "$file" || { [ $rc != 0 ] || rc=9; }
	echo "$part ${pat//[\$^]/} round $round start $st end $(t) exit $rc" >> "$OUT/runs.txt"
	rm -rf "${TMPDIR:?}"/*
	return $rc
}
case_of() { echo "^$1\$/^S=$2\$/^$3\$"; } # BENCH COUNT KEY=VALUE

echo "rehearsal $(t)"
mkdir -p "$OUT/rehearsal"
for b in BenchmarkSymbols BenchmarkEngineSymbols; do
	if ! run rehearsal "$OUT/rehearsal/$b.txt" 1 "$(case_of $b 10 dist=uniform)"; then
		echo "the rehearsal failed ($b, logs/rehearsal); no measured run started"
		exit 6
	fi
done

echo "measured from $(t), minute $(elapsed)" > "$OUT/measured"
echo "memory $(t), minute $(elapsed)"
for ((r = 1; r <= memruns; r++)); do
	for s in "${counts[@]}"; do
		for shape in resting empty; do
			run memory "$OUT/memory/book.txt" $r "$(case_of BenchmarkSymbolsMemory $s shape=$shape)"
			if [ $shape = empty ] || [ $r = 1 ]; then
				run memory "$OUT/memory/engine.txt" $r "$(case_of BenchmarkEngineSymbolsMemory $s shape=$shape)"
			fi
		done
	done
done
echo "idle $(t), minute $(elapsed)"
for ((r = 1; r <= memruns; r++)); do
	run idle "$OUT/memory/idle.txt" $r '^BenchmarkEngineIdle$/^S=10000$' -idle-time="$idle"
done

for ((r = 1; r <= rounds; r++)); do
	if [ $(($(date +%s) - start)) -gt $cap ]; then
		echo "stopped $(t) at minute $(elapsed), past minute $((cap / 60)), before round $r; rounds $r to $rounds not run" | tee "$OUT/not-run.txt"
		break
	fi
	echo "round $r $(t), minute $(elapsed)"
	for ((k = 0; k < ${#counts[@]}; k++)); do
		s=${counts[$(((r - 1 + k) % ${#counts[@]}))]}
		for d in uniform zipf; do
			run book "$OUT/book/$d.txt" $r "$(case_of BenchmarkSymbols $s dist=$d)"
			run engine "$OUT/engine/$d.txt" $r "$(case_of BenchmarkEngineSymbols $s dist=$d)"
		done
	done
done
echo "exits: $(awk '{print $NF}' "$OUT/runs.txt" | sort | uniq -c | paste -sd ' ')"
echo "complete $(t), minute $(elapsed), call $n" | tee "$OUT/done.txt"
# A dry run fails on any run that failed; a slot records every exit and
# ends here.
if [ $mode = dry ] && awk '$NF != 0 { bad = 1 } END { exit !bad }' "$OUT/runs.txt"; then
	echo "a run exited non-zero (runs.txt)"
	exit 1
fi
