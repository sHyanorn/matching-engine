#!/usr/bin/env bash
# Usage: bench-results/stops/run.sh BEFORE AFTER ROUNDS OUT
#
# From a clone of this repository with its history: measures the engine and the
# load test of D139 in ROUNDS rounds, as README.md says. A round links the
# benchmarks anew with a random layout and runs four cases by turns, another
# one first each time: before, same, which is BEFORE linked with another
# layout, after, and parked, which is AFTER with 100,000 stop orders that the
# load does not reach. OUT gets engine.txt and engine1.txt (on one CPU), whose
# lines begin with the round and the case, and a report of loadgen for each
# round and case. A round that is there is not run again.
set -euo pipefail
before=$1 after=$2 rounds=$3 out=$4 addr=127.0.0.1:18080
mkdir -p "$out"
out=$(realpath "$out")
tmp=$(mktemp -d)
trap 'for v in before after; do git worktree remove --force "$tmp/$v"; done; rm -rf "$tmp"' EXIT
for v in before after; do
	git worktree add --quiet --detach "$tmp/$v" "${!v}"
	(cd "$tmp/$v" && go build -o "$tmp/$v.engine" ./cmd/engine)
done
cp "$tmp/before.engine" "$tmp/same.engine"
cp "$tmp/after.engine" "$tmp/parked.engine"
(cd "$tmp/before" && go build -o "$tmp/loadgen" ./cmd/loadgen)
"$tmp/before.engine" keygen -keys "$tmp/keys" 1 "$tmp/key"
[ -e "$out/env.txt" ] || {
	echo "before $(git rev-parse "$before"), after $(git rev-parse "$after")"
	go version
	uname -srm
	echo "$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
	df -PT "$tmp" | awk 'NR==2 {print $2}'
} > "$out/env.txt"

start() { # CASE, on the data directory data
	local more=()
	[ "$1" != parked ] || more=(-max-stops 100000) # D143
	"$tmp/$1.engine" -addr $addr -data "$tmp/data" -symbols BTC-USD -keys "$tmp/keys" -allow-self-trade "${more[@]}" 2> "$tmp/log" > /dev/null &
	pid=$!
	until curl -fs http://$addr/healthz > /dev/null; do sleep 0.1; done
}
stop() {
	kill "$pid"
	wait "$pid" || true
}

# parked begins on a directory that holds the stop orders: half are buys 1,000
# to 1,999 ticks above the middle of the flow, and half are sells as far below.
start parked
python3 - $addr "$tmp/key" <<'PY'
import http.client, json, sys
conn = http.client.HTTPConnection(sys.argv[1])
headers = {"Authorization": "Bearer " + open(sys.argv[2]).read().strip()}
for i in range(100_000):
    side, stop = ("sell", 9_000 - i // 2 % 1_000) if i % 2 else ("buy", 11_000 + i // 2 % 1_000)
    conn.request("POST", "/v1/orders", json.dumps({"symbol": "BTC-USD", "side": side, "type": "limit", "price": stop, "stop_price": stop, "qty": 10}), headers)
    answer = conn.getresponse().read()
    assert b'"status":"parked"' in answer, answer
PY
stop
mv "$tmp/data" "$tmp/parked.data"

# The benchmarks of parked are those of AFTER with the same orders placed first.
cp -r "$tmp/after" "$tmp/parked"
cat > "$tmp/parked/internal/engine/parked_bench_test.go" <<'GO'
package engine_test

import (
	"context"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/flow"
)

func parkedEngine(b *testing.B) *engine.Engine {
	e := benchEngine(b)
	for i := range 100_000 {
		side, stop := book.Buy, book.Price(flow.Mid+1_000+i/2%1_000)
		if i%2 == 1 {
			side, stop = book.Sell, book.Price(flow.Mid-1_000-i/2%1_000)
		}
		r, err := e.PlaceOrder(context.Background(), engine.NewOrder{Account: engine.Account(4 + i/engine.DefaultMaxStops), Symbol: benchSymbol, Side: side, Type: book.Limit, TIF: book.GTC, Price: stop, StopPrice: stop, Qty: 10})
		if err != nil || r.Status.State != engine.StateParked {
			b.Fatal(r, err)
		}
	}
	return e
}
GO
sed -i 's/e := benchEngine(b)/e := parkedEngine(b)/' "$tmp/parked/internal/engine/place_bench_test.go"

link() { # CASE TREE LAYOUT
	(cd "$tmp/$2" && go test -c -ldflags="-randlayout=$3" -o "$tmp/$1.test" ./internal/engine)
}
bench() { # FILE ROUND CASE CPUS
	"$tmp/$3.test" -test.run '^$' -test.bench '^(BenchmarkPlaceOrder|BenchmarkRestAndCancel)$' -test.benchtime 100000x -test.cpu "$4" | sed -n "s/^Benchmark/$2 $3 &/p" >> "$out/$1.txt"
}
load() { # ROUND CASE
	rm -rf "$tmp/data"
	[ "$2" != parked ] || cp -r "$tmp/parked.data" "$tmp/data"
	start "$2"
	"$tmp/loadgen" -addr $addr -key-file "$tmp/key" -rate 10000 -warmup 2s -duration 10s -out "$tmp/report.json" > /dev/null || echo "round $1, $2: invalid" >&2
	stop
	mv "$tmp/report.json" "$out/load-$1-$2.json"
}
cases=(before after same parked)
for ((r = 1; r <= rounds; r++)); do
	[ ! -e "$out/round-$r" ] || continue
	link before before "$r"
	link same before "$((r + 1000))"
	link after after "$r"
	link parked parked "$r"
	sleep 5 # the disk still writes what was linked
	for ((i = 0; i < 12; i++)); do
		c=${cases[(i + i / 4 + r) % 4]}
		bench engine "$r" "$c" 4
		bench engine1 "$r" "$c" 1
	done
	for ((i = 0; i < 4; i++)); do
		load "$r" "${cases[(i + r) % 4]}"
	done
	touch "$out/round-$r"
done
rm "$out"/round-*
