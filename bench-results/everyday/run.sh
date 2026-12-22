#!/usr/bin/env bash
# Usage: bench-results/everyday/run.sh OLD NEW ROUNDS OUT
#
# From a clone of this repository with its history: builds the test binary of
# ./internal/engine at commits OLD and NEW, both with NEW's
# place_bench_test.go, and runs BenchmarkPlaceOrder and BenchmarkRestAndCancel
# of each in turns, one process a round, on one CPU and on all, into
# OUT/{old,new}-cpu{1,N}.txt. summary.py compares the runs of each round.
set -euo pipefail

old=$1 new=$2 rounds=$3 out=$4
mkdir -p "$out"
out=$(realpath "$out")
tmp=$(mktemp -d)
trap 'git worktree remove --force "$tmp/old"; git worktree remove --force "$tmp/new"; rm -rf "$tmp"' EXIT
for v in old new; do
	git worktree add --quiet --detach "$tmp/$v" "${!v}"
done
cp "$tmp/new/internal/engine/place_bench_test.go" "$tmp/old/internal/engine/"
for v in old new; do
	(cd "$tmp/$v" && go test -c -o "$tmp/$v.test" ./internal/engine)
done
for cpus in 1 "$(nproc)"; do
	rm -f "$out"/{old,new}-cpu"$cpus".txt
	for ((i = 0; i < rounds; i++)); do
		order="old new"
		((i % 2)) && order="new old"
		for v in $order; do
			"$tmp/$v.test" -test.run '^$' -test.bench '^(BenchmarkPlaceOrder|BenchmarkRestAndCancel)$' \
				-test.benchmem -test.benchtime 100000x -test.cpu "$cpus" >> "$out/$v-cpu$cpus.txt"
		done
	done
done
