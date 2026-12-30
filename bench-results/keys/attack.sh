#!/usr/bin/env bash
# Usage: bench-results/keys/attack.sh OUT [ROUNDS]
#
# From a clone of this repository: attack/main.go against the engine of the
# commit checked out. 300 rounds take about a minute.
set -euo pipefail
cd "$(dirname "$0")"
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
go build -o "$bin/engine" ../../cmd/engine
go build -o "$bin/attack" ./attack
{
	echo "commit: $(git rev-parse HEAD), $(uname -srm), $(nproc) logical CPUs"
	"$bin/attack" "$bin/engine" "${2:-300}" 2> "$bin/log"
} | tee "$1"
