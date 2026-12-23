#!/usr/bin/env bash
# e2e.sh BEFORE AFTER OUT ROUNDS: order to trade before and after D095, on one
# machine and by turns. BEFORE and AFTER are directories with an engine
# each, and AFTER has loadgen too, which drives both. Each round is a run of
# each at 10,000 requests/s on an empty data directory, 2 s of warm-up and
# 10 s measured, starting with the other one each round. OUT gets a report
# for each run, and a round already there is not run again.
set -euo pipefail
before=$1 after=$2 out=$3 rounds=$4 addr=127.0.0.1:18080
mkdir -p "$out"
tmp=$(mktemp -d)
"$after/engine" keygen -keys "$tmp/keys" 1 "$tmp/key"
run() { # NAME ENGINE FLAGS...
	local name=$1 engine=$2 pid
	shift 2
	[ -e "$out/$name.json" ] && return
	rm -rf "$tmp/data"
	"$engine" -addr $addr -data "$tmp/data" -symbols BTC-USD -keys "$tmp/keys" "$@" 2> "$tmp/log" > /dev/null &
	pid=$!
	until curl -fs http://$addr/healthz > /dev/null; do sleep 0.1; done
	"$after/loadgen" -addr $addr -key-file "$tmp/key" -rate 10000 -warmup 2s -duration 10s -out "$tmp/report.json" > /dev/null || echo "$name is invalid" >&2
	kill $pid
	wait $pid || true
	mv "$tmp/report.json" "$out/$name.json"
}
for r in $(seq "$rounds"); do
	if ((r % 2)); then
		run "before-$r" "$before/engine"
		run "after-$r" "$after/engine" -allow-self-trade
	else
		run "after-$r" "$after/engine" -allow-self-trade
		run "before-$r" "$before/engine"
	fi
done
rm -rf "$tmp"
