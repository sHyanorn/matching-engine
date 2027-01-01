#!/usr/bin/env bash
# Usage: bench-results/account-stream/cause.sh OUT ROUNDS
#
# On Linux, from a clone of this repository with its history: what the
# streams cost the load test of D134, part by part. A round runs loadgen at
# 60,000 requests/s for 8 s of sending against each of these, in an order
# that moves by one from round to round:
#
#   none    no stream
#   idle    the 999 streams of accounts without orders
#   one     the stream of the account that trades
#   all     both
#   each    both, with 502d867, which sent each event in its own message
#
# OUT gets a line for each run: the requests/s, and the CPU seconds that each
# process used for 100,000 requests. cause.py sums them up.
set -euo pipefail

mkdir -p "$(dirname "$1")"
out=$(realpath "$1")
port=18090
root=$(git rev-parse --show-toplevel)
bin=$(mktemp -d)
pids=()
stop() { # the streams first, then the engine
	for pid in "${pids[@]}"; do
		kill -TERM "$pid" 2> /dev/null || true
		wait "$pid" 2> /dev/null || true
	done
	pids=()
}
trap 'stop; git -C "$root" worktree remove --force "$bin/old"; rm -rf "$bin"' EXIT
git -C "$root" worktree add --quiet --detach "$bin/old" 502d867
(cd "$bin/old" && go build -o "$bin/engine-old" ./cmd/engine)
(cd "$root" && go build -o "$bin/engine-new" ./cmd/engine && go build -o "$bin/loadgen" ./cmd/loadgen)
go -C "$root/bench-results" build -o "$bin/streams" ./account-stream/streams
"$bin/streams" keys 1000 "$bin/all" "$bin/keys"
cp "$bin/all" "$bin/each"
head -1 "$bin/all" > "$bin/one"
tail -n +2 "$bin/all" > "$bin/idle"

cpu() { [ -z "$1" ] && echo 0 || awk '{print ($14 + $15) / 100}' "/proc/$1/stat"; }

run() { # CASE ROUND
	local v=new data engine streams= opened= load
	[ "$1" != each ] || v=old
	data=$(mktemp -d)
	"$bin/engine-$v" -addr 127.0.0.1:$port -data "$data" -symbols BTC-USD -keys "$bin/keys" -allow-self-trade > /dev/null 2> "$bin/engine.log" &
	engine=$!
	pids=("$engine")
	for _ in $(seq 100); do
		! curl -fs "http://127.0.0.1:$port/healthz" > /dev/null || break
		sleep 0.1
	done
	if [ "$1" != none ]; then
		"$bin/streams" 127.0.0.1:$port "$bin/$1" > "$bin/streams.txt" 2>&1 &
		streams=$!
		pids=("$streams" "$engine")
		for _ in $(seq 100); do
			! grep -q '^open' "$bin/streams.txt" || { opened=1; break; }
			sleep 0.1
		done
		[ -n "$opened" ] || { cat "$bin/streams.txt" >&2; exit 1; }
	fi
	local e0 s0 l=0 now
	e0=$(cpu "$engine") s0=$(cpu "$streams")
	"$bin/loadgen" -addr 127.0.0.1:$port -key-file "$bin/one" -rate 60000 -warmup 2s -duration 6s -out "$bin/out.json" > /dev/null 2>&1 &
	load=$!
	while now=$(cpu "$load" 2> /dev/null) && [ -n "$now" ]; do
		l=$now
		sleep 0.2
	done
	wait "$load" || true # offered more than it takes, it calls its run invalid
	python3 - "$1" "$2" "$bin/out.json" "$e0" "$(cpu "$engine")" "$s0" "$(cpu "$streams")" "$l" >> "$out" <<- 'EOF'
		import json, sys
		case, round_, file, *cpu = sys.argv[1:]
		e0, e1, s0, s1, load = map(float, cpu)
		per = 8 * 60_000 / 100_000
		print(f"{case} {round_} requests/s {json.load(open(file))['achieved_rate']:.0f} engine {(e1 - e0) / per:.2f} streams {(s1 - s0) / per:.2f} loadgen {load / per:.2f}")
	EOF
	stop
	rm -rf "$data"
}

cases=(none idle one all each)
for ((r = 1; r <= $2; r++)); do
	for i in 0 1 2 3 4; do
		run "${cases[(i + r) % 5]}" "$r"
	done
done
