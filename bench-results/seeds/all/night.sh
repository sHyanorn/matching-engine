# All 10,000 published seeds in 20 chunks of 500 on c5b2395, then the state audits of the 100.
# HEAVY held by this job: 4 jobs, normal priority. Stops at a chunk boundary 22 h after the
# first start (night/start.txt) or when pm-notes-wt/QUIET exists. Resumable: passed chunks and
# finished audits are skipped by the harness.
set -uo pipefail
O=~/me-s1/opt
export PATH=$O/gcc-16.2.0/bin:$O/cmake-4.5.1-linux-x86_64/bin:$O/go/bin:$PATH LD_LIBRARY_PATH=$O/gcc-16.2.0/lib64
H=~/me-seeds; D=$H/run; OUT=$H/night; R=$H/repo
export GOTOOLCHAIN=local GOPATH=$H/gopath GOCACHE=$H/gocache CC=gcc CXX=g++
QUIET=/mnt/c/Users/user/Desktop/GitHub-Repos/pm-notes-wt/QUIET
REV=c5b2395480d6f19c680115ffaaefadfbb26804b6
t() { date -u +%FT%TZ; }
echo "== night.sh start $(t)"
mkdir -p $OUT/seeds/chunks
[ -s $OUT/start.txt ] || t > $OUT/start.txt
deadline=$(( $(date -u -d "$(cat $OUT/start.txt)" +%s) + 22 * 3600 ))
stop() { # WHERE: exits 4 past the 22 h limit, 5 while QUIET exists
	if [ "$(date -u +%s)" -gt "$deadline" ]; then echo "== stopped before $1: past the 22 h limit $(t)"; exit 4; fi
	if [ -e $QUIET ]; then echo "== stopped before $1: QUIET exists $(t)"; exit 5; fi
}
git -C $R log --oneline -1
a=$D/bench/matching-engine_adapter.so
echo "adapter: $(sha256sum $a)"; go version -m $a | grep -E 'vcs\.(revision|modified)'
if [ "$(git -C $R rev-parse HEAD)" != $REV ] || [ -n "$(git -C $R status --porcelain)" ] ||
	! go version -m $a | grep -qx "	build	vcs.revision=$REV" || ! go version -m $a | grep -qx '	build	vcs.modified=false'; then
	echo "== the repository or the adapter is not c5b2395 unmodified $(t)"; exit 1
fi
# The chunks of `scripts/harness.sh seeds all`, run one at a time to stop at a chunk boundary.
python3 -I - $D/bench/reference/correctness_hash.txt $OUT/seeds/chunks <<'PY'
import os, re, sys
cells = {}
for line in open(sys.argv[1]):
    m = re.match(r"^[0-9a-f]{64}  ([a-z0-9-]+)_seed(\d+)_count1000000_reports\.txt$", line.strip())
    if m:
        cells.setdefault(int(m.group(2)), set()).add(m.group(1))
five = {"static", "normal", "swing-25", "swing-40", "flash-crash"}
pool = sorted(s for s, sc in cells.items() if sc >= five and s != 23)
for i in range(0, len(pool), 500):
    with open(os.path.join(sys.argv[2], f"{i // 500 + 1:02d}.txt"), "w") as f:
        f.write("".join(f"{s}\n" for s in pool[i:i + 500]))
print(f"{len(pool)} seeds in {(len(pool) + 499) // 500} chunks")
PY
for c in $OUT/seeds/chunks/*.txt; do
	stop "chunk $(basename $c .txt)"
	echo "== chunk $(basename $c .txt) start $(t), load $(cut -d' ' -f1-3 /proc/loadavg)"
	ENGINES=matching-engine JOBS=4 $R/scripts/harness.sh seeds $D $OUT @$c 2>&1 | grep -E '^result|skipped|FAIL|CRASH|TIMEOUT|ERROR|reproduce'
	rc=${PIPESTATUS[0]}
	echo "== chunk $(basename $c .txt) exit $rc end $(t)"
	[ $rc -eq 0 ] || exit 1
done
stop "the audits"
cp $R/bench-results/seeds/matching-engine-100.json $OUT/the100.json
echo "== seed-audits start $(t)"
ENGINES=matching-engine $R/scripts/harness.sh seed-audits $D $OUT $OUT/the100.json 2>&1 | grep -vE '^Generating|^generated'
rc=${PIPESTATUS[0]}
echo "== seed-audits exit $rc end $(t)"
exit $rc
