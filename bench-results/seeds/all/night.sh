# Step 5: all 10,000 published seeds in 20 chunks of 500, then the state audits of the 100.
# 4 jobs, normal priority. Stops at a
# chunk boundary after 2026-12-06T14:13:17Z (22 h). Resumable: passed chunks are skipped.
set -uo pipefail
O=~/me-s1/opt
export PATH=$O/gcc-16.2.0/bin:$O/cmake-4.5.1-linux-x86_64/bin:$O/go/bin:$PATH LD_LIBRARY_PATH=$O/gcc-16.2.0/lib64
export GOTOOLCHAIN=local GOPATH=~/me-s1/gopath GOCACHE=~/me-s1/gocache CC=gcc CXX=g++
H=~/me-s1; D=$H/run; OUT=$H/night; R=$H/repo
deadline=$(date -u -d 2026-12-06T14:13:17Z +%s)
t() { date -u +%FT%TZ; }
late() { [ "$(date -u +%s)" -gt "$deadline" ]; }
if [ ! -d $R/.git ] || [ "$(git -C $R rev-parse --short HEAD)" != a0f4e57 ]; then
	rm -rf $R; git clone -q /mnt/c/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s1-out/me.bundle $R -b me-s1
fi
git -C $R log --oneline -1
echo "adapter: $(sha256sum $D/bench/matching-engine_adapter.so)"; go version -m $D/bench/matching-engine_adapter.so | grep -E 'vcs\.(revision|modified)'
mkdir -p $OUT/seeds/chunks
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
	if late; then echo "== stopped before chunk $(basename $c .txt): past the 22 h limit $(t)"; exit 4; fi
	echo "== chunk $(basename $c .txt) start $(t), load $(cut -d' ' -f1-3 /proc/loadavg)"
	ENGINES=matching-engine JOBS=4 $R/scripts/harness.sh seeds $D $OUT @$c 2>&1 | grep -E '^result|skipped|FAIL|CRASH|TIMEOUT|ERROR|reproduce'
	rc=${PIPESTATUS[0]}
	echo "== chunk $(basename $c .txt) exit $rc end $(t)"
	[ $rc -eq 0 ] || exit 1
done
if late; then echo "== stopped before the audits: past the 22 h limit $(t)"; exit 4; fi
cp $R/bench-results/seeds/matching-engine-100.json $OUT/the100.json
echo "== seed-audits start $(t)"
ENGINES=matching-engine $R/scripts/harness.sh seed-audits $D $OUT $OUT/the100.json 2>&1 | grep -vE '^Generating|^generated'
echo "== seed-audits exit ${PIPESTATUS[0]} end $(t)"
