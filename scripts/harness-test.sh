#!/usr/bin/env bash
# Checks `scripts/harness.sh perf`, `audit` and the summary of D055 against
# a stand-in for the benchmark's harness. perf and audit must end each run's
# output with the exit code and keep its result JSON; the summary must
# decide each scenario, each engine's result, the batch rule and the claims
# as D055 and the benchmark's scripts/run_challenge.py do. The stand-in's
# engines: matching-engine 6.0M msgs/s, matching-engine-single 5.0M,
# cpptrader 5.5M, kautenja 7.0M (each plus 1,000 per round), all VALID;
# crash prints VALID and exits 139, as an engine that crashes on teardown;
# split gives another report hash in its third run of each scenario;
# badaudit fails its audit; nojson writes no result JSON; noaudit loses its
# audits. With FAKE_B=1, matching-engine-single and cpptrader both run at
# 5.95M. Takes a few seconds.
set -euo pipefail
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
h=$repo/scripts/harness.sh
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
all="matching-engine matching-engine-single cpptrader kautenja crash split badaudit nojson noaudit"
b=$t/dir/bench
mkdir -p "$b/scripts" "$b/build"
echo 'LIQUIBOOK_REF="test"' > "$b/scripts/build_baselines.sh"
echo "CMAKE_CXX_COMPILER:FILEPATH=$(command -v true)" > "$b/build/CMakeCache.txt"
touch "$b/liquibook_adapter.so"
# perf records the Go build info of this repository's adapters; the stand-ins have none.
mkdir -p "$t/bin"
printf '#!/bin/sh
echo "go: stand-in"
' > "$t/bin/go"
chmod +x "$t/bin/go"
export PATH=$t/bin:$PATH
for e in $all; do
	mkdir -p "$b/additional_references/${e}_adapter"
	echo 'TEST_REF="test"' > "$b/additional_references/${e}_adapter/build.sh"
	touch "$b/${e}_adapter.so"
done
cat > "$b/harness" <<'EOF'
#!/usr/bin/env bash
while [ $# -gt 0 ]; do
	case $1 in
	--engine) e=$(basename "$2" _adapter.so) ;;
	--scenario) s=$2 ;;
	--mode) mode=$2 ;;
	esac
	shift 2
done
mkdir -p results counts
n=$(($(cat "counts/$e-$s-$mode" 2> /dev/null || echo 0) + 1))
echo "$n" > "counts/$e-$s-$mode"
case $e in
matching-engine) tp=6000000 ;;
matching-engine-single) tp=$([ -n "${FAKE_B:-}" ] && echo 5950000 || echo 5000000) ;;
cpptrader) tp=$([ -n "${FAKE_B:-}" ] && echo 5950000 || echo 5500000) ;;
kautenja) tp=7000000 ;;
*) tp=4000000 ;;
esac
tp=$((tp + 1000 * n))
[ "$mode" = perf ] || tp=0
hash=0123abcd
[ "$e" != split ] || [ "$n" != 3 ] || hash=4567cdef
verdict=VALID
[ "$e" != badaudit ] || [ "$mode" != audit ] || verdict=INVALID
echo "Verdict: $verdict"
if [ "$e" != nojson ]; then
	f=results/${e}_${s}_${mode}_$n.json
	printf '{"throughput_msgs_per_s": %s, "correctness": {"computed_hash": "%s"}, "verdict": "%s"}\n' "$tp" "$hash" "$verdict" > "$f"
	printf '\nResult file: %s\n' "$f"
fi
[ "$e" != crash ] || exit 139
EOF
chmod +x "$b/harness"

fail=0
check() { # NAME COMMAND...
	local name=$1
	shift
	if "$@"; then
		echo "ok    $name"
	else
		echo "FAIL  $name"
		fail=1
	fi
}
has() { # FILE LINE: FILE holds LINE, exactly
	grep -Fxq -- "$2" "$1"
}
run() { # OUT ENGINES [FAKE_B]
	if ! FAKE_B=${3:-} ENGINES=$2 "$h" perf "$t/dir" "$1" 1 10 > "$t/log" 2>&1 ||
		! FAKE_B=${3:-} ENGINES=$2 "$h" audit "$t/dir" "$1" > "$t/log" 2>&1; then
		cat "$t/log"
		exit 1
	fi
}

o=$t/a
run "$o" "$all"
rm "$o"/audits/noaudit-*
check "every run and audit of a good engine ends with exit code 0" \
	bash -c '[ "$(tail -qn1 "$0"/runs/cpptrader/*/*.txt "$0"/audits/cpptrader-*.txt | sort -u)" = "Harness exit code: 0" ]' "$o"
check "every run and audit of crash ends with exit code 139" \
	bash -c '[ "$(tail -qn1 "$0"/runs/crash/*/*.txt "$0"/audits/crash-*.txt | sort -u)" = "Harness exit code: 139" ]' "$o"
check "runs.txt has three fields a line, which scripts/hostcpu.py reads, for 450 runs" \
	bash -c '[ "$(awk "{print NF}" "$0/runs.txt" | sort -u)" = 3 ] && [ "$(wc -l < "$0/runs.txt")" = 450 ]' "$o"
check "every run and audit that named a result JSON has a copy of it" \
	bash -c '[ "$(ls "$0"/runs/*/*/*.json | wc -l)" = 400 ] && [ "$(ls "$0"/audits/*.json | wc -l)" = 35 ]' "$o"

"$h" summary "$o" > "$t/a.txt"
s=$t/a.txt
check "a scenario of 10 good runs and a good audit is VALID, its median from the result JSON" \
	has "$s" "cpptrader              static         10      5.505   5.501   5.510  VALID"
check "a run that exited 139 is not VALID, nor an audit" \
	has "$s" "crash                  static         10      4.005   4.001   4.010  INVALID: 10 perf runs not VALID or not exited 0; audit exited 139"
check "two report hashes make a scenario INVALID" \
	has "$s" "split                  static         10      4.005   4.001   4.010  INVALID: 2 report hashes"
check "an INVALID audit makes a scenario INVALID" \
	has "$s" "badaudit               static         10      4.005   4.001   4.010  INVALID: audit INVALID"
check "a missing audit makes a scenario INVALID" \
	has "$s" "noaudit                static         10      4.005   4.001   4.010  INVALID: no audit"
check "runs without a result JSON are ERRORs, without a throughput" \
	has "$s" "nojson                 static         10          -       -       -  INVALID: 10 perf runs without a throughput; 10 perf runs not VALID or not exited 0; audit ERROR"
check "an engine's result is its lowest scenario median" \
	has "$s" "result matching-engine          6.005 M msgs/s, worst case static"
check "an engine with a scenario that is not VALID has an INVALID result" \
	has "$s" "result crash                  INVALID (static, normal, swing-25, swing-40, flash-crash not VALID)"
check "the figure in runs stands when it beats one message per call by more than 0.1M" \
	has "$s" "the book's result: matching-engine, 6.005 M msgs/s"
check "the book is called faster when it won 10 of 10 pairs in every scenario" \
	has "$s" "  claim: the book is faster than cpptrader on this laptop"
check "the other engine is called faster when it won 10 of 10 pairs in every scenario" \
	has "$s" "  claim: kautenja is faster than the book on this laptop"

rm "$o"/runs/matching-engine/static/10.*
"$h" summary "$o" > "$t/a9.txt"
check "a scenario needs exactly 10 runs" \
	has "$t/a9.txt" "matching-engine        static          9      6.005   6.001   6.009  INVALID: 9 perf runs, 10 needed"
check "an INVALID build of the book takes no part in the batch rule, and gives the result to one message per call" \
	bash -c 'grep -Fxq "batch rule: not applied, a build of the book is INVALID" "$0" && grep -Fxq "the book'\''s result: matching-engine-single, 5.005 M msgs/s" "$0"' "$t/a9.txt"

sed -i '$d' "$o/runs/cpptrader/normal/1.txt"
check "a run without its exit code stops the summary, naming the file" \
	bash -c '! "$0" summary "$1" > /dev/null 2> "$1/err.txt" && grep -Fq "runs/cpptrader/normal/1.txt: no '\''Harness exit code'\'' line" "$1/err.txt"' "$h" "$o"
echo "Harness exit code: 0" >> "$o/runs/cpptrader/normal/1.txt"
sed -i '$d' "$o/audits/cpptrader-swing-25.txt"
check "an audit without its exit code stops the summary, naming the file" \
	bash -c '! "$0" summary "$1" > /dev/null 2> "$1/err.txt" && grep -Fq "audits/cpptrader-swing-25.txt: no '\''Harness exit code'\'' line" "$1/err.txt"' "$h" "$o"

o=$t/b
rm -rf "$b/counts"
run "$o" "matching-engine matching-engine-single cpptrader" 1
"$h" summary "$o" > "$t/b.txt"
check "the figure in runs does not stand when it beats one message per call by 0.1M or less" \
	bash -c 'grep -Fq "the figure in runs does not stand (difference 0.050" "$0" && grep -Fxq "the book'\''s result: matching-engine-single, 5.956 M msgs/s" "$0"' "$t/b.txt"
check "a tie wins no pair, so neither side is called faster" \
	bash -c 'grep -Fxq "  static       matching-engine-single won 0/10, cpptrader won 0/10" "$0" && grep -Fxq "  claim: none, neither side won at least 8 of 10 pairs in every scenario" "$0"' "$t/b.txt"
exit $fail
