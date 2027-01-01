#!/usr/bin/env bash
# Usage: bench-results/account-stream/layout.sh OUT ROUNDS COMMIT...
#
# On Linux, from a clone of this repository with its history: requests/s of
# the engine of each COMMIT with no stream open and the 1,000 keys of run.sh,
# built as it is ("plain") and with every function at a multiple of 64 bytes
# ("aligned"), in an order that moves by one from round to round. OUT gets a
# line for each run: its round, the commit, the build, where in 64 bytes
# auth.(*Keys).Holder begins, the requests/s, and the CPU seconds of the
# engine. A run takes 28 s.
set -euo pipefail

out=$(realpath "$1") rounds=$2
shift 2
port=18090
root=$(git rev-parse --show-toplevel)
bin=$(mktemp -d)
engine=
trap '[ -z "$engine" ] || kill "$engine"; rm -rf "$bin"; git -C "$root" worktree prune' EXIT
cases=()
for commit in "$@"; do
	git -C "$root" worktree add --quiet --detach "$bin/src" "$commit"
	(cd "$bin/src" && go build -o "$bin/$commit-plain" ./cmd/engine && go build -ldflags=-funcalign=64 -o "$bin/$commit-aligned" ./cmd/engine)
	git -C "$root" worktree remove --force "$bin/src"
	cases+=("$commit-plain" "$commit-aligned")
done
(cd "$root" && go build -o "$bin/loadgen" ./cmd/loadgen)
go -C "$root/bench-results" build -o "$bin/streams" ./account-stream/streams
"$bin/streams" keys 1000 "$bin/secret" "$bin/keys"
head -1 "$bin/secret" > "$bin/key"

for ((r = 1; r <= rounds; r++)); do
	for i in "${!cases[@]}"; do
		c=${cases[(i + r) % ${#cases[@]}]}
		data=$(mktemp -d "$bin/data.XXXX")
		"$bin/$c" -addr 127.0.0.1:$port -data "$data" -symbols BTC-USD -keys "$bin/keys" -allow-self-trade > /dev/null 2> "$bin/engine.log" &
		engine=$!
		for _ in $(seq 100); do
			! curl -fs "http://127.0.0.1:$port/healthz" > /dev/null || break
			sleep 0.1
		done
		# Offered more than it takes, loadgen calls its run invalid.
		"$bin/loadgen" -addr 127.0.0.1:$port -key-file "$bin/key" -rate 60000 -warmup 5s -duration 15s -out "$bin/run.json" > /dev/null 2>&1 || true
		cpu=$(awk '{print ($14 + $15) / 100}' "/proc/$engine/stat")
		kill -TERM "$engine"
		wait "$engine" || true
		engine=
		at=$(go tool nm "$bin/$c" | awk '/auth\.\(\*Keys\)\.Holder$/ {print $1}')
		rate=$(python3 -I -c 'import json, sys; print(round(json.load(open(sys.argv[1]))["achieved_rate"]))' "$bin/run.json")
		echo "round $r ${c/-/ } $((0x$at % 64)) $rate $cpu" | tee -a "$out"
		rm -rf "$data" "$bin/run.json"
	done
done
