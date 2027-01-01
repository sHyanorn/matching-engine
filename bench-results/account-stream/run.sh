#!/usr/bin/env bash
# Usage: bench-results/account-stream/run.sh OUT [full|rate|latency]
#
# From a clone of this repository with its history: the runs of D134, 20
# rounds of f0b6a6c ("before") and of the commit checked out with no stream
# ("none") and with 1,000 ("1000"), one after the other, in an order that
# moves by one from round to round.
#
#   full     BenchmarkAccounts, without HTTP: full-CASE-ROUND.txt
#   rate     loadgen at 60,000 requests/s: rate-CASE-ROUND.json
#   latency  loadgen at 10,000 requests/s: latency-CASE-ROUND.json
#
# All three without a second argument. A run whose file is there is not made
# again, so the script goes on where it was stopped. summary.py reads OUT.
# With GOFLAGS=-ldflags=-funcalign=64 in the environment every function of each
# program begins at a multiple of 64 bytes (README.md says why).
#
# BEFORE is another commit to compare with. If that one has the stream too,
# CASES='before none before-1000 1000' opens 1,000 on both. RATE offers
# another number of requests/s in place of the 60,000.
set -euo pipefail

mkdir -p "$1"
out=$(realpath "$1")
parts=${2:-full rate latency}
rounds=${ROUNDS:-20} port=18090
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
git -C "$root" worktree add --quiet --detach "$bin/old" "${BEFORE:-f0b6a6c}"
cp "$root/internal/engine/accounts_bench_test.go" "$bin/old/internal/engine/"
for v in old new; do
	src=$root
	[ $v = new ] || src=$bin/old
	(cd "$src" && go build -o "$bin/engine-$v" ./cmd/engine && go test -c -o "$bin/test-$v" ./internal/engine)
done
(cd "$root" && go build -o "$bin/loadgen" ./cmd/loadgen)
go -C "$root/bench-results" build -o "$bin/streams" ./account-stream/streams
"$bin/streams" keys 1000 "$bin/secret" "$bin/keys"
head -1 "$bin/secret" > "$bin/key"
{
	echo "commit: $(git -C "$root" rev-parse HEAD)$([ -z "$(git -C "$root" status --porcelain -- . ':!bench-results')" ] || echo ' (modified)')"
	echo "compared with: ${BEFORE:-f0b6a6c}"
	echo "go: $(go version)"
	echo "flags: $(go env GOFLAGS)"
	echo "os: $(uname -srm)"
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
	echo "file system: $(df -PT "$bin" | awk 'NR==2 {print $2}')"
} > "$out/env.txt"

full() { # CASE ROUND
	local v=new streams=0 file=$out/full-$1-$2.txt
	[[ $1 != before* ]] || v=old
	[[ $1 != *1000 ]] || streams=1000
	(cd "$root/internal/engine" && "$bin/test-$v" -test.run '^$' -test.bench "^BenchmarkAccounts\$/^streams=$streams\$" -test.benchtime 4x) > "$file.part"
	grep -q cmds/s "$file.part"
	mv "$file.part" "$file"
}

load() { # PART CASE ROUND RATE
	local v=new data file=$out/$1-$2-$3 opened=
	[[ $2 != before* ]] || v=old
	data=$(mktemp -d)
	"$bin/engine-$v" -addr 127.0.0.1:$port -data "$data" -symbols BTC-USD -keys "$bin/keys" -allow-self-trade > /dev/null 2> "$bin/engine.log" &
	pids=($!)
	for _ in $(seq 100); do
		! curl -fs "http://127.0.0.1:$port/healthz" > /dev/null || break
		sleep 0.1
	done
	if [[ $2 = *1000 ]]; then
		"$bin/streams" 127.0.0.1:$port "$bin/secret" > "$bin/streams.txt" 2>&1 &
		pids=($! "${pids[@]}")
		for _ in $(seq 100); do
			! grep -q '^open 1000' "$bin/streams.txt" || { opened=1; break; }
			sleep 0.1
		done
		[ -n "$opened" ] || { cat "$bin/streams.txt" >&2; exit 1; }
	fi
	# Offered more than it takes, loadgen calls its run invalid.
	"$bin/loadgen" -addr 127.0.0.1:$port -key-file "$bin/key" -rate "$4" -warmup 5s -duration 15s -out "$file.part" > /dev/null 2>&1 || [ "$1" = rate ]
	stop
	[[ $2 != *1000 ]] || grep -v '^open' "$bin/streams.txt" > "$file.streams.txt"
	mv "$file.part" "$file.json"
	rm -rf "$data"
}

read -ra cases <<< "${CASES:-before none 1000}"
for part in $parts; do
	for ((r = 1; r <= rounds; r++)); do
		for i in "${!cases[@]}"; do
			c=${cases[(i + r) % ${#cases[@]}]}
			[ ! -e "$out/$part-$c-$r.txt" ] && [ ! -e "$out/$part-$c-$r.json" ] || continue
			echo "$(date -u +%T) $part, round $r: $c"
			case $part in
			full) full "$c" "$r" ;;
			rate) load rate "$c" "$r" "${RATE:-60000}" ;;
			latency) load latency "$c" "$r" 10000 ;;
			esac
		done
	done
done
