package engine

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// syncFileRange is the system call; tests replace it.
var syncFileRange = unix.SyncFileRange

// startWrites has the system start to write what f holds, without waiting
// for it. A system that refuses the call leaves the work to the fsync. A
// signal can interrupt the call, which is then made again.
func startWrites(f logFile) error {
	file, ok := f.(interface {
		Fd() uintptr
		Name() string
	})
	if !ok {
		return nil
	}
	err := error(unix.EINTR)
	for errors.Is(err, unix.EINTR) {
		err = syncFileRange(int(file.Fd()), 0, 0, unix.SYNC_FILE_RANGE_WRITE)
	}
	if err == nil || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		return nil
	}
	return &os.PathError{Op: "sync_file_range", Path: file.Name(), Err: err}
}
