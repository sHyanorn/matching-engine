#!/usr/bin/env bash
# power-cut.sh (as root, on Linux): serves commands on a file system of its
# own, cuts it off from its disk, mounts it again and starts the engine on
# what is left, ROUNDS times. Each round prints how many answered commands
# are gone and how old the oldest was at the cut.
#
#   sudo ROUNDS=20 SYMBOLS=1000 RATE=20000 scripts/power-cut.sh
#
# A round fails if a record that counted as on disk is gone, or if the engine
# does not start. With SEGMENT=4096 the logs seal segments all the time, so
# that the cut falls on seals, snapshots and removals too:
#
#   sudo ROUNDS=40 SYMBOLS=20 RATE=0 AFTER=200 SEGMENT=4096 scripts/power-cut.sh
#
# RATE=0 sends as fast as answers allow, for about 3 s with 1,000 symbols, and
# AFTER=1000 cuts after 1 to 2 s in place of 2 to 3. FS=xfs takes XFS in place of ext4.
# WRITER=1 has dd rewrite a file of 3 GB there meanwhile, as fast as it can,
# which is more than the kernel leaves in 16 GB of memory without writing it.
# TEST is a test binary of internal/engine, by default built from here.
set -euo pipefail
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
rounds=${ROUNDS:-20} fs=${FS:-ext4} symbols=${SYMBOLS:-1000}
dir=$(mktemp -d) dev='' writer=''
cleanup() {
	[ -z "$writer" ] || kill "$writer" 2>/dev/null || true
	umount "$dir/mnt" 2>/dev/null || true
	[ -z "$dev" ] || losetup -d "$dev"
	rm -rf "$dir"
}
trap cleanup EXIT
mkdir "$dir/mnt"
test=${TEST:-$dir/test}
[ -n "${TEST:-}" ] || (cd "$repo" && go test -c -o "$test" ./internal/engine)
truncate -s 8G "$dir/disk"
dev=$(losetup -f --show --direct-io=on "$dir/disk")
if [ "$fs" = xfs ]; then mkfs.xfs -q "$dev"; else mkfs.ext4 -q -J size=1024 "$dev"; fi
common=(-test.timeout 5m -cut-mount "$dir/mnt" -cut-state "$dir/state" -cut-symbols "$symbols" -cut-segment "${SEGMENT:-0}")
for round in $(seq "$rounds"); do
	mount "$dev" "$dir/mnt"
	rm -rf "$dir/mnt/d" "$dir/mnt/other"
	if [ -n "${WRITER:-}" ]; then
		(while dd if=/dev/zero of="$dir/mnt/other" bs=1M count=3072 conv=notrunc status=none 2>/dev/null; do :; done) &
		writer=$!
		sleep 3
	fi
	"$test" -test.run '^TestPowerCut$' "${common[@]}" -cut-rate "${RATE:-20000}" -cut-after "$((${AFTER:-2000} + RANDOM % 1000))ms"
	if [ -n "$writer" ]; then
		wait "$writer" || true # dd ends at the cut
		writer=''
	fi
	umount "$dir/mnt"
	mount "$dev" "$dir/mnt"
	printf 'round %d, %s: ' "$round" "$fs"
	"$test" -test.run '^TestAfterPowerCut$' "${common[@]}"
	umount "$dir/mnt"
done
