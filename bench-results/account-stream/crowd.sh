#!/usr/bin/env bash
# Usage: bench-results/account-stream/crowd.sh OUT [many|live|far]
#
# On Linux, from a clone of this repository with its history: the runs of
# D134 for many streams of one account, and for one that keeps up or is far
# away. They compare 3e9c5d1 ("old"), the last commit that sent a client as
# much as the network took, with the commit checked out ("now").
#
#   many  1,000 connections that ask for the stream of one account: one round
#         of old, five of now
#   live  the time from an order to its event at 10,000 orders/s: ten rounds,
#         old and now in turns
#   far   60,000 events for a client with a round trip of 200 ms: once each
#
# All three without a second argument, which takes 4 minutes. OUT/crowd.txt
# gets a line for each run, and crowd.py sums them up.
set -euo pipefail

mkdir -p "$1"
out=$(realpath "$1")
root=$(git rev-parse --show-toplevel)
bin=$(mktemp -d)
trap 'git -C "$root" worktree remove --force "$bin/src"; rm -rf "$bin"' EXIT
git -C "$root" worktree add --quiet --detach "$bin/src" 3e9c5d1
(cd "$bin/src" && go build -o "$bin/old" ./cmd/engine)
(cd "$root" && go build -o "$bin/now" ./cmd/engine)
go -C "$root/bench-results" build -o "$bin/crowd" ./account-stream/crowd
{
	echo "commit: $(git -C "$root" rev-parse HEAD)$([ -z "$(git -C "$root" status --porcelain -- . ':!bench-results')" ] || echo ' (modified)')"
	echo "go: $(go version)"
	echo "os: $(uname -srm)"
	echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ //'), $(nproc) logical CPUs"
} > "$out/env.txt"

run() { # ENGINE PART ROUND
	local said
	said=$("$bin/crowd" "$bin/$1" "$2")
	echo "$1 $2 round $3 $said" | tee -a "$out/crowd.txt"
}

for part in ${2:-many live far}; do
	case $part in
	many)
		run old many 1
		for r in 1 2 3 4 5; do run now many "$r"; done
		;;
	live)
		for r in 1 3 5 7 9; do
			run old live "$r"
			run now live "$r"
			run now live $((r + 1))
			run old live $((r + 1))
		done
		;;
	far)
		run old far 1
		run now far 1
		;;
	esac
done
