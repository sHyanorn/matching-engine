#!/usr/bin/env bash
# Usage: bench-results/stops/tail.sh COMMIT ROUNDS OUT [GOGC]
#
# From a clone of this repository: the load test of run.sh on one engine, that
# of COMMIT, with 100,000 orders beside the load that it does not reach. Three
# cases by turns in each of ROUNDS rounds: none, parked, with stop orders, and
# resting, with limit orders in the book at the same prices. OUT gets a report
# of loadgen for each round and case. A round that is there is not run again.
# With GOGC, 100 or off, the engine runs with that setting of Go's garbage
# collector and tells what it does, which goes to a file beside each report.
set -euo pipefail
commit=$1 rounds=$2 out=$3 gogc=${4:-} addr=127.0.0.1:18080
mkdir -p "$out"
out=$(realpath "$out")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/tree"
git archive "$commit" | tar -x -C "$tmp/tree"
(cd "$tmp/tree" && go build -o "$tmp/engine" ./cmd/engine && go build -o "$tmp/loadgen" ./cmd/loadgen)
"$tmp/engine" keygen -keys "$tmp/keys" 1 "$tmp/key"
[ -e "$out/env.txt" ] || {
	git rev-parse "$commit"
	go version
	uname -srm
	echo "$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
	df -PT "$tmp" | awk 'NR==2 {print $2}'
} > "$out/env.txt"

start() {
	env ${gogc:+GOGC=$gogc GODEBUG=gctrace=1} "$tmp/engine" -addr $addr -data "$tmp/data" -symbols BTC-USD -keys "$tmp/keys" -allow-self-trade -max-stops 100000 2> "$tmp/log" > /dev/null &
	pid=$!
	until curl -fs http://$addr/healthz > /dev/null; do sleep 0.1; done
}
stop() {
	kill "$pid"
	wait "$pid" || true
}
mkdir "$tmp/none.data"
for c in parked resting; do
	start
	python3 - $addr "$tmp/key" $c <<'PY'
import http.client, json, sys
conn = http.client.HTTPConnection(sys.argv[1])
headers = {"Authorization": "Bearer " + open(sys.argv[2]).read().strip()}
for i in range(100_000):
    price = 9_000 - i // 2 % 1_000 if i % 2 else 11_000 + i // 2 % 1_000
    order = {"symbol": "BTC-USD", "type": "limit", "price": price, "qty": 10}
    if sys.argv[3] == "parked":
        order |= {"side": "sell" if i % 2 else "buy", "stop_price": price}
    else:
        order |= {"side": "buy" if i % 2 else "sell"}
    conn.request("POST", "/v1/orders", json.dumps(order), headers)
    answer = conn.getresponse().read()
    assert (b'"status":"parked"' if sys.argv[3] == "parked" else b'"status":"open"') in answer, answer
PY
	stop
	mv "$tmp/data" "$tmp/$c.data"
done

cases=(none parked resting)
for ((r = 1; r <= rounds; r++)); do
	for ((i = 0; i < 3; i++)); do
		c=${cases[(i + r) % 3]}
		[ ! -e "$out/$r-$c.json" ] || continue
		rm -rf "$tmp/data"
		cp -r "$tmp/$c.data" "$tmp/data"
		start
		"$tmp/loadgen" -addr $addr -key-file "$tmp/key" -rate 10000 -warmup 2s -duration 10s -out "$tmp/report.json" > /dev/null || echo "round $r, $c: invalid" >&2
		stop
		mv "$tmp/report.json" "$out/$r-$c.json"
		[ -z "$gogc" ] || grep '^gc ' "$tmp/log" > "$out/$r-$c.gc" || true # none with off
	done
done
