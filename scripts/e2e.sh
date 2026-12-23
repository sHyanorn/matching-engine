#!/usr/bin/env bash
# Measures end-to-end latency as docs/BENCHMARKS.md describes. For each
# rate it starts a fresh engine on an empty data directory, offers the
# order flow with loadgen, and stops the engine. The sweep stops at the
# first rate whose run is invalid.
#
#   scripts/e2e.sh OUT [RATE...]
#
# The default rates are 10000 15000 20000 25000 30000 40000 50000. OUT gets
# env.txt, runs.txt (a line per run: its name and the UTC times at which
# loadgen started and ended) and, per run, loadgen's report (rate-R-N.json
# and .txt) and the engine's /metrics at the end (rate-R-N.metrics.txt).
# Settings: REPEATS (runs per rate, default 3), WARMUP (10s), DURATION
# (30s), PORT (18080), ENGINE_FLAGS, LOADGEN_FLAGS, COMMIT, which env.txt
# names in place of git's HEAD, for a copy without git, ENGINE and LOADGEN,
# programs to use in place of building them, and ENGINE_CPUS and
# LOADGEN_CPUS, lists of CPUs such as 0-3 to hold each to.
set -euo pipefail

out=${1:?usage: scripts/e2e.sh OUT [RATE...]}
shift
[ $# -gt 0 ] || set -- 10000 15000 20000 25000 30000 40000 50000
repeats=${REPEATS:-3} warmup=${WARMUP:-10s} duration=${DURATION:-30s} port=${PORT:-18080}
addr=127.0.0.1:$port

mkdir -p "$out"
bin=$(mktemp -d)
pid=
trap 'rm -rf "$bin"; [ -z "$pid" ] || kill "$pid" 2>/dev/null || true' EXIT
if [ -n "${ENGINE:-}" ]; then cp "$ENGINE" "$bin/engine"; else go build -o "$bin/engine" ./cmd/engine; fi
if [ -n "${LOADGEN:-}" ]; then cp "$LOADGEN" "$bin/loadgen"; else go build -o "$bin/loadgen" ./cmd/loadgen; fi
# v0.2.1 and earlier let an account trade with itself and have no flag for it.
self=
case $("$bin/engine" -h 2>&1 || true) in *-allow-self-trade*) self=-allow-self-trade ;; esac
on_engine=() on_loadgen=()
[ -z "${ENGINE_CPUS:-}" ] || on_engine=(taskset -c "$ENGINE_CPUS")
[ -z "${LOADGEN_CPUS:-}" ] || on_loadgen=(taskset -c "$LOADGEN_CPUS")
# The engine reads the keys file and loadgen presents its key (D060).
"$bin/engine" keygen -keys "$bin/keys" 1 "$bin/key"

data=$(mktemp -d)
{
	echo "commit: ${COMMIT:-$(git rev-parse --short HEAD)$([ -z "$(git status --porcelain -- . ':!bench-results')" ] || echo ' (modified)')}"
	echo "go: $(go version)"
	echo "os: $(uname -srm)"
	if [ -r /proc/cpuinfo ]; then
		echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
	else
		echo "cpu: $(sysctl -n machdep.cpu.brand_string 2>/dev/null), $(sysctl -n hw.ncpu 2>/dev/null) logical CPUs"
	fi
	echo "data directory filesystem: $(df -PT "$data" 2>/dev/null | awk 'NR==2 {print $2}')"
	echo "engine flags: -symbols BTC-USD $self ${ENGINE_FLAGS:-}"
	echo "loadgen flags: -warmup $warmup -duration $duration ${LOADGEN_FLAGS:-}"
	[ -z "${ENGINE_CPUS:-}${LOADGEN_CPUS:-}" ] || echo "CPUs: engine ${ENGINE_CPUS:-all}, loadgen ${LOADGEN_CPUS:-all}"
} > "$out/env.txt"
rm -rf "$data"

valid=0
for rate in "$@"; do
	failed=0
	for n in $(seq "$repeats"); do
		data=$(mktemp -d)
		# shellcheck disable=SC2086 # the flags are meant to split
		"${on_engine[@]}" "$bin/engine" -addr "$addr" -data "$data" -symbols BTC-USD -keys "$bin/keys" $self ${ENGINE_FLAGS:-} 2> "$out/rate-$rate-$n.engine.log" > /dev/null &
		pid=$!
		up=
		for _ in $(seq 100); do
			curl -fs "http://$addr/healthz" > /dev/null && { up=1; break; }
			sleep 0.1
		done
		[ -n "$up" ] || { echo "e2e: no healthy engine on $addr after 10 s, see $out/rate-$rate-$n.engine.log" >&2; exit 1; }
		echo "== $rate/s, run $n"
		start=$(date -u +%FT%TZ)
		# shellcheck disable=SC2086
		"${on_loadgen[@]}" "$bin/loadgen" -addr "$addr" -key-file "$bin/key" -rate "$rate" -warmup "$warmup" -duration "$duration" \
			-out "$out/rate-$rate-$n.json" ${LOADGEN_FLAGS:-} | tee "$out/rate-$rate-$n.txt" && valid=$((valid + 1)) || failed=1
		echo "rate-$rate-$n $start $(date -u +%FT%TZ)" >> "$out/runs.txt"
		curl -fs "http://$addr/metrics" > "$out/rate-$rate-$n.metrics.txt" || true
		kill -TERM "$pid"
		wait "$pid" || true
		pid=
		rm -rf "$data"
		[ "$failed" = 0 ] || break 2
	done
done
[ "$valid" -gt 0 ] || { echo "e2e: no valid run" >&2; exit 1; }
