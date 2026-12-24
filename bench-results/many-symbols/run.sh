#!/usr/bin/env bash
# run.sh BINDIR RAW CASES ROUNDS: runs each line of CASES, "label binary dir
# flags...", as a TestProbe process of its own, one after another, ROUNDS times
# over, and appends its line of JSON to RAW. A binary shards-N is shards with
# SHARDS=N.
set -u
bins=$1 raw=$2 cases=$3 rounds=$4
for round in $(seq "$rounds"); do
	while read -r label bin dir flags <&3; do
		[ -z "$label" ] && continue
		sync
		# shellcheck disable=SC2086 # flags are words
		got=$(SHARDS=${bin#*-} TMPDIR=$dir timeout 300 "$bins/${bin%-*}" -test.run '^TestProbe$' -test.timeout 280s -probe-label "$label" $flags 2>&1 3<&-)
		rc=$?
		out=$(grep -a '^PROBE ' <<< "$got" | cut -c7-)
		if [ -n "$out" ]; then
			echo "${out%\}},\"round\":$round,\"bin\":\"$bin\"}" >> "$raw"
		else
			echo "{\"label\":\"$label\",\"failed\":$rc,\"round\":$round,\"bin\":\"$bin\",\"flags\":\"$flags\"}" >> "$raw"
			printf '%s\n' "$got" | grep -av '^PROBE' | head -c 3000 >> "$raw.err"
		fi
	done 3< "$cases"
done
