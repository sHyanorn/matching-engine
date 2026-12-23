#!/usr/bin/env bash
# How long the engine takes to start with its default settings (D087):
#
#   bash bench-results/restart-default/run.sh [DIR]
#
# writes data directories of 1 and 10 symbols into DIR, starts the engine on
# each 5 times from the page cache and, as root on Linux, twice from the
# disk, and prints a line for each start: the set, where the files came
# from, the open orders, the commands replayed, the time in the log line
# "recovered" and the seconds from the start of the process to the first
# answer of /healthz. DIR needs 6 GB; a set already there is used again.
#
# Every order has a client_id, at most 200,000 orders rest in all, and a
# segment holds 2^20 commands, 56 MiB of the default 64. The sets:
#   log-N      N symbols with one such segment and no snapshot
#   day-N      N symbols after ten segments in all, about 5.8 million
#              client_ids: snapshots, and a full segment for each symbol
#   sealed-N   the same just after the snapshots, one command to replay
#   quarter-10 log-10 with segments of 2^18, as -segment-size 16777216 has
set -euo pipefail
cd "$(dirname "$0")/../.."
dir=${1:-$(mktemp -d)}
mkdir -p "$dir"
go build -o "$dir/engine" ./cmd/engine
go test -c -o "$dir/engine.test" ./internal/engine
"$dir/engine" keygen 1 "$dir/key" > "$dir/keys"

write() { # SET SYMBOLS SEGMENTS RECORDS TAIL
	[ -e "$dir/$1.done" ] && return
	"$dir/engine.test" -test.run '^TestWriteRestartSet$' -test.v -restart-dir "$dir/$1" -restart-flow named \
		-restart-symbols "$2" -restart-k "$3" -restart-records "$4" -restart-tail "$5" | grep -o 'set: .*' >&2
	rm -rf "$dir/$1/full"
	touch "$dir/$1.done"
}
write log-1 1 0 1048576 1048576
write log-10 10 0 1048576 1048576
write quarter-10 10 0 262144 262144
write day-1 1 10 1048576 1048576
write day-10 10 1 1048576 1048576
write sealed-1 1 10 1048576 1
write sealed-10 10 1 1048576 1

start() { # SET SYMBOLS FROM
	local symbols out began pid
	symbols=$(seq -f 'S%05g' -s, 0 $(($2 - 1)))
	out="$dir/log.txt"
	began=$(date +%s.%N)
	"$dir/engine" -addr 127.0.0.1:18080 -keys "$dir/keys" -data "$dir/$1/snap" -symbols "$symbols" > /dev/null 2> "$out" &
	pid=$!
	until curl -sf http://127.0.0.1:18080/healthz > /dev/null; do
		kill -0 $pid || { cat "$out" >&2; exit 1; }
		sleep 0.02
	done
	printf '%-10s %-5s %s\n' "$1" "$3" "$(python3 - "$out" "$began" "$(date +%s.%N)" <<-'PY'
		import json, sys
		r = next(json.loads(l) for l in open(sys.argv[1]) if '"recovered"' in l)
		print(f"{r['open_orders']:7} {r['commands_replayed']:9} {r['took']:>14} {float(sys.argv[3]) - float(sys.argv[2]):6.2f}")
	PY
	)"
	kill $pid
	wait $pid
}
echo "set        from  open_orders commands took seconds"
for set in log-1:1 day-1:1 sealed-1:1 quarter-10:10 sealed-10:10 log-10:10 day-10:10; do
	name=${set%:*} n=${set#*:}
	cat "$dir/$name"/snap/* > /dev/null
	for _ in 1 2 3 4 5; do start "$name" "$n" cache; done
	for _ in 1 2; do
		sync
		if [ -w /proc/sys/vm/drop_caches ]; then
			echo 3 > /proc/sys/vm/drop_caches
			start "$name" "$n" disk
		fi
	done
done
