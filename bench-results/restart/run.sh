# The slot of D075 in WSL2 on the laptop of D053: restart time with a
# snapshot. Run from a clone of this repository at the commit to measure,
# which must hold D075:
#
#   bash bench-results/restart/run.sh       the slot (below)
#   bash bench-results/restart/run.sh dry   outside any slot: no check; the
#        capped flow at k = 1 and 10 (DRY_KS), the other sets at k = 1, and
#        one round of throughput (DRY_ROUNDS). Its times are not results.
#        It exits 1 if any run exited non-zero.
#   bash bench-results/restart/run.sh ci    as dry, on the capped flow at
#        k = 1 alone, one start of each kind and no throughput, for CI.
#
# Before the slot, bash bench-results/symbols/run.sh probe makes the reads
# of the check once and says whether each parsed.
#
# Everything goes under ~/me-s4 (RESTART_HOME): Go's caches, the test
# binaries, the sets and out/MODE, MODE being slot, slot2 or dry. In order:
#   1. go test -c of internal/engine at this commit and at the commit
#      before segments, the parent of the first commit with SegmentSize.
#   2. The start rule for exclusive slots and the check of D053, as
#      bench-results/symbols/run.sh has them.
#   3. Each set is written (TestWriteRestartSet) and checked: a start from
#      its snapshots must give every symbol the state, client_id names and
#      order counter that a replay of every record gives
#      (TestRestartMatchesReplay). The starts of the check are untimed. A
#      set that differs voids the slot, which ends there. The sets: the
#      capped flow on one symbol at k = 1, 10 and 100, which the rule
#      judges; the uncapped flow and the capped flow with a client_id on
#      every order at k = 1 and 10; 10,000 symbols at k = 10. The whole log
#      of a set the rule does not judge is deleted once checked.
#   4. Three starts of each judged set that replay every record, the sets
#      in an order that moves one on each round; then the whole logs go.
#   5. An untimed start of every set from its snapshots, then 10 rounds,
#      each starting every set once from its snapshots (BenchmarkRestart),
#      in an order that moves one set on each round.
#   6. BenchmarkEngineSymbols, uniform, at 1 and 10,000 symbols, 5 rounds:
#      the commit before segments, this commit, and this commit with small
#      segments (-segment-size 802,816 bytes, 2^14 records, at 1 symbol and
#      1,568 bytes, 32 records, at 10,000), which also reports how long each
#      seal held its symbol; the cases in an order that moves one on each
#      round.
#   7. summary.txt: each set's median, least and most restart time, and the
#      rule: pass if the largest median of the judged sets is under twice
#      the smallest.
# Each run is a process of its own, stopped after 30 minutes (writing or
# checking a set) or 15 (the rest); a run that is stopped is recorded with
# its exit code like any other and the slot goes on. out/MODE gets env.txt,
# precheck.txt, runs.txt (each run with its UTC start and end and exit
# code), logs/ (each run's output), sets.txt and check.txt (what each set
# holds and its check), full.txt, warm.txt and restart.txt (set, round and
# seconds of each start), engine/{before,head,small}.txt (the benchmark
# lines), summary.txt and done.txt last. On exit, whatever the outcome, all
# of out/ is packed into ~/me-s4/restart-out-TIME.tgz and copied to the
# Windows user's Downloads folder.
#
# Interrupted: a call that stops before the first measured run (step 4)
# leaves nothing measured, and the same command starts the slot again. A
# slot that stops after it is marked interrupted.txt, and the same command,
# in a new quiet hour, runs slot2, the one new complete slot D055 allows;
# both are published. After that, or once a slot is complete, nothing runs.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../.." && pwd)
B=${RESTART_HOME:-$HOME/me-s4}
t() { date -u +%FT%TZ; }
PS=/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe
TP=/mnt/c/Windows/System32/typeperf.exe
PC=/mnt/c/Windows/System32/powercfg.exe

# The reads of the check of D053, as in bench-results/symbols/run.sh.
power_online() { "$PS" -NoProfile -Command '(Get-CimInstance -Namespace root/wmi -ClassName BatteryStatus).PowerOnline' 2>&1 | tr -d '\r'; }
cpu_sample() { "$TP" '\Processor Information(_Total)\% Processor Time' -si 1 -sc "$2" 2>&1 | tr -d '\r' > "$1"; }
cpu_mean() { awk -F'","' -v min="$2" 'NR > 1 && NF == 2 { gsub(/"/, "", $2); if ($2 ~ /^[0-9.]+$/) { s += $2; n++ } } END { if (n >= min) printf "%.2f", s / n }' "$1"; }
cpu_samples() { awk -F'","' 'NR > 1 && NF == 2 { gsub(/"/, "", $2); if ($2 ~ /^[0-9.]+$/) n++ } END { print n + 0 }' "$1"; }
idle_after() { "$PC" /query SCHEME_CURRENT SUB_SLEEP "$1" 2> /dev/null | tr -d '\r' | grep -o '0x[0-9a-fA-F]*' | tail -2 | head -1 | { read -r v && echo $((v)); }; }
power_settings() {
	local s
	echo "power scheme: $("$PC" /getactivescheme 2>&1 | tr -d '\r')"
	for s in STANDBYIDLE HIBERNATEIDLE; do echo "$s on mains power, seconds (0: never): $(idle_after $s)"; done
}

# A set is NAME FLOW SYMBOLS K; the rule judges the first three.
judged=("capped-k1 capped 1 1" "capped-k10 capped 1 10" "capped-k100 capped 1 100")
reported=("uncapped-k1 uncapped 1 1" "uncapped-k10 uncapped 1 10" "named-k1 named 1 1" "named-k10 named 1 10" "capped-s10000-k10 capped 10000 10")
rounds=10 fulls=3 erounds=5 mode=slot
case ${1:-} in
"") ;;
dry)
	mode=dry erounds=${DRY_ROUNDS:-1} judged=()
	for k in ${DRY_KS:-1 10}; do judged+=("capped-k$k capped 1 $k"); done
	reported=("uncapped-k1 uncapped 1 1" "named-k1 named 1 1" "capped-s10000-k1 capped 10000 1")
	;;
ci) mode=dry rounds=1 fulls=1 erounds=0 judged=("capped-k1 capped 1 1") reported=() ;;
*) echo "usage: bash run.sh [dry|ci]" >&2; exit 2 ;;
esac
sets=("${judged[@]}" "${reported[@]}")

mkdir -p "$B/out" "$B/bin" "$B/tmp" "$B/run"
exec 9> "$B/lock"
if ! flock -n 9; then echo "run.sh already runs"; exit 3; fi
export GOTOOLCHAIN=go1.27.5 GOPATH=$B/gopath GOCACHE=$B/gocache GOFLAGS=-mod=readonly TMPDIR=$B/tmp
unset GOMAXPROCS GOGC GODEBUG
command -v go > /dev/null || export PATH=$HOME/me-s1/opt/go/bin:$PATH
if ! command -v go > /dev/null; then echo "no go on PATH or in ~/me-s1/opt/go/bin; nothing runs"; exit 2; fi

pack() {
	local stamp f win
	stamp=$(date -u +%Y%m%dT%H%M%SZ)
	f=$B/restart-out-$stamp.tgz
	tar -C "$B" -czf "$f" out
	echo "packed $f"
	win=$("$PS" -NoProfile -Command '[Environment]::GetFolderPath("UserProfile")' 2> /dev/null | tr -d '\r')
	if [ -n "$win" ] && cp "$f" "$(wslpath "$win")/Downloads/" 2> /dev/null; then echo "copied to $win\\Downloads"; fi
}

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
mkdir -p "$OUT/logs" "$OUT/engine"
trap pack EXIT
echo "mode $mode, out $OUT, call at $(t)" | tee -a "$OUT/calls.txt"

head=$(git -C "$R" rev-parse HEAD)
if ! grep -q '^## D075 ' "$R/docs/DECISIONS.md"; then echo "docs/DECISIONS.md at $head has no D075; nothing runs"; exit 2; fi
if [ $mode != dry ] && [ -n "$(git -C "$R" status --porcelain)" ]; then echo "the clone has uncommitted changes; nothing runs"; exit 2; fi
before=none
if [ $erounds -gt 0 ]; then
	seg=$(git -C "$R" log --reverse --format=%H -S'SegmentSize int64' -- internal/engine/engine.go | head -1)
	if [ -z "$seg" ]; then echo "no commit adds SegmentSize to internal/engine/engine.go; nothing runs"; exit 2; fi
	before=$(git -C "$R" rev-parse "$seg^")
fi

soft=$(ulimit -Sn) hard=$(ulimit -Hn)
if [ "$hard" != unlimited ] && [ "$hard" -lt 20088 ]; then
	echo "the hard limit on open files is $hard, below the 20,088 that 10,000 symbols and 32 connections need (D072); raise it and start again"
	exit 2
fi
rm -rf "$B/sets" "${TMPDIR:?}"/*
need=10
[ $mode = dry ] && need=2
if [ "$(df --output=avail -BG "$B" | tail -1 | tr -dc 0-9)" -lt $need ]; then
	echo "under $need GB free under $B; free some and start again"
	exit 2
fi

echo "build $(t)"
rm -rf "$B/before" "$B/bin/before.test"
mkdir -p "$B/before"
if ! (cd "$R" && go version && go test -c -o "$B/bin/engine.test" ./internal/engine &&
	if [ $erounds -gt 0 ]; then
		git -C "$R" archive "$before" | tar -x -C "$B/before" &&
			cd "$B/before" && go test -c -o "$B/bin/before.test" ./internal/engine
	fi) > "$OUT/build.txt" 2>&1; then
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
	echo "code: head $head, tree $(git -C "$R" rev-parse 'HEAD^{tree}'), uncommitted changes: $(git -C "$R" status --porcelain | wc -l) files; before segments: $before"
	echo "protocol: D075, last changed in $(TZ=UTC git -C "$R" log -1 -s --format='%H %cd' --date=format-local:%FT%TZ -L '/^## D075 /,/^- Alternatives:/:docs/DECISIONS.md')"
	echo "go: $(go version), GOTOOLCHAIN=$GOTOOLCHAIN; engine.test sha256 $(sha256sum "$B/bin/engine.test" | cut -d' ' -f1), before.test sha256 $([ -e "$B/bin/before.test" ] && sha256sum "$B/bin/before.test" | cut -d' ' -f1 || echo none)"
	echo "GOMAXPROCS: unset, the default, $(getconf _NPROCESSORS_ONLN) here; GOGC: unset, the default 100; no nice, no taskset"
	echo "os: $(uname -srm), $(nproc) CPUs allowed, cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2> /dev/null)"
	echo "kernel boot id: $(cat /proc/sys/kernel/random/boot_id)"
	echo "loadavg at start: $(cat /proc/loadavg)"
	echo "memory: $(free -m | awk '/^Mem:/ {print $2 " MiB total, " $7 " MiB available"}')"
	echo "data: $B on $(findmnt -no SOURCE,FSTYPE,OPTIONS -T "$B"), $(df --output=avail -BG "$B" | tail -1 | tr -d ' ') free"
	echo "open files: soft $soft, hard $hard (Go raises the soft limit to the hard one)"
	lscpu
} > "$OUT/env-$n.txt"

# run PART LABEL LIMIT BIN ARGS...: one run in a process of its own, its
# output to logs/PART/LABEL.txt and a line in runs.txt. A run still going
# after LIMIT gets SIGQUIT, which writes every goroutine's stack to its
# log, and is recorded with exit 124.
run() {
	local part=$1 label=$2 to=$3 bin=$4 st rc=0
	shift 4
	mkdir -p "$OUT/logs/$part"
	log=$OUT/logs/$part/$label.txt
	st=$(t)
	(cd "$B/run" && timeout -s QUIT -k 1m "$to" "$bin" "$@") > "$log" 2>&1 || rc=$?
	echo "$part $label start $st end $(t) exit $rc" >> "$OUT/runs.txt"
	return $rc
}
# start PART LABEL DIR SYMBOLS FILE TAG: one BenchmarkRestart; its seconds
# go to FILE after TAG. A run with no benchmark line is recorded with exit 9.
start() {
	local rc=0 ns
	run "$1" "$2" 15m "$B/bin/engine.test" -test.run '^$' -test.bench '^BenchmarkRestart$' -test.benchtime 1x -test.count 1 -restart-dir "$3" -restart-symbols "$4" || rc=$?
	ns=$(awk '/^BenchmarkRestart/ { for (i = 1; i < NF; i++) if ($(i + 1) == "ns/op") print $i }' "$log")
	if [ -n "$ns" ]; then
		echo "$6 $(awk -v n="$ns" 'BEGIN { printf "%.6f", n / 1e9 }')" >> "$5"
	elif [ $rc = 0 ]; then
		rc=9
		sed -i '$ s/exit 0$/exit 9/' "$OUT/runs.txt"
	fi
	return $rc
}

echo "sets $(t)"
for s in "${sets[@]}"; do
	read -r name flow syms k <<< "$s"
	d=$B/sets/$name
	echo "set $name $(t)"
	if ! run sets "write-$name" 30m "$B/bin/engine.test" -test.run '^TestWriteRestartSet$' -test.v -restart-dir "$d" -restart-flow "$flow" -restart-symbols "$syms" -restart-k "$k"; then
		echo "set $name was not written (logs/sets/write-$name.txt); nothing is measured, and the same command starts again"
		exit 5
	fi
	grep -h 'set:' "$log" | sed "s/^ *restart_bench_test.go:[0-9]*: set: /$name: /" >> "$OUT/sets.txt"
	rc=0
	run sets "check-$name" 30m "$B/bin/engine.test" -test.run '^TestRestartMatchesReplay$' -test.v -restart-dir "$d" -restart-symbols "$syms" || rc=$?
	echo "$name: exit $rc: $(grep -h 'restart_bench_test' "$log" | sed 's/^ *restart_bench_test.go:[0-9]*: //')" >> "$OUT/check.txt"
	if grep -q 'in another state than a replay' "$log"; then
		echo "void: set $name starts from its snapshots in another state than a replay of every record gives (logs/sets/check-$name.txt)" | tee "$OUT/void.txt"
		echo "the slot is void; nothing is measured" | tee "$OUT/done.txt"
		exit 4
	fi
	if [ $rc != 0 ]; then
		echo "the check of set $name failed (logs/sets/check-$name.txt); nothing is measured, and the same command starts again"
		exit 5
	fi
	case " ${judged[*]} " in
	*" $s "*) ;;
	*) rm -rf "$d/full" ;;
	esac
done

echo "measured from $(t), minute $(elapsed)" > "$OUT/measured"
echo "full replay $(t), minute $(elapsed)"
for ((r = 1; r <= fulls; r++)); do
	for ((i = 0; i < ${#judged[@]}; i++)); do
		read -r name _ syms _ <<< "${judged[$(((r - 1 + i) % ${#judged[@]}))]}"
		start full "$name-$r" "$B/sets/$name/full" "$syms" "$OUT/full.txt" "$name $r"
	done
done
for s in "${judged[@]}"; do
	read -r name _ <<< "$s"
	rm -rf "$B/sets/$name/full"
done

echo "warm $(t), minute $(elapsed)"
for s in "${sets[@]}"; do
	read -r name _ syms _ <<< "$s"
	start warm "$name" "$B/sets/$name/snap" "$syms" "$OUT/warm.txt" "$name"
done
for ((r = 1; r <= rounds; r++)); do
	echo "round $r $(t), minute $(elapsed)"
	for ((i = 0; i < ${#sets[@]}; i++)); do
		read -r name _ syms _ <<< "${sets[$(((r - 1 + i) % ${#sets[@]}))]}"
		start restart "$name-$r" "$B/sets/$name/snap" "$syms" "$OUT/restart.txt" "$name $r"
	done
done
rm -rf "$B/sets"

echo "throughput $(t), minute $(elapsed)"
cases=("before 1" "head 1" "small 1" "before 10000" "head 10000" "small 10000")
for ((r = 1; r <= erounds; r++)); do
	echo "throughput round $r $(t), minute $(elapsed)"
	for ((i = 0; i < ${#cases[@]}; i++)); do
		read -r v s <<< "${cases[$(((r - 1 + i) % ${#cases[@]}))]}"
		bin=$B/bin/engine.test args=()
		case $v in
		before) bin=$B/bin/before.test ;;
		small) if [ "$s" = 1 ]; then args=(-segment-size 802816); else args=(-segment-size 1568); fi ;;
		esac
		f=$OUT/engine/$v.txt rc=0
		run engine "$v-S$s-$r" 15m "$bin" -test.run '^$' -test.bench "^BenchmarkEngineSymbols\$/^S=$s\$/^dist=uniform\$" -test.benchtime 1x -test.count 1 "${args[@]}" || rc=$?
		[ -s "$f" ] || grep -E '^(goos|goarch|pkg|cpu):' "$log" > "$f"
		if ! grep -E '^Benchmark.* ns/op' "$log" >> "$f" && [ $rc = 0 ]; then sed -i '$ s/exit 0$/exit 9/' "$OUT/runs.txt"; fi
		rm -rf "${TMPDIR:?}"/*
	done
done

# summary.txt: per series and set, the starts and their median, least and
# most seconds; then the rule of D075 on the judged sets.
stats=$(for f in full restart; do
	[ -e "$OUT/$f.txt" ] || continue
	sort -k1,1 -k3,3g "$OUT/$f.txt" | awk -v f=$f '
		function out() { if (n) printf "%s %s %d %.6f %.6f %.6f\n", f, set, n, (n % 2 ? v[(n + 1) / 2] : (v[n / 2] + v[n / 2 + 1]) / 2), v[1], v[n] }
		$1 != set { out(); set = $1; n = 0 }
		{ v[++n] = $3 }
		END { out() }'
done)
names=()
for s in "${judged[@]}"; do read -r name _ <<< "$s"; names+=("$name"); done
{
	echo "series set starts median least most (seconds)"
	echo "$stats"
	echo "$stats" | awk -v want=${#judged[@]} -v sets=" ${names[*]} " -v rounds=$rounds '
		$1 == "restart" && index(sets, " " $2 " ") { m[$2] = $4; c[$2] = $3; k++ }
		END {
			if (k != want) { print "rule: not judged, " k + 0 " of " want " judged sets have starts"; exit }
			lo = -1
			for (s in m) { if (lo < 0 || m[s] < lo) lo = m[s]; if (m[s] > hi) hi = m[s]; if (c[s] != rounds) short = short " " s }
			printf "rule: largest median %.6f s, smallest %.6f s, ratio %.3f: %s\n", hi, lo, hi / lo, (hi < 2 * lo ? "pass" : "fail")
			if (short != "") print "fewer than " rounds " starts:" short
		}'
} > "$OUT/summary.txt"
cat "$OUT/summary.txt"
echo "exits: $(awk '{print $NF}' "$OUT/runs.txt" | sort | uniq -c | paste -sd ' ')"
echo "complete $(t), minute $(elapsed), call $n" | tee "$OUT/done.txt"
if [ $mode = dry ] && awk '$NF != 0 { bad = 1 } END { exit !bad }' "$OUT/runs.txt"; then
	echo "a run exited non-zero (runs.txt)"
	exit 1
fi
