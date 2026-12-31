#!/usr/bin/env bash
# Usage: bench-results/keys/attack.sh OUT ROUNDS [COMMIT [delays]]
#        bench-results/keys/attack.sh OUT reloads [COMMIT]
#
# On Linux, from a clone of this repository with its history: attack/main.go
# against the engine of COMMIT, without one that of the commit checked out. 300
# rounds take about a minute. With delays the engine pauses where a race could
# be (delays.py). With reloads it times those that have to cancel orders.
set -euo pipefail
out=$(realpath -m "$1") rounds=$2 commit=$(git rev-parse "${3:-HEAD}")
cd "$(dirname "$0")"
bin=$(mktemp -d)
trap 'git worktree remove --force "$bin/src" 2> /dev/null || true; rm -rf "$bin"' EXIT
git worktree add --quiet --detach "$bin/src" "$commit"
[ "${4:-}" != delays ] || python3 delays.py "$bin/src"
(cd "$bin/src" && go build -o "$bin/engine" ./cmd/engine)
go build -o "$bin/attack" ./attack
[ "$rounds" != reloads ] || rounds=
{
	echo "commit: $commit${4:+ with $4}, $(uname -srm), $(nproc) logical CPUs"
	"$bin/attack" "$bin/engine" ${rounds:+"$rounds"} 2> "$bin/log"
} | tee "$out"
