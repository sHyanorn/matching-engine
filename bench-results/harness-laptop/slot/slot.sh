# The timed slot of D055, run from Git Bash on Windows:
#   bash slot.sh rehearsal   one round and the 20 audits, not published
#   bash slot.sh slot        the slot: 20 audits and 10 rounds, 200 runs
#   bash slot.sh slot2       the second slot, only if the first stopped
#                            after a measured run (D055)
# It refuses to start while HEAVY exists, or QUIET exists and is not its
# own (first line "me-s6 slot.sh MODE PID") or that slot.sh still runs. It
# writes QUIET before the check of D053 and removes it when it exits, right
# after the WSL part; jobs that started earlier are not stopped by QUIET,
# and the check's WSL load shows them. The check runs up to three times, 5
# minutes apart, and a value it cannot read fails it (check.sh); after three
# failures nothing runs, it exits 1, and a later call may check again. Once
# a check passed, MODE does not run again, and in WSL a mode whose
# directory exists does not run again (every run is published, none is run
# again). After the check: the host record, then in WSL (slot-wsl.sh)
# env.txt, `harness.sh audit`, `harness.sh perf 1 N` and the summary.
set -uo pipefail
mode=${1:-}
case $mode in slot | slot2) last=10 ;; rehearsal) last=1 ;; *) echo "usage: bash slot.sh rehearsal|slot|slot2" >&2; exit 2 ;; esac
W=C:/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6-out
R=C:/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6
O=$W/$mode
Q=C:/Users/user/Desktop/GitHub-Repos/pm-notes-wt/QUIET
. "$W/check.sh"
wsl() { MSYS_NO_PATHCONV=1 wsl.exe -d Ubuntu-24.04 -- "$@"; }
t() { date -u +%FT%TZ; }
if [ -e C:/Users/user/Desktop/GitHub-Repos/pm-notes-wt/HEAVY ]; then echo "HEAVY exists, nothing runs"; exit 3; fi
if [ -e $Q ]; then
	read -r a b qmode qpid < $Q
	if [ "$a $b" != "me-s6 slot.sh" ]; then echo "QUIET exists, written by someone else, nothing runs"; exit 3; fi
	if kill -0 "$qpid" 2> /dev/null; then echo "QUIET is held by slot.sh $qmode, pid $qpid, which still runs; nothing runs"; exit 3; fi
fi
if [ -e "$O/passed" ]; then echo "$mode passed its check before and does not run again"; exit 2; fi
mkdir -p "$O"
printf 'me-s6 slot.sh %s %s\nwritten %s; removed when slot.sh exits\n' "$mode" "$$" "$(t)" > $Q
trap 'rm -f $Q; echo "QUIET removed $(t)"' EXIT
echo "QUIET written $(t)"

# The check of D053: WSL load, mains power, Windows' CPU over 60 s.
pass=
for attempt in 1 2 3; do
	[ "$attempt" = 1 ] || sleep 300
	at=$(t)
	{
		echo "== attempt $attempt at $at"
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
if [ -z "$pass" ]; then echo "three failures: nothing runs"; exit 1; fi
echo "$(t)" > "$O/passed"

# The host record, once a second, until the WSL part ends.
python "$R/scripts/hostcpu.py" cores > "$O/host-cores.txt"
python "$R/scripts/hostcpu.py" record 7200 "$O/host-cpu.csv" &
rec=$!
echo "host record from $(t)"
wsl bash /mnt/c/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6-out/slot-wsl.sh "$mode" "$last"
rc=$?
rm -f $Q
echo "QUIET removed $(t)"
trap - EXIT
taskkill //F //T //PID "$(cat /proc/$rec/winpid)" > /dev/null
echo "host record stopped $(t); WSL part exit $rc"
wsl tar -C ~/me-s6 -czf "/mnt/c/Users/user/Desktop/GitHub-Repos/matching-engine-wt/me-s6-out/$mode-wsl.tgz" "$mode"
wsl cat "~/me-s6/$mode/runs.txt" > "$O/runs.txt"
python "$R/scripts/hostcpu.py" runs "$O/host-cores.txt" "$O/host-cpu.csv" "$O/runs.txt" > "$O/host-runs.txt"
exit $rc
