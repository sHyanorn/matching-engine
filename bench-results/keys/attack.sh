#!/usr/bin/env bash
# Usage: bench-results/keys/attack.sh OUT ROUNDS [COMMIT]
#        bench-results/keys/attack.sh OUT reloads [COMMIT]
#
# On Linux, from a clone of this repository with its history: attack/main.go
# against the engine of COMMIT, without one that of the commit checked out. 300
# rounds take about a minute. With reloads it times those that have to cancel
# orders.
set -euo pipefail
out=$(realpath -m "$1") rounds=$2 commit=$(git rev-parse "${3:-HEAD}")
cd "$(dirname "$0")"
bin=$(mktemp -d)
trap 'git worktree remove --force "$bin/src" 2> /dev/null || true; rm -rf "$bin"' EXIT
git worktree add --quiet --detach "$bin/src" "$commit"
(cd "$bin/src" && go build -o "$bin/engine" ./cmd/engine)
go build -o "$bin/attack" ./attack
[ "$rounds" != reloads ] || rounds=
{
	echo "commit: $commit, $(uname -srm), $(nproc) logical CPUs"
	"$bin/attack" "$bin/engine" ${rounds:+"$rounds"} 2> "$bin/log"
} | tee "$out"
