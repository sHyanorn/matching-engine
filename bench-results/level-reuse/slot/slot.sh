# The slot of D058, run from Git Bash on Windows in this repository's
# worktree:
#   bash bench-results/level-reuse/slot/slot.sh slot    the slot
#   bash bench-results/level-reuse/slot/slot.sh slot2   the one new complete
#        slot D058 allows after a slot interrupted after a measured run
#   bash bench-results/level-reuse/slot/slot.sh dry     outside any slot,
#        times and publishes nothing (slot-wsl.sh)
# slot and slot2 run only while pm-notes-wt/QUIET, beside this worktree's
# parent folder, exists and names "me-1c slot", which the PM writes when it
# books the slot and removes after it; HEAVY must not exist. dry runs only
# while neither exists. First it waits for WSL's load to settle (below).
# The check of D053 (check.sh of D055's slot: WSL's
# 1-minute load below 0.5, mains power, Windows busy below 10% over 60 s)
# runs up to three times, 5 minutes apart; after three failures nothing
# runs and it exits 1. dry runs the check once and goes on whatever it
# reads. From the passing check, scripts/hostcpu.py records the host's
# processors until the WSL part (slot-wsl.sh) ends; the slot's minutes
# count from the start of that check. Then the WSL part's directory is
# copied to OUT/MODE-wsl-TIME.tgz, and the host record per run goes to
# OUT/MODE/host-runs-TIME.txt, OUT being the worktree's folder with -out/1c
# added to its name.
set -uo pipefail
mode=${1:-}
case $mode in slot | slot2 | dry) ;; *) echo "usage: bash slot.sh slot|slot2|dry" >&2; exit 2 ;; esac
here=$(cd "$(dirname "$0")" && pwd)
R=$(cd "$here/../../.." && pwd)
P=$(cd "$R/../.." && pwd)/pm-notes-wt
W=$R-out/1c
O=$W/$mode
. "$R/bench-results/harness-laptop/slot/check.sh"
wsl() { MSYS_NO_PATHCONV=1 wsl.exe -d Ubuntu-24.04 -- "$@"; }
mnt() { echo "/mnt/${1:1:1}${1:2}"; } # /c/x in Git Bash is /mnt/c/x in WSL
t() { date -u +%FT%TZ; }
if [ -e $P/HEAVY ]; then echo "HEAVY exists, nothing runs"; exit 3; fi
if [ $mode = dry ]; then
	if [ -e $P/QUIET ]; then echo "QUIET exists, nothing runs"; exit 3; fi
	export WSLENV=${WSLENV:+$WSLENV:}DRY_PARTS:DRY_ROUNDS:DRY_SCENARIOS:DRY_D_ROUNDS
elif [ ! -e $P/QUIET ] || ! grep -q 'me-1c slot' $P/QUIET; then
	echo "QUIET does not exist or does not name me-1c slot; nothing runs"
	exit 3
fi
mkdir -p "$O"
if [ -e "$O/lock" ] && kill -0 "$(cat "$O/lock")" 2> /dev/null; then echo "slot.sh $mode already runs, pid $(cat "$O/lock")"; exit 3; fi
echo $$ > "$O/lock"
trap 'rm -f "$O/lock"' EXIT

# Before the check, the start rule the PM set on 2026-12-07 for every
# exclusive slot: WSL's 1-minute load below 0.5 and 5-minute load below
# 1.0, read every 30 s for at most 20 minutes, so that heavy work that has
# just stopped does not reach the timed runs; otherwise nothing runs. dry
# reads it once and goes on.
calm=
for ((i = 0; i <= 40; i++)); do
	read -r l1 l5 _ <<< "$(wsl cat /proc/loadavg)"
	echo "load wait $(t): WSL 1-minute load $l1, 5-minute load $l5" | tee -a "$O/precheck.txt"
	if awk -v a="$l1" -v b="$l5" 'BEGIN { exit !(a < 0.5 && b < 1.0) }'; then calm=1; break; fi
	[ $mode != dry ] || break
	[ $i = 40 ] || sleep 30
done
if [ -z "$calm" ] && [ $mode != dry ]; then echo "WSL's load stayed at or above 0.5 or 1.0 for 20 minutes: nothing runs"; exit 1; fi

pass= tries=3
[ $mode = dry ] && tries=1
for ((attempt = 1; attempt <= tries; attempt++)); do
	[ "$attempt" = 1 ] || sleep 300
	start=$(date +%s)
	at=$(date -u -d @$start +%FT%TZ)
	{
		echo "== $mode, attempt $attempt at $at"
		load=$(wsl cat /proc/loadavg)
		echo "WSL loadavg: $load"
		power=$(powershell -NoProfile -Command '(Get-CimInstance -Namespace root/wmi -ClassName BatteryStatus).PowerOnline' | tr -d '\r')
		echo "mains power: $power"
		echo "power scheme and AC overlay: $(powershell -NoProfile -Command '$p = Get-ItemProperty HKLM:\SYSTEM\CurrentControlSet\Control\Power\User\PowerSchemes; "$($p.ActivePowerScheme) $($p.ActiveOverlayAcPowerScheme)"' | tr -d '\r')"
		csv=$O/precheck-${at//:/}.csv
		python "$R/scripts/hostcpu.py" record 60 "$csv"
		cpu=$(python -c 'import csv, statistics, sys; print(round(statistics.fmean(float(r["busy_total"]) for r in csv.DictReader(open(sys.argv[1]))), 2))' "$csv")
		echo "Windows busy over 60 s, mean %: $cpu"
		if check_pass "${load%% *}" "$cpu" "$power"; then echo pass; else echo fail; fi
	} 2>&1 | tee -a "$O/precheck.txt"
	if [ "$(tail -1 "$O/precheck.txt")" = pass ]; then pass=1; break; fi
done
if [ -z "$pass" ] && [ $mode != dry ]; then echo "three failures: nothing runs"; exit 1; fi
stamp=$(date -u +%Y%m%dT%H%M%SZ)
echo "minutes count from $at, the start of attempt $attempt" >> "$O/precheck.txt"

python "$R/scripts/hostcpu.py" cores > "$O/host-cores.txt"
python "$R/scripts/hostcpu.py" record 7200 "$O/host-cpu-$stamp.csv" &
rec=$!
echo "host record from $(t)"
wsl bash "$(mnt "$here")/slot-wsl.sh" $mode $start
rc=$?
taskkill //F //T //PID "$(cat /proc/$rec/winpid)" > /dev/null
echo "host record stopped $(t); WSL part exit $rc"
wsl bash -c "tar -C ~/me-1c -czf $(mnt "$W")/$mode-wsl-$stamp.tgz $mode"
wsl bash -c "cat ~/me-1c/$mode/runs.txt" > "$O/runs.txt"
python "$R/scripts/hostcpu.py" runs "$O/host-cores.txt" "$O/host-cpu-$stamp.csv" "$O/runs.txt" > "$O/host-runs-$stamp.txt"
exit $rc
