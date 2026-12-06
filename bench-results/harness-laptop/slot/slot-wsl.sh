# The WSL part of slot.sh: env.txt, the 20 audits, rounds 1 to LAST and the
# summary, into ~/me-s6/MODE, from the build of build.sh at the
# repository's head. No nice, no other job. done.txt is written last; a
# slot directory without it was interrupted.
set -uo pipefail
. /mnt/c/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6-out/env.sh
mode=$1 last=$2
H=~/me-s6; R=$H/repo; D=$H/run; OUT=$H/$mode
t() { date -u +%FT%TZ; }
if [ -e $OUT ]; then echo "$OUT exists, nothing runs"; exit 2; fi
if [ $mode = slot2 ] && { [ ! -d $H/slot ] || [ -e $H/slot/done.txt ]; }; then
	echo "slot2 runs only after a slot that stopped before its end; nothing runs"; exit 2
fi
head=$(git -C $R rev-parse HEAD)
for e in matching-engine matching-engine-single; do
	built=$(go version -m $D/bench/${e}_adapter.so | sed -n 's/.*vcs\.revision=//p')
	if [ "$built" != "$head" ]; then echo "$e was built from $built, not the head $head; run build.sh first"; exit 2; fi
done
mkdir -p $OUT
export ENGINES="matching-engine matching-engine-single cpptrader kautenja"
{
	echo "mode: $mode, rounds 1 to $last, started $(t)"
	echo "code: main's head $head, tree $(git -C $R rev-parse 'HEAD^{tree}'), uncommitted changes: $(git -C $R status --porcelain | wc -l) files"
	echo "protocol: D055, last changed in $(TZ=UTC git -C $R log -1 -s --format='%H %cd' --date=format-local:%FT%TZ -L '/^## D055 /,/^- Limits:/:docs/DECISIONS.md')"
	echo "engines: $ENGINES"
	echo "pinning: the harness's defaults, matcher on vCPU 2, drainer on vCPU 3; no nice, no taskset"
	echo "go: $(go version); gcc: $(gcc --version | head -1); cmake: $(cmake --version | head -1)"
	echo "os: $(uname -srm), $(nproc) CPUs allowed, cgroup cpu.max: $(cat /sys/fs/cgroup/cpu.max 2> /dev/null)"
	echo "kernel boot id: $(cat /proc/sys/kernel/random/boot_id)"
	echo "clock source: $(cat /sys/devices/system/clocksource/clocksource0/current_clocksource)"
	echo "loadavg at start: $(cat /proc/loadavg)"
	echo "memory: $(free -m | awk '/^Mem:/ {print $2 " MiB total, " $7 " MiB available"}')"
	lscpu
} > $OUT/env.txt
echo "audit start $(t)"
$R/scripts/harness.sh audit $D $OUT > $OUT/audit.log 2>&1
echo "audit exit $? end $(t)"
$R/scripts/harness.sh perf $D $OUT 1 $last
echo "perf exit $? end $(t)"
PERF_RUNS=$last $R/scripts/harness.sh summary $OUT > $OUT/summary.txt
echo "summary exit $?"
grep -E '^result|^batch rule|^the book|claim:' $OUT/summary.txt
echo "complete $(t)" > $OUT/done.txt
