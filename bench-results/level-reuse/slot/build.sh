# bash build.sh BUNDLE COMMIT, in WSL, builds everything the slot of D058
# needs under ~/me-1c from COMMIT of the git bundle BUNDLE (main's head),
# and writes builds.txt beside this script: the SHA-256 of every file the
# slot runs or reads and what `go version -m` says of each Go build.
# slot-wsl.sh checks the files against builds.txt before it runs. Times
# nothing: nice 10 and 4 jobs, or nice 19 and 2 jobs while HEAVY exists;
# nothing starts while QUIET exists.
#
# - R: COMMIT in a repository without a remote, so go build stamps it.
# - D/bench: a copy of the directory D055's slot ran (~/me-s6/run/bench:
#   the benchmark at 424e4e5, its harness and generator, CppTrader,
#   Kautenja and Liquibook, all built with GCC 16.2.0, the seed-23
#   workloads), with this book's adapters replaced.
# - Part A: matching-engine and matching-engine-single from COMMIT, as
#   scripts/harness.sh builds them.
# - Part B: matching-engine-B, -L, -D and -LD from the worktrees of R at
#   ce354a5, 42a1ba7, ce354a5 with bench-results/level-reuse/
#   direct-reports.diff, and f138e3a.
# - Part C: replay-B.test to replay-LD.test, `go test -c -tags prof` of
#   internal/harness in the same four trees.
# - Part D: book.B.test and book.L.test, `go test -c` of internal/book.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
. "$here/env.sh"
P=$here/../../../../../pm-notes-wt
if [ -e $P/QUIET ]; then echo "QUIET exists, nothing starts" >&2; exit 3; fi
n=10 j=4
if [ -e $P/HEAVY ]; then n=19 j=2; fi
export GOMAXPROCS=$j GOFLAGS=-p=$j
bundle=$1 commit=$2
echo "start $(date -u +%FT%TZ), nice $n, $j jobs"
mkdir -p $H
rm -rf $R $T $D $X
git init -q $R
git -C $R fetch -q "$bundle" "+refs/*:refs/bundle/*"
git -C $R checkout -q --detach "$commit"
git -C $R log --oneline -1
for p in cmd internal go.mod go.sum; do
	if [ "$(git -C $R rev-parse HEAD:$p)" != "$(git -C $R rev-parse f138e3a:$p)" ]; then
		echo "$p at $commit differs from f138e3a's; D058 does not run" >&2
		exit 2
	fi
done
echo "cmd, internal, go.mod and go.sum at $commit equal f138e3a's"
for b in B:ce354a5 L:42a1ba7 D:ce354a5 LD:f138e3a; do
	git -C $R worktree add -q --detach $T/${b%%:*} ${b#*:}
done
patch -s -d $T/D -p1 < $R/bench-results/level-reuse/direct-reports.diff

mkdir -p $D $X
cp -a ~/me-s6/run/bench $D/bench
rm -f $D/bench/matching-engine*_adapter.*

adapter() { # TREE OUT
	(cd "$1" && nice -n $n go build -tags harness -buildvcs=true -buildmode=c-shared -o "$2" ./cmd/harness-adapter)
	rm -f "${2%.so}.h"
}
adapter $R $D/bench/matching-engine_adapter.so
tmp=$(mktemp -d)
cp -a $R/. $tmp
patch -s -d $tmp -p1 < $R/bench-results/harness/adapter/no-batch.diff
adapter $tmp $D/bench/matching-engine-single_adapter.so
rm -rf $tmp
for b in B L D LD; do
	adapter $T/$b $D/bench/matching-engine-${b}_adapter.so
	(cd $T/$b && nice -n $n go test -c -tags prof -o $X/replay-$b.test ./internal/harness)
done
for b in B L; do
	(cd $T/$b && nice -n $n go test -c -o $X/book.$b.test ./internal/book)
done

cd $H
{
	echo "# Builds of the slot of D058 from $(git -C $R rev-parse HEAD), $(date -u +%FT%TZ), $(go version), $(gcc --version | head -1)."
	echo "# slot-wsl.sh runs \`sha256sum -c\` on these lines from ~/me-1c."
	echo "# bin/*-X.test and bin/*.X.test come from the tree of build X (B ce354a5, L 42a1ba7, D ce354a5 with"
	echo "# direct-reports.diff, LD f138e3a); go test -c stamps no commit into them."
	sha256sum run/bench/harness run/bench/*_adapter.so run/bench/orders_*_s23_n1000000.bin \
		run/bench/reference/correctness_hash.txt bin/*.test
	echo
	echo "# go version -m"
	for f in run/bench/matching-engine*_adapter.so bin/*.test; do
		go version -m $f | grep -E -v '^\s(dep|mod)\s'
	done
} | sed "s|$HOME|~|g" > "$here/builds.txt"
grep -E '^run|^bin|vcs\.(revision|modified)' "$here/builds.txt"
echo "end $(date -u +%FT%TZ)"
