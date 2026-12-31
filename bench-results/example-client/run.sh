#!/usr/bin/env bash
# Repeats the results of this directory (D155).
#   run.sh faults SEEDS           each diff of faults/ against both tests, on
#                                 the seeds 1 to SEEDS, to faults.txt
#   run.sh histories N PROCESSES  random histories, N seeds in each process,
#                                 to histories.txt
set -euo pipefail
cd "$(dirname "$0")"
here=$PWD root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# count PATTERN FILE...: the lines that match
count() { cat "${@:2}" | grep -c -- "$1" || true; }

case $1 in
faults)
	for diff in faults/*.diff; do
		name=$(basename "$diff" .diff)
		mkdir "$tmp/$name"
		git -C "$root" archive HEAD | tar -x -C "$tmp/$name"
		patch -s "$tmp/$name/docs/API.md" "$diff"
		(cd "$tmp/$name" && go test ./cmd/engine -run 'TestExampleClient$|TestExampleClientReadsTrades' -count=1 -v > "$tmp/$name.steps" 2>&1) || true
		(cd "$tmp/$name" && go test ./cmd/engine -run TestExampleClientHistories -count=1 -v -args -client-histories="$2" > "$tmp/$name.histories" 2>&1) || true
		echo "$name: failed $(grep -o -- '--- FAIL: [^ ]*' "$tmp/$name.steps" | cut -c11- | tail -1 | grep . || echo no test by steps)," \
			"histories $(count '    --- PASS' "$tmp/$name.histories") passed $(count '    --- FAIL' "$tmp/$name.histories") failed"
		grep -h -m1 'client says\|does not say\|position is' "$tmp/$name.steps" "$tmp/$name.histories" | sed 's/^ *[a-z_.0-9]*go:[0-9]*:/ /' || true
	done | tee "$tmp/out"
	;;
histories)
	(cd "$root" && go test -c -o "$tmp/engine.test" ./cmd/engine)
	cd "$root/cmd/engine"
	for ((p = 0; p < $3; p++)); do
		"$tmp/engine.test" -test.run TestExampleClientHistories -test.v -client-histories="$2" -client-seed=$((1 + p * $2)) > "$tmp/$p" 2>&1 &
	done
	wait || true
	{
		echo "commit $(git rev-parse --short HEAD), $(date -u +%F), $(nproc) CPUs, $3 processes"
		echo "histories passed $(count '    --- PASS' "$tmp"/?), failed $(count '    --- FAIL' "$tmp"/?)"
		grep -h 'compared 8 times' "$tmp"/? | tr ':,;[]' '     ' | awk '
			{ for (i = 1; i < NF; i++) {
				if ($i ~ /^[0-9]+$/ && $(i + 1) ~ /^(trades|sides|subscriptions|resets|rows)$/) n[$(i + 1)] += $i
				if ($i ~ /^(backup|killed|cut|restored)$/ && $(i + 1) ~ /^[0-9]+$/) n[($i == "killed" || $i == "cut" ? $(i - 1) " " : "") $i] += $(i + 1) } }
			END { for (k in n) print k, n[k] }' | sort
	} | tee "$tmp/out"
	;;
*)
	exit 2
	;;
esac
mv "$tmp/out" "$here/$1.txt"
