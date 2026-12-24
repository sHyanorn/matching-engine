#!/bin/bash
# faildisk.sh TESTBIN SYMBOLS ext4|xfs: as root. The disk fails under the engine,
# which is killed; then a backup to another disk, a start on the copy, room again,
# a start, and a start after a new mount. Leaves its empty directories behind.
set -uo pipefail
dir=$(mktemp -d); dev=''
trap 'umount "$dir/mnt" 2>/dev/null; [ -z "$dev" ] || losetup -d "$dev"; umount "$dir/mem" 2>/dev/null' EXIT
mkdir "$dir/mnt" "$dir/mem" "$dir/other"
case $3 in ext4) size=64M;; xfs) size=96M;; *) exit 2;; esac
mount -t tmpfs -o size=$size tmpfs "$dir/mem"
truncate -s 1G "$dir/mem/disk"
case $3 in
ext4) mkfs.ext4 -q -b 4096 -J size=4 -E lazy_itable_init=0,nodiscard "$dir/mem/disk";;
xfs) mkfs.xfs -q -K "$dir/mem/disk";;
esac
dev=$(losetup -f --show "$dir/mem/disk")
mount "$dev" "$dir/mnt"
[ $3 != ext4 ] || for _ in $(seq 600); do dd if=/dev/zero of="$dir/mnt/warm" bs=64 count=1 conv=fsync status=none; done
export FD_MNT=$dir/mnt FD_FILL=$dir/mem/fill FD_STATE=$dir/state FD_SYMBOLS=$2
timeout 60 "$1" -test.run '^TestFailDiskServe$'
printf 'copy: '; FD_COPY=$dir/other/c timeout 60 "$1" -test.run '^TestFailDiskStart$'
truncate -s 0 "$dir/mem/fill"
printf 'start: '; timeout 60 "$1" -test.run '^TestFailDiskStart$'
umount "$dir/mnt"; mount "$dev" "$dir/mnt"
printf 'after a new mount: '; timeout 60 "$1" -test.run '^TestFailDiskStart$'
