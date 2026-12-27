#!/usr/bin/env bash
# Usage: bench-results/stops/steps.sh FIRST LAST OUT COMMIT...
#
# From a clone of this repository with its history: runs an order that rests
# and a cancel with 100,000 other orders open, on four CPUs, on each COMMIT, to
# find the one that made it slower. In each of the rounds FIRST to LAST the
# benchmarks are linked anew with a random layout and run three times by turns,
# with the garbage collector (gc) and without it (nogc). OUT gets a line more
# for each round, commit, way and run.
#
# A random layout moves the functions of a program and leaves its global
# variables where they are. A COMMIT with a + behind it gets global variables of
# random sizes in each round, which move all the others, those of the runtime
# too.
set -euo pipefail
first=$1 last=$2 out=$(realpath -m "$3")
shift 3
commits=("$@")
n=${#commits[@]}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for c in "${commits[@]}"; do
	mkdir "$tmp/$c"
	git archive "${c%+}" | tar -x -C "$tmp/$c"
done
globals() { # TREE SEED: small, middle and large ones for each section, which the linker sorts by size
	local names=() kinds=('[%d]byte' '[%d]*byte' '= [%d]byte{1}' '= [%d]*byte{new(byte)}') i
	RANDOM=$2
	{
		printf 'package engine\n\n'
		for i in {0..11}; do
			printf "var pad$i ${kinds[i % 4]}\n" $((1 + RANDOM % (8 << i / 4 * 3)))
			names+=("&pad$i")
		done
		printf '\nvar pads = []any{%s}\n\nfunc init() { clear(pads[:0]) }\n' "$(IFS=,; echo "${names[*]}")"
	} > "$1/internal/engine/pads_test.go"
}
for ((r = first; r <= last; r++)); do
	for i in "${!commits[@]}"; do
		c=${commits[i]}
		[ "$c" = "${c%+}" ] || globals "$tmp/$c" $((100 * r + i))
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
