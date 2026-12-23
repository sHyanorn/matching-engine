#!/usr/bin/env bash
# End-to-end run over many symbols: an engine of SYMBOLS symbols (default
# 10,000) takes loadgen's flow round robin over all of them with its trade
# checks, then every book is read, the engine restarts and replays its
# logs, and every book must read the same.
#
# Usage: scripts/e2e-symbols.sh OUT
# Env: SYMBOLS, RATE (default 2000), WARMUP (2s), DURATION (30s), PORT (18081).
set -euo pipefail
out=${1:?usage: scripts/e2e-symbols.sh OUT}
symbols=${SYMBOLS:-10000} rate=${RATE:-2000} warmup=${WARMUP:-2s} duration=${DURATION:-30s} port=${PORT:-18081}
addr=127.0.0.1:$port
mkdir -p "$out"
bin=$(mktemp -d)
data=$(mktemp -d)
pid=
trap 'rm -rf "$bin" "$data"; [ -z "$pid" ] || kill "$pid" 2>/dev/null || true' EXIT
go build -o "$bin/engine" ./cmd/engine
go build -o "$bin/loadgen" ./cmd/loadgen
"$bin/engine" keygen -keys "$bin/keys" 1 "$bin/key"
for i in $(seq 0 $((symbols - 1))); do printf 'S%05d\n' "$i"; done > "$bin/symbols"

# start launches the engine on data and waits until it is healthy.
start() {
	"$bin/engine" -addr "$addr" -data "$data" -symbols-file "$bin/symbols" -keys "$bin/keys" -allow-self-trade 2>> "$out/engine.log" > /dev/null &
	pid=$!
	local t0=$SECONDS
	until curl -fs "http://$addr/healthz" > /dev/null; do
		if ! kill -0 "$pid" 2> /dev/null || [ $((SECONDS - t0)) -gt 120 ]; then
			echo "e2e-symbols: no healthy engine on $addr, see $out/engine.log" >&2
			exit 1
		fi
		sleep 0.2
	done
	echo "engine healthy after $((SECONDS - t0)) s" | tee -a "$out/runs.txt"
}

stop() {
	kill -TERM "$pid"
	wait "$pid"
	pid=
}

# books writes every symbol's book, 1,000 levels deep, one JSON line each.
books() {
	sed "s|^|http://$addr/v1/books/|; s|\$|?depth=1000|" "$bin/symbols" |
		xargs -n 500 curl -fsS > "$1"
	[ "$(wc -l < "$1")" -eq "$symbols" ] || { echo "e2e-symbols: $1 holds $(wc -l < "$1") books, want $symbols" >&2; exit 1; }
}

start
"$bin/loadgen" -addr "$addr" -key-file "$bin/key" -symbols-file "$bin/symbols" -rate "$rate" \
	-warmup "$warmup" -duration "$duration" -out "$out/loadgen.json" | tee "$out/loadgen.txt"
books "$out/books-before.txt"
stop
start
books "$out/books-after.txt"
stop
if ! cmp -s "$out/books-before.txt" "$out/books-after.txt"; then
	echo "e2e-symbols: the books differ after the restart" >&2
	diff "$out/books-before.txt" "$out/books-after.txt" | head -5 >&2 || true
	exit 1
fi
traded=$(grep -c '"price"' "$out/books-before.txt" || true)
echo "e2e-symbols: $symbols books equal after the restart, $traded of them with levels"
