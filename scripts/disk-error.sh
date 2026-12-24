#!/usr/bin/env bash
# disk-error.sh (as root, on Linux): serves orders on a disk that begins to
# fail its writes, with each log fsynced on its own and with shared rounds
# (D110), and ends the engine as a kill does. Then, each on a disk of its own:
#
#   - after a new mount every record that counted as on disk is there;
#   - a backup to another disk, and the same directory once there is room
#     again, without a new mount, hold every command that was answered with
#     events and no other (D121, D122), also after more orders and a new mount.
#
# The disk is a sparse file in a memory file system that is filled up, so
# writes to places not used before fail. mkfs writes the journal and the
# tables, so those still work. On the last disk it leaves the journal out, and
# ext4 turns read-only: no engine starts there, and only the backup is
# compared. XFS is taken too if mkfs.xfs is there.
set -euo pipefail
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
dir=$(mktemp -d) dev='' sectors=''
drop() { # the disk, if there is one
	umount "$dir/mnt" 2>/dev/null || true
	if [ -n "$dev" ]; then
		echo "$sectors" > "/sys/block/${dev#/dev/}/queue/max_sectors_kb"
		losetup -d "$dev"
		dev=''
	fi
	umount "$dir/mem" 2>/dev/null || true
	rm -rf "$dir/copy" "$dir/state"
}
trap 'drop; rm -rf "$dir"' EXIT
mkdir "$dir/mnt" "$dir/mem"
test=${TEST:-$dir/test}
[ -n "${TEST:-}" ] || (cd "$repo" && go test -c -o "$test" ./internal/engine)

fail() { # FS SYMBOLS SHARED: a new disk, and an engine on it when it fails
	mount -t tmpfs -o size=128M tmpfs "$dir/mem"
	truncate -s 1G "$dir/mem/disk"
	case $1 in
	xfs) mkfs.xfs -q -K "$dir/mem/disk" ;;
	ext4) UNIX_IO_NOZEROOUT=1 mkfs.ext4 -q -b 4096 -J size=4 -E lazy_itable_init=0,lazy_journal_init=0,nodiscard "$dir/mem/disk" ;;
	read-only) mkfs.ext4 -q -b 4096 -J size=32 -E lazy_itable_init=0,nodiscard "$dir/mem/disk" ;;
	esac
	dev=$(losetup -f --show "$dir/mem/disk")
	# A loop device reports a write that its file took in part as done, so
	# each write is one page. The device keeps the setting when it is free.
	sectors=$(cat "/sys/block/${dev#/dev/}/queue/max_sectors_kb")
	echo 4 > "/sys/block/${dev#/dev/}/queue/max_sectors_kb"
	mount "$dev" "$dir/mnt"
	flags=(-test.timeout 1m -bad-mount "$dir/mnt" -bad-state "$dir/state" -bad-symbols "$2" -bad-shared="$3")
	"$test" -test.run '^TestDiskError$' "${flags[@]}" -bad-fill "$dir/mem/fill"
}
start() { printf '%s: ' "$1" && "$test" -test.run '^TestStartAfterDiskError$' "${flags[@]}" "${@:2}"; }

for disk in 'ext4 20 false' 'ext4 20 true' 'xfs 101 true'; do
	read -r fs symbols shared <<< "$disk"
	if [ "$fs" = xfs ] && ! command -v mkfs.xfs > /dev/null; then
		echo 'no mkfs.xfs: XFS is left out'
		continue
	fi
	echo "== $fs, $symbols symbols, shared rounds $shared"
	fail "$fs" "$symbols" "$shared"
	umount "$dir/mnt"
	rm "$dir/mem/fill"
	mount "$dev" "$dir/mnt"
	"$test" -test.run '^TestAfterDiskError$' "${flags[@]}"
	drop

	fail "$fs" "$symbols" "$shared"
	start 'a start on a backup' -bad-copy "$dir/copy"
	rm "$dir/mem/fill"
	start 'a start with room again'
	umount "$dir/mnt"
	mount "$dev" "$dir/mnt"
	start 'a start after a new mount'
	drop
done

echo '== ext4 that turns read-only, 101 symbols, shared rounds true'
fail read-only 101 true
start 'a start on a backup' -bad-copy "$dir/copy"
