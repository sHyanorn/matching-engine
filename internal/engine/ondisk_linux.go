package engine

import (
	"bytes"
	"errors"
	"io"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// diskChunk is how many bytes onDisk compares at a time.
const diskChunk = 1 << 20

// diskBuffers holds buffers of two chunks for onDisk, aligned to a page, as
// a read past the system's memory needs it.
var diskBuffers = sync.Pool{New: func() any {
	const page = 1 << 16 // the largest there is
	b := make([]byte, 2*diskChunk+page)
	start := -uintptr(unsafe.Pointer(&b[0])) % page
	b = b[start : start+2*diskChunk]
	return &b
}}

// onDisk reports whether the disk holds what the system gives as the
// contents of f, which has been fsynced. It reads the disk past the system's
// memory, and fails with ErrUnsupported if the file system cannot.
func onDisk(f *os.File) (bool, error) {
	disk, err := os.OpenFile(f.Name(), os.O_RDONLY|unix.O_DIRECT, 0)
	if errors.Is(err, unix.EINVAL) {
		return false, errors.ErrUnsupported
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = disk.Close() }() // only read from
	// ext4 with data=journal opens the file and answers from memory. Linux
	// 6.1 and later tell.
	var info unix.Statx_t
	err = unix.Statx(int(disk.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_DIOALIGN, &info)
	if err == nil && info.Mask&unix.STATX_DIOALIGN != 0 && info.Dio_offset_align == 0 {
		return false, errors.ErrUnsupported
	}
	buf := diskBuffers.Get().(*[]byte)
	defer diskBuffers.Put(buf)
	return sameContents(*buf, f.ReadAt, func(b []byte, off int64) (int, error) {
		n, err := unix.Pread(int(disk.Fd()), b, off)
		if errors.Is(err, unix.EINVAL) {
			err = errors.ErrUnsupported
		}
		return n, err
	})
}

// sameContents reports whether disk gives what memory gives, each read from
// its start to its end into a half of buf at a time. A disk that cannot be
// read does not, unless it fails with ErrUnsupported.
func sameContents(buf []byte, memory, disk func(b []byte, off int64) (int, error)) (bool, error) {
	want, got := buf[:len(buf)/2], buf[len(buf)/2:]
	for off := int64(0); ; off += int64(len(want)) {
		n, err := memory(want, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		m, err := disk(got, off)
		if errors.Is(err, errors.ErrUnsupported) {
			return false, err
		}
		if err != nil || !bytes.Equal(want[:n], got[:m]) {
			return false, nil
		}
		if n < len(want) {
			return true, nil
		}
	}
}
