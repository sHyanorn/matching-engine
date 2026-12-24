package engine

import (
	"errors"

	"golang.org/x/sys/unix"
)

// startWrites has the system start to write what f holds, without waiting
// for it. A system that refuses the call leaves the work to the fsync.
func startWrites(f logFile) error {
	fd, ok := f.(interface{ Fd() uintptr })
	if !ok {
		return nil
	}
	err := unix.SyncFileRange(int(fd.Fd()), 0, 0, unix.SYNC_FILE_RANGE_WRITE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		return nil
	}
	return err
}
