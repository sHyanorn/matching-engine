#!/usr/bin/env bash
# Repeats the results of this directory (D155). histories.txt is of v0.5.0, and
# stops.txt of the same histories with stop orders (D175). Both are of the client
# before it kept an order that it cannot ask about, and mended.txt is of the one
# that does. keys.txt is of that one with keys that change.
#   run.sh faults SEEDS           each diff of faults/ against both tests, on
#                                 the seeds 1 to SEEDS, to faults.txt
#   run.sh histories FROM TO N FILE
#                                 the random histories of the seeds FROM to TO,
#                                 N processes with 20 each side by side, to
#                                 FILE. Those that are there are not run again,
#                                 so it goes on where it was stopped.
#   run.sh total FILE             what FILE adds up to
set -euo pipefail
cd "$(dirname "$0")"
here=$PWD root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# count PATTERN FILE...: the lines that match
count() { cat "${@:2}" | grep -c -- "$1" || true; }

case $1 in
faults)
	fault() { # DIFF SEEDS
		name=$(basename "$1" .diff)
		mkdir "$tmp/$name"
		git -C "$root" archive HEAD | tar -x -C "$tmp/$name"
		patch -s -p0 -d "$tmp/$name" < "$1"
		cd "$tmp/$name"
		go test ./cmd/engine -run 'TestExampleClient$' -count=1 -v > "$tmp/$name.steps" 2>&1 || true
		go test ./cmd/engine -run TestExampleClientHistories -count=1 -v -args -client-histories="$2" > "$tmp/$name.histories" 2>&1 || true
		{
			echo "$name: TestExampleClient $(grep -q '^--- PASS' "$tmp/$name.steps" && echo passed || echo failed)," \
				"histories $(count '    --- PASS' "$tmp/$name.histories") passed $(count '    --- FAIL' "$tmp/$name.histories") failed"
			for f in "$tmp/$name.steps" "$tmp/$name.histories"; do
				grep '_test.go:[0-9]*: ' "$f" | grep -v ' compared \|what happened\|the end of the log\|stderr of' | head -1 | sed 's/^ *[a-z_.0-9]*go:[0-9]*:/ /' | cut -c1-160 || true
			done
		} > "$tmp/$name.said"
	}
	export -f fault count
	export tmp root
	printf '%s\n' "$here"/faults/*.diff | xargs -P 4 -I{} bash -c 'fault {} '"$2"
	cat "$tmp"/*.said | tee "$tmp/out"
	;;
histories)
	(cd "$root" && go test -c -o "$tmp/engine.test" ./cmd/engine)
	out=$here/$5
	[ -e "$out" ] || {
		echo "# commit $(git rev-parse --short HEAD), $(nproc) CPUs, $4 processes"
		echo "# seed result comparisons after_messages trades sides subscriptions network_cut network_dead client_killed engine_killed logs_cut restored backup symbol_away triggers parked snapshots key_changed"
	} > "$out"
	twenty() { # FIRST SEED
		! grep -q "^$1 " "$out" || return 0
		mkdir "$tmp/$1"
		(cd "$root/cmd/engine" && TMPDIR=$tmp/$1 "$tmp/engine.test" -test.run TestExampleClientHistories -test.v -test.timeout 1h -client-histories=20 -client-seed="$1") > "$tmp/$1.txt" 2>&1 || cp "$tmp/$1.txt" "$here/failed-$1.txt"
		awk '
			function n(what) { return match(line, what ":[0-9]+") ? substr(line, RSTART + length(what) + 1, RLENGTH - length(what) - 1) : 0 }
			function of(name) { sub(/.*seed_/, "", name); return name }
			/^=== RUN .*seed_/ { seed = of($3) }
			/ compared [0-9]+ times/ { sub(/.* compared /, ""); said[seed] = $0 }
			/^    --- (PASS|FAIL): / {
				line = said[of($3)]
				split(line, w, /[^0-9]+/)
				print of($3), ($2 == "PASS:" ? "passed" : "FAILED"), w[1] + 0, w[2] + 0, w[3] + 0, w[4] + 0, w[5] + 0, n("network cut"), n("network dead"), n("client killed"), n("engine killed"), n("logs cut"), n("restored"), n("backup"), n("symbol away"), w[6] + 0, w[7] + 0, w[8] + 0, n("key changed")
			}' "$tmp/$1.txt" > "$tmp/$1.rows"
		cat "$tmp/$1.rows" >> "$out"
		rm -rf "${tmp:?}/$1" "$tmp/$1.txt" "$tmp/$1.rows"
	}
	export -f twenty
	export tmp root out here
	seq "$2" 20 "$3" | xargs -P "$4" -I{} bash -c 'twenty {}'
	exit
	;;
total)
	head -1 "$2"
	awk '
		/^# seed/ { split($0, name) }
		!/^#/ { r[$2]++; counted += NF > 2; for (i = 3; i <= NF; i++) sum[i] += $i }
		END {
			print "histories", r["passed"] + r["FAILED"] ", passed", r["passed"] + 0 ", failed", r["FAILED"] + 0
			print "the numbers below are of", counted + 0, "of them"
			for (i = 3; i + 1 in name; i++) print name[i + 1], sum[i]
		}' "$2"
	exit
	;;
*)
	exit 2
	;;
esac
mv "$tmp/out" "$here/$1.txt"
