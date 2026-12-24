#!/bin/bash
# again.sh TESTBIN SHARED; leaves its empty directories behind
set -euo pipefail
dir=$(mktemp -d); dev=''
trap 'umount "$dir/mnt" 2>/dev/null || true; [ -z "$dev" ] || losetup -d "$dev"; umount "$dir/mem" 2>/dev/null || true' EXIT
mkdir "$dir/mnt" "$dir/mem"
mount -t tmpfs -o size=64M tmpfs "$dir/mem"
truncate -s 1G "$dir/mem/disk"
mkfs.ext4 -q -b 4096 -J size=4 -E lazy_itable_init=0,nodiscard "$dir/mem/disk"
dev=$(losetup -f --show "$dir/mem/disk")
mount "$dev" "$dir/mnt"
for _ in $(seq 600); do dd if=/dev/zero of="$dir/mnt/warm" bs=64 count=1 conv=fsync status=none; done
export ZZMNT=$dir/mnt ZZFILL=$dir/mem/fill ZZSHARED=$2
timeout 60 "$1" -test.run '^TestZZAgain1$'
umount "$dir/mnt"; mount "$dev" "$dir/mnt"
timeout 60 "$1" -test.run '^TestZZAgain2$'
