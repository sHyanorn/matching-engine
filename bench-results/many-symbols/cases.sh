#!/usr/bin/env bash
# cases.sh SET: prints the case lines of SET for run.sh. EXT4, NOJOURNAL and
# TMPFS name a directory on each kind of file system.
set -eu
: "${EXT4:?}" "${NOJOURNAL:?}" "${TMPFS:?}"
own="probe @" onelog="probe @ -probe-log shared" logs16="shards-16 @" both="shards-16 @ -probe-log shared"
# each LABEL DIR FLAGS VARIANT...: one line for each variant.
each() {
	local label=$1 dir=$2 flags=$3 v
	shift 3
	for v in "$@"; do echo "$label ${v/@/$dir} $flags"; done
}
case $1 in
saturated)
	for n in 1 10 100 1000 9950; do
		each ext4 "$EXT4" "-probe-symbols $n" "$own" "$onelog" "$logs16" "$both"
		each nojournal "$NOJOURNAL" "-probe-symbols $n" "$own"
		each tmpfs "$TMPFS" "-probe-symbols $n" "$own" "$both"
	done
	;;
others)
	for n in 1000 9950; do
		each ext4 "$EXT4" "-probe-symbols $n" "delay @" "delay @ -probe-places 4" "probe @ -test.cpu 32" "probe @ -probe-log syncfs" \
			"shards-1 @" "shards-4 @" "shards-64 @" "beat-4 @" "beat-16 @" "shards-4 @ -probe-log shared"
	done
	;;
every-batch)
	for n in 1 1000 9950; do each ext4 "$EXT4" "-probe-symbols $n -probe-sync -1ns -probe-cmds 262144" "$own" "$onelog" "$logs16" "$both"; done
	;;
paced)
	for n in 1 1000 9950; do each ext4 "$EXT4" "-probe-symbols $n -probe-rate 20000 -probe-cmds 200000" "$own" "$onelog" "$logs16" "$both"; done
	;;
zipf)
	each ext4 "$EXT4" "-probe-symbols 1000 -probe-zipf" "$own" "$logs16" "$both"
	each ext4 "$EXT4" "-probe-symbols 1000 -probe-zipf -probe-rate 20000 -probe-cmds 200000" "$own" "$logs16" "$both"
	;;
one-at-a-time)
	each ext4 "$EXT4" "-probe-symbols 1 -probe-window 1 -probe-cmds 262144" "$own" "$onelog" "$logs16" "$both"
	each tmpfs "$TMPFS" "-probe-symbols 1 -probe-window 1 -probe-cmds 262144" "$own" "$onelog" "$logs16" "$both"
	;;
*) echo "no set $1" >&2; exit 2 ;;
esac
