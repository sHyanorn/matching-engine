#!/usr/bin/env bash
# Usage: bench-results/stops/steps.sh FIRST LAST OUT COMMIT...
#
# From a clone of this repository with its history: runs an order that rests
# and a cancel with 100,000 other orders open, on four CPUs, on each COMMIT, to
# find the one that made it slower. In each of the rounds FIRST to LAST the
# benchmarks are linked anew with a random layout and run three times by turns,
# with the garbage collector (gc) and without it (nogc). OUT gets a line more
# for each round, commit, way and run.
set -euo pipefail
first=$1 last=$2 out=$(realpath -m "$3")
shift 3
commits=("$@")
n=${#commits[@]}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for c in "${commits[@]}"; do
	mkdir "$tmp/$c"
	git archive "$c" | tar -x -C "$tmp/$c"
done
for ((r = first; r <= last; r++)); do
	for c in "${commits[@]}"; do
		(cd "$tmp/$c" && go test -c -ldflags="-randlayout=$r" -o "$tmp/$c.test" ./internal/engine)
	done
	sleep 3 # the disk still writes what was linked
	for ((i = 0; i < 3 * n; i++)); do
		c=${commits[(i + i / n + r) % n]}
		for gc in 100 off; do
			GOGC=$gc "$tmp/$c.test" -test.run '^$' -test.bench '^BenchmarkRestAndCancel$/^open=100000$' -test.benchtime 100000x -test.cpu 4 |
				sed -n "s/^Benchmark/$r $c $([ $gc = off ] && echo nogc || echo gc) &/p" >> "$out"
		done
	done
done
