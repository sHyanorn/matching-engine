# bash build.sh REF builds everything the timed slot needs from REF of
# me-s6-out/REF.bundle (me-s6 before landing, main after), at nice 19 on
# 2 vCPUs (4 and 5) with 2 jobs. Times nothing.
set -euo pipefail
. /mnt/c/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6-out/env.sh
H=~/me-s6; R=$H/repo; D=$H/run
REF=$1
B=/mnt/c/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6-out/$REF.bundle
echo "start $(date -u +%FT%TZ)"
# A repository without a remote, so that go build stamps the commit into the adapters.
rm -rf $R; git init -q $R
git -C $R fetch -q $B $REF
git -C $R checkout -q --detach FETCH_HEAD
git -C $R log --oneline -1; git -C $R remote -v | wc -l
export ENGINES="matching-engine matching-engine-single cpptrader kautenja" JOBS=2 GOFLAGS=-p=2
nice -n 19 taskset -c 4,5 $R/scripts/harness.sh setup $D
cd $D/bench
for e in $ENGINES liquibook; do sha256sum ${e}_adapter.so; done
for e in matching-engine matching-engine-single; do go version -m ${e}_adapter.so | grep -E 'go1|vcs\.(revision|modified)'; done
for e in cpptrader kautenja liquibook; do echo "$e: $(strings ${e}_adapter.so | grep -m1 'GCC: (GNU)')"; done
grep -h '^[A-Z_]*_REF=' scripts/build_baselines.sh additional_references/{cpptrader,kautenja}_adapter/build.sh
sed -n 's/^CMAKE_CXX_COMPILER:[A-Z]*=//p' build/CMakeCache.txt
echo "end $(date -u +%FT%TZ)"
