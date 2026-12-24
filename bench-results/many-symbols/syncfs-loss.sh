#!/usr/bin/env bash
# syncfs-loss.sh PROGRAM (as root): runs syncfs-loss.go.txt, built as PROGRAM,
# on a small ext4 whose block bitmap is damaged, so that it finds no block for
# what was written. errors=continue is the default of mkfs.ext4.
set -eu
dir=$(mktemp -d) dev=
trap 'umount "$dir/mnt" 2>/dev/null || true; [ -z "$dev" ] || losetup -d "$dev"; rm -rf "$dir"' EXIT
mkdir "$dir/mnt"
truncate -s 60M "$dir/image"
mkfs.ext4 -q -b 4096 "$dir/image"
dev=$(losetup -f --show "$dir/image")
mount "$dev" "$dir/mnt"
echo old > "$dir/mnt/log"
umount "$dir/mnt"
block=$(dumpe2fs "$dev" 2>/dev/null | sed -n 's/.*Block bitmap at \([0-9]*\).*/\1/p' | head -1)
dd if=/dev/urandom of="$dev" bs=4096 seek="$block" count=1 conv=notrunc status=none
blockdev --flushbufs "$dev"
mount -o errors=continue,no_prefetch_block_bitmaps "$dev" "$dir/mnt"
uname -r
"$1" "$dir/mnt" "$(basename "$dev")"
