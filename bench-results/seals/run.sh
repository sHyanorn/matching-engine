# The seal times and first starts of D072: BenchmarkEngineSymbols, uniform,
# one pass per process, from a clone of this repository with its history:
#
#   bash bench-results/seals/run.sh
#
#   seals, 1 symbol, segments of 2^14 records (-segment-size 802,816),
#     5 rounds, and 10,000 symbols, segments of 32 records (-segment-size
#     1,568), 3 rounds: e618c6e, where a seal waits for its fsyncs, against
#     7fd23d1, which creates the next segment ahead;
#   start of a brand-new data directory of 10,000 symbols, default
#     segments, 3 rounds: the commit before segments, the parent of
#     08caed7, against 7fd23d1 (start-s).
#
# The two commits of a case run in turns, the first of each round moving
# on by one. Each run appends to runs.txt here its case, commit, the time it
# began and the load averages before and after, then the benchmark's lines.
# The binaries go under SEALS_HOME (default ~/me-seals).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../.." && pwd)
B=${SEALS_HOME:-$HOME/me-seals}
out=$here/runs.txt
seal_before=e618c6ea86838f085fda402d26b506c27a1b7ff1
seal_after=7fd23d1e2a26a81cfda94121c53f03e5d612aab1
seg_before=$(git -C "$R" rev-parse 08caed74500f302e659edadc95cc2f582f95b805^)

build() { # build COMMIT: engine.test of COMMIT at $B/COMMIT.test
	[ -x "$B/$1.test" ] && return
	rm -rf "$B/src-$1"
	mkdir -p "$B/src-$1"
	git -C "$R" archive "$1" | tar -x -C "$B/src-$1"
	(cd "$B/src-$1" && go test -c -o "$B/$1.test" ./internal/engine)
	rm -rf "$B/src-$1"
}
for c in $seal_before $seal_after $seg_before; do build "$c"; done

{
	echo "# $(go version); $(uname -srm); $(nproc) CPUs; $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2-)"
	echo "# started $(date -u +%FT%TZ); each run: case, commit, start, load averages before and after"
} >> "$out"

run() { # run CASE COMMIT ARGS...: one process, one pass
	local name=$1 c=$2 l0 t0 res
	shift 2
	l0=$(cut -d' ' -f1-3 /proc/loadavg) t0=$(date -u +%FT%TZ)
	res=$(cd "$B" && "$B/$c.test" -test.run '^$' -test.benchtime 1x -test.count 1 "$@" 2>&1 | grep -E '^Benchmark|FAIL|panic' || true)
	echo "== $name ${c:0:7} $t0 load $l0 / $(cut -d' ' -f1-3 /proc/loadavg)" >> "$out"
	echo "$res" >> "$out"
}

pair() { # pair CASE ROUNDS BEFORE AFTER ARGS...
	local name=$1 rounds=$2 a=$3 b=$4 r
	shift 4
	for ((r = 1; r <= rounds; r++)); do
		if ((r % 2)); then
			run "$name" "$a" "$@"; run "$name" "$b" "$@"
		else
			run "$name" "$b" "$@"; run "$name" "$a" "$@"
		fi
	done
}

bench() { echo "-test.bench=^BenchmarkEngineSymbols\$/^S=$1\$/^dist=uniform\$"; }
pair seals-S1 5 $seal_before $seal_after "$(bench 1)" -segment-size 802816
pair seals-S10000 3 $seal_before $seal_after "$(bench 10000)" -segment-size 1568
pair start-S10000 3 "$seg_before" $seal_after "$(bench 10000)"
echo "# ended $(date -u +%FT%TZ)" >> "$out"
