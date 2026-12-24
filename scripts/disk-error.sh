#!/usr/bin/env bash
# disk-error.sh (as root, on Linux): serves orders on a disk that begins to
# fail its writes, with few symbols and with many (D110), and checks that no
# record that counted as on disk is missing there. The disk is a sparse file
# in a memory file system that is filled up, so writes to places not used
# before end in an I/O error, while the journal, which was, still works.
set -euo pipefail
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
dir=$(mktemp -d) dev=''
cleanup() {
	umount "$dir/mnt" 2>/dev/null || true
	[ -z "$dev" ] || losetup -d "$dev"
	umount "$dir/mem" 2>/dev/null || true
	rm -rf "$dir"
}
trap cleanup EXIT
mkdir "$dir/mnt" "$dir/mem"
test=${TEST:-$dir/test}
[ -n "${TEST:-}" ] || (cd "$repo" && go test -c -o "$test" ./internal/engine)
for symbols in 3 101; do
	mount -t tmpfs -o size=64M tmpfs "$dir/mem"
	truncate -s 1G "$dir/mem/disk"
	mkfs.ext4 -q -b 4096 -J size=4 -E lazy_itable_init=0,nodiscard "$dir/mem/disk"
	dev=$(losetup -f --show "$dir/mem/disk")
	mount "$dev" "$dir/mnt"
	for _ in $(seq 600); do dd if=/dev/zero of="$dir/mnt/warm" bs=64 count=1 conv=fsync status=none; done # once around the journal
	common=(-test.timeout 2m -bad-mount "$dir/mnt" -bad-state "$dir/state" -bad-symbols "$symbols")
	"$test" -test.run '^TestDiskError$' "${common[@]}" -bad-fill "$dir/mem/fill"
	umount "$dir/mnt"
	rm "$dir/mem/fill"
	mount "$dev" "$dir/mnt"
	"$test" -test.run '^TestAfterDiskError$' "${common[@]}"
	umount "$dir/mnt"
	losetup -d "$dev"
	dev=''
	umount "$dir/mem"
done
