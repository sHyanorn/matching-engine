#!/usr/bin/env bash
# Usage: bench-results/keys/lookup.sh OUT ROUNDS
#
# From a clone of this repository with its history: BenchmarkAccount with 1,
# 1,000 and 10,000 keys, with the lookup of dba3ebf ("old"), which compares
# the key with every configured one, and with that of the checkout ("new"),
# in turns. Every function begins at a multiple of 64 bytes, where the old
# loop is at its fastest (../account-stream). Ten rounds take a minute.
set -euo pipefail

out=$(realpath "$1")
root=$(git rev-parse --show-toplevel)
bin=$(mktemp -d)
trap 'git -C "$root" worktree remove --force "$bin/src"; rm -rf "$bin"' EXIT
git -C "$root" worktree add --quiet --detach "$bin/src" dba3ebf
cp "$root/internal/auth/auth_test.go" "$bin/src/internal/auth/"
(cd "$bin/src" && go test -c -ldflags=-funcalign=64 -o "$bin/old" ./internal/auth)
(cd "$root" && go test -c -ldflags=-funcalign=64 -o "$bin/new" ./internal/auth)
for ((r = 1; r <= $2; r++)); do
	for v in old new; do
		"$bin/$v" -test.run '^$' -test.bench Account -test.benchtime 0.3s | sed -n "s|^BenchmarkAccount/|round $r $v |p"
	done
done > "$out"
