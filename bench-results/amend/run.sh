#!/usr/bin/env bash
# Usage: bench-results/amend/run.sh BEFORE AFTER ROUNDS OUT
#
# From a clone of this repository with its history: measures commits BEFORE
# and AFTER as README.md says, in ROUNDS rounds. A round links the test
# binaries anew with a random layout, and runs three cases by turns, another
# one first each time: before, after, and same, which is BEFORE linked with
# another layout. The benchmarks run three times in each round, the load test
# once. OUT gets core.txt, engine.txt, engine1.txt (on one CPU) and amend.txt,
# whose lines begin with the round and the case, and a report of loadgen for
# each round and case. A round that is there is not run again. summary.py
# reads OUT.
set -euo pipefail
before=$1 after=$2 rounds=$3 out=$4 addr=127.0.0.1:18080
mkdir -p "$out"
out=$(realpath "$out")
tmp=$(mktemp -d)
trap 'git worktree remove --force "$tmp/before"; git worktree remove --force "$tmp/after"; rm -rf "$tmp"' EXIT
for v in before after; do
	git worktree add --quiet --detach "$tmp/$v" "${!v}"
	(cd "$tmp/$v" && go build -o "$tmp/$v.engine" ./cmd/engine)
done
cp "$tmp/before.engine" "$tmp/same.engine"
(cd "$tmp/before" && go build -o "$tmp/loadgen" ./cmd/loadgen)
"$tmp/before.engine" keygen -keys "$tmp/keys" 1 "$tmp/key"
[ -e "$out/env.txt" ] || {
	echo "before $(git rev-parse "$before"), after $(git rev-parse "$after")"
	go version
	uname -srm
	echo "$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
	df -PT "$tmp" | awk 'NR==2 {print $2}'
} > "$out/env.txt"

link() { # CASE TREE LAYOUT
	(cd "$tmp/$2" && go test -c -ldflags="-randlayout=$3" -o "$tmp/$1.book" ./book &&
		go test -c -ldflags="-randlayout=$3" -o "$tmp/$1.internal" ./internal/engine)
}
bench() { # FILE ROUND CASE BINARY PATTERN TIME CPUS
	"$tmp/$3.$4" -test.run '^$' -test.bench "$5" -test.benchtime "$6" -test.cpu "$7" | sed -n "s/^Benchmark/$2 $3 &/p" >> "$out/$1.txt"
}
load() { # ROUND CASE
	rm -rf "$tmp/data"
	"$tmp/$2.engine" -addr $addr -data "$tmp/data" -symbols BTC-USD -keys "$tmp/keys" -allow-self-trade 2> "$tmp/log" > /dev/null &
	local pid=$!
	until curl -fs http://$addr/healthz > /dev/null; do sleep 0.1; done
	"$tmp/loadgen" -addr $addr -key-file "$tmp/key" -rate 10000 -warmup 2s -duration 10s -out "$tmp/report.json" > /dev/null || echo "round $1, $2: invalid" >&2
	kill $pid
	wait $pid || true
	mv "$tmp/report.json" "$out/load-$1-$2.json"
}
for ((r = 1; r <= rounds; r++)); do
	[ ! -e "$out/round-$r" ] || continue
	link before before "$r"
	link same before "$((r + 1000))"
	link after after "$r"
	sleep 5 # the disk still writes what was linked
	cases=(before after same)
	for ((i = 0; i < 9; i++)); do
		c=${cases[(i + i / 3 + r) % 3]}
		bench core "$r" "$c" book '^BenchmarkApply$/^sd=(5|50)$' 2000000x 1
		bench engine "$r" "$c" internal '^(BenchmarkPlaceOrder|BenchmarkRestAndCancel)$' 100000x 4
		bench engine1 "$r" "$c" internal '^(BenchmarkPlaceOrder|BenchmarkRestAndCancel)$' 100000x 1
	done
	for ((i = 0; i < 3; i++)); do
		load "$r" "${cases[(i + r) % 3]}"
		bench amend "$r" after internal '^BenchmarkAmend$' 50000x 4
	done
	touch "$out/round-$r"
done
rm "$out"/round-*
