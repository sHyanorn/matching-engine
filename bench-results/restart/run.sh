# Restart time with a snapshot (D075, on the machine of D100). Run from a
# clone of this repository at the commit to measure:
#
#   bash bench-results/restart/run.sh
#
# Everything goes under ~/me-restart (RESTART_HOME): Go's caches, the test
# binary, the sets and out. In order:
#   1. go test -c of internal/engine with GOTOOLCHAIN=go1.27.5.
#   2. Each set is written (TestWriteRestartSet) and checked: a start from
#      its snapshots must give every symbol the state, client_id names and
#      order counter that a replay of every record gives
#      (TestRestartMatchesReplay). The starts of the check are untimed. A
#      set that differs voids the measurement, which ends there. The sets:
#      the capped flow on one symbol at k = 1, 10 and 100, which the rule
#      judges; the uncapped flow and the capped flow with a client_id on
#      every order at k = 1 and 10; 10,000 symbols at k = 10. The whole log
#      of a set the rule does not judge is deleted once checked.
#   3. Three starts of each judged set that replay every record, the sets
#      in an order that moves one on each round; then the whole logs go.
#   4. An untimed start of every set from its snapshots, then 10 rounds,
#      each starting every set once from its snapshots (BenchmarkRestart),
#      in an order that moves one set on each round.
#   5. summary.txt: each set's median, least and most restart time, and the
#      rule: pass if the largest median of the judged sets is under twice
#      the smallest.
# The tests of step 2 name a benchmark that is not there, as without one the
# test binary runs them twice (D110).
# Each run is a process of its own, stopped after 30 minutes (writing or
# checking a set) or 15 (the rest); a run that is stopped is recorded with
# its exit code like any other. out gets env-N.txt for the N-th call,
# runs.txt (each run with its UTC start and end and exit code), logs/ (each
# run's output), sets.txt and check.txt (what each set holds and its check),
# full.txt, warm.txt and restart.txt (set, round and seconds of each start
# that exited 0), summary.txt and done.txt last. The call exits 1 if any run
# exited with a code other than 0 and 75, a void run (D100).
#
# The same command after a call that was cut short goes on with the first
# run that runs.txt does not have, and nothing in it is run again. Only the
# untimed starts are, as a restart may have emptied the page cache.
#
# Settings: JUDGED and REPORTED (the sets, each NAME:FLOW:SYMBOLS:K), ROUNDS
# (10) and FULLS (3), whose smaller values check the script and give no
# results; UNTIL, in Unix seconds, after which no set is written and no round
# starts, which not-run.txt then lists; and HOST_RECORD, as in
# bench-results/symbols/run.sh.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../.." && pwd)
B=${RESTART_HOME:-$HOME/me-restart}
t() { date -u +%FT%TZ; }
read -ra judged <<< "${JUDGED:-capped-k1:capped:1:1 capped-k10:capped:1:10 capped-k100:capped:1:100}"
read -ra reported <<< "${REPORTED-uncapped-k1:uncapped:1:1 uncapped-k10:uncapped:1:10 named-k1:named:1:1 named-k10:named:1:10 capped-s10000-k10:capped:10000:10}"
sets=("${judged[@]}" "${reported[@]}")
rounds=${ROUNDS:-10} fulls=${FULLS:-3}
if [ $# != 0 ]; then echo "usage: bash run.sh" >&2; exit 2; fi

mkdir -p "$B/bin" "$B/tmp" "$B/run" "$B/sets"
exec 9> "$B/lock"
if ! flock -n 9; then echo "run.sh already runs"; exit 3; fi
export GOTOOLCHAIN=go1.27.5 GOPATH=$B/gopath GOCACHE=$B/gocache GOFLAGS=-mod=readonly TMPDIR=$B/tmp
unset GOMAXPROCS GOGC GODEBUG
OUT=$B/out
if [ -e "$OUT/done.txt" ]; then echo "complete before; nothing runs"; exit 0; fi
mkdir -p "$OUT/logs"
rm -rf "${TMPDIR:?}"/*

# A symbol holds up to two files open (D072).
most=$(printf '%s\n' "${sets[@]}" | cut -d: -f3 | sort -n | tail -1)
soft=$(ulimit -Sn) hard=$(ulimit -Hn)
if [ "$hard" != unlimited ] && [ "$hard" -lt $((2 * most + 88)) ]; then
	echo "the hard limit on open files is $hard, below the $((2 * most + 88)) that $most symbols and 32 connections need; raise it and start again"
	exit 2
fi

echo "build $(t)"
if ! (cd "$R" && go version && go test -c -o "$B/bin/engine.test" ./internal/engine) > "$OUT/build.txt" 2>&1; then
	cat "$OUT/build.txt"
	echo "the build failed; nothing runs"
	exit 2
fi

n=1
while [ -e "$OUT/env-$n.txt" ]; do n=$((n + 1)); done
{
	echo "call $n, started $(t); sets ${sets[*]}, $rounds rounds, $fulls starts of each whole log"
	echo "code: head $(git -C "$R" rev-parse HEAD), tree $(git -C "$R" rev-parse 'HEAD^{tree}'), uncommitted changes: $(git -C "$R" status --porcelain | wc -l) files"
	echo "go: $(go version), GOTOOLCHAIN=$GOTOOLCHAIN; engine.test sha256 $(sha256sum "$B/bin/engine.test" | cut -d' ' -f1)"
	echo "GOMAXPROCS: unset, the default, $(getconf _NPROCESSORS_ONLN) here; GOGC: unset, the default 100"
	echo "os: $(uname -srm), $(nproc) CPUs allowed, cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2> /dev/null)"
	echo "kernel boot id: $(cat /proc/sys/kernel/random/boot_id)"
	echo "loadavg at start: $(cat /proc/loadavg)"
	echo "memory: $(free -m | awk '/^Mem:/ {print $2 " MiB total, " $7 " MiB available"}')"
	echo "data: $B on $(findmnt -no SOURCE,FSTYPE,OPTIONS -T "$B"), $(df --output=avail -BG "$B" | tail -1 | tr -d ' ') free"
	echo "open files: soft $soft, hard $hard (Go raises the soft limit to the hard one)"
	lscpu
} > "$OUT/env-$n.txt"

# ran PART LABEL: whether runs.txt has the run.
ran() { grep -qsF -- "$1 $2 start" "$OUT/runs.txt"; }
# late WHAT: past UNTIL, no set is written and no round starts.
late() {
	[ "$(date +%s)" -ge "${UNTIL:-9999999999}" ] || return
	echo "stopped $(t) before $1, past the time for it" | tee -a "$OUT/not-run.txt"
}
# run PART LABEL LIMIT ARGS...: one run of the test binary in a process of
# its own, its output to logs/PART/LABEL.txt and a line in runs.txt. A run
# still going after LIMIT gets SIGQUIT, which writes every goroutine's stack
# to its log, and is recorded with exit 124.
run() {
	local part=$1 label=$2 to=$3 st rc=0
	local -a host=()
	shift 3
	[ -z "${HOST_RECORD:-}" ] || host=(python3 -I "$R/bench-results/rented/host.py" run "$HOST_RECORD" "restart $part $label")
	mkdir -p "$OUT/logs/$part"
	log=$OUT/logs/$part/$label.txt
	st=$(t)
	(cd "$B/run" && "${host[@]}" timeout -s QUIT -k 1m "$to" "$B/bin/engine.test" "$@") > "$log" 2>&1 || rc=$?
	echo "$part $label start $st end $(t) exit $rc" >> "$OUT/runs.txt"
	return $rc
}
# start PART LABEL DIR SYMBOLS FILE TAG: one BenchmarkRestart; its seconds
# go to FILE after TAG if it exits 0. A run with no benchmark line is
# recorded with exit 9. A run in runs.txt is not run again.
start() {
	local rc=0 ns
	ran "$1" "$2" && return
	run "$1" "$2" 15m -test.run '^$' -test.bench '^BenchmarkRestart$' -test.benchtime 1x -test.count 1 -restart-dir "$3" -restart-symbols "$4" || rc=$?
	[ $rc = 0 ] || return $rc
	ns=$(awk '/^BenchmarkRestart/ { for (i = 1; i < NF; i++) if ($(i + 1) == "ns/op") print $i }' "$log")
	if [ -n "$ns" ]; then
		echo "$6 $(awk -v n="$ns" 'BEGIN { printf "%.6f", n / 1e9 }')" >> "$5"
	else
		sed -i '$ s/exit 0$/exit 9/' "$OUT/runs.txt"
		return 9
	fi
}
# ok RC: a run that failed and is not only void.
ok() { [ "$1" = 0 ] || [ "$1" = 75 ]; }

echo "sets $(t)"
ready=()
for s in "${sets[@]}"; do
	IFS=: read -r name flow syms k <<< "$s"
	d=$B/sets/$name
	if ! ran sets "check-$name"; then
		late "set $name" && continue
		echo "set $name $(t)"
		rc=0
		if ! ran sets "write-$name"; then
			rm -rf "$d"
			run sets "write-$name" 30m -test.run '^TestWriteRestartSet$' -test.bench '^$' -test.v -restart-dir "$d" -restart-flow "$flow" -restart-symbols "$syms" -restart-k "$k" || rc=$?
			grep -h 'set:' "$log" | sed "s/^ *restart_bench_test.go:[0-9]*: set: /$name: /" >> "$OUT/sets.txt"
		fi
		if ok $rc; then
			run sets "check-$name" 30m -test.run '^TestRestartMatchesReplay$' -test.bench '^$' -test.v -restart-dir "$d" -restart-symbols "$syms" || rc=$?
			echo "$name: exit $rc: $(grep -h 'restart_bench_test' "$log" | sed 's/^ *restart_bench_test.go:[0-9]*: //')" >> "$OUT/check.txt"
		fi
		if grep -q 'in another state than a replay' "$log"; then
			echo "void: set $name starts from its snapshots in another state than a replay of every record gives (logs/sets/check-$name.txt)" | tee "$OUT/void.txt"
			echo "nothing is measured" | tee "$OUT/done.txt"
			exit 4
		fi
		ok $rc || echo "set $name failed (logs/sets); it is not measured"
	fi
	ok "$(sed -n "s/^sets check-$name start .* exit //p" "$OUT/runs.txt")" || continue
	ready+=("$s")
	case " ${judged[*]} " in
	*" $s "*) ;;
	*) rm -rf "$d/full" ;;
	esac
done

whole=()
for s in "${judged[@]}"; do case " ${ready[*]} " in *" $s "*) whole+=("$s") ;; esac done
for ((r = 1; r <= fulls; r++)); do
	late "full round $r" && break
	echo "full round $r of $fulls $(t)"
	for ((i = 0; i < ${#whole[@]}; i++)); do
		IFS=: read -r name _ syms _ <<< "${whole[$(((r - 1 + i) % ${#whole[@]}))]}"
		start full "$name-$r" "$B/sets/$name/full" "$syms" "$OUT/full.txt" "$name $r"
	done
done
for s in "${whole[@]}"; do rm -rf "$B/sets/${s%%:*}/full"; done

echo "warm $(t)"
for s in "${ready[@]}"; do
	IFS=: read -r name _ syms _ <<< "$s"
	start warm "$name-$n" "$B/sets/$name/snap" "$syms" "$OUT/warm.txt" "$name $n"
done
for ((r = 1; r <= rounds; r++)); do
	late "round $r" && break
	echo "round $r of $rounds $(t)"
	for ((i = 0; i < ${#ready[@]}; i++)); do
		IFS=: read -r name _ syms _ <<< "${ready[$(((r - 1 + i) % ${#ready[@]}))]}"
		start restart "$name-$r" "$B/sets/$name/snap" "$syms" "$OUT/restart.txt" "$name $r"
	done
done
rm -rf "$B/sets"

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
for s in "${judged[@]}"; do names+=("${s%%:*}"); done
{
	echo "series set starts median least most (seconds)"
	echo "$stats"
	echo "$stats" | awk -v want=${#judged[@]} -v sets=" ${names[*]} " -v rounds=$rounds '
		$1 == "restart" && index(sets, " " $2 " ") { m[$2] = $4; c[$2] = $3; k++ }
		END {
			least = rounds < 6 ? rounds : 6
			for (s in c) if (c[s] < least) k--
			if (k != want) { print "rule: not judged, " k + 0 " of " want " judged sets have " least " starts or more"; exit }
			lo = -1
			for (s in m) { if (lo < 0 || m[s] < lo) lo = m[s]; if (m[s] > hi) hi = m[s]; if (c[s] != rounds) short = short " " s }
			printf "rule: largest median %.6f s, smallest %.6f s, ratio %.3f: %s\n", hi, lo, hi / lo, (hi < 2 * lo ? "pass" : "fail")
			if (short != "") print "fewer than " rounds " starts:" short
		}'
} > "$OUT/summary.txt"
cat "$OUT/summary.txt"
echo "exits: $(awk '{print $NF}' "$OUT/runs.txt" | sort | uniq -c | paste -sd ' ')"
echo "complete $(t), call $n" | tee "$OUT/done.txt"
if awk '$NF != 0 && $NF != 75 { bad = 1 } END { exit !bad }' "$OUT/runs.txt"; then
	echo "a run failed (runs.txt)"
	exit 1
fi
