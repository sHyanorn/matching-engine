#!/bin/bash
# cut2.sh TESTBIN ROUNDS N SEG SHARED LABEL
set -uo pipefail
dir=$(mktemp -d -p ${TMPDIR:-/tmp}); mkdir $dir/mnt
truncate -s 4G $dir/disk
dev=$(losetup -f --show --direct-io=on $dir/disk)
trap 'umount $dir/mnt 2>/dev/null; losetup -d $dev; rm -rf $dir' EXIT
mkfs.ext4 -q -J size=256 $dev
export ZZMNT=$dir/mnt ZZSTATE=$dir/state ZZN=$3 ZZSEG=$4 ZZSHARED=$5
for r in $(seq $2); do
  mount $dev $dir/mnt; rm -rf $dir/mnt/d
  timeout 60 $1 -test.run '^TestZZCut$' | grep -v PASS
  umount $dir/mnt; mount $dev $dir/mnt
  printf '%s round %d: ' "$6" $r
  timeout 60 $1 -test.run '^TestZZAfter$'
  umount $dir/mnt
done
