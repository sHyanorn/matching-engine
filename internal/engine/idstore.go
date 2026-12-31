package engine

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// The order-ID counter is reserved in blocks recorded in <DataDir>/ids
// before any ID of a block is issued (D021). A machine crash can drop the
// last unsynced log records, and with them the highest IDs the logs show,
// but never the reservation, so no ID handed out before a crash is issued
// again after it. A restart skips the rest of the current block.

const idBlock = 1 << 16 // counter values reserved at a time

// backupIDs is how many counter values a backup leaves to the engine that
// goes on after it: a start from the copy gives out those above them, so that
// no ID names two orders (D153). They last for 4,294,967,296 orders, 59 hours
// at 20,000 a second. 31 restores one after the other, each of a backup of
// the engine restored before, keep IDs below 2^53 with 16 bits for the symbol
// (see ids.go).
const backupIDs = 1 << 32

// idStore persists the highest reserved counter value.
type idStore struct {
	path string
}

// load returns the reserved high-water mark, or 0 if none was recorded.
func (s idStore) load() (uint64, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return s.parse(data)
}

// parse returns the high-water mark in data, what the file at s.path holds.
func (s idStore) parse(data []byte) (uint64, error) {
	if len(data) != 12 {
		return 0, fmt.Errorf("%w: ids file %s is %d bytes, want 12", ErrCorruptLog, s.path, len(data))
	}
	if sum, stored := crc32.Checksum(data[:8], castagnoli), binary.LittleEndian.Uint32(data[8:]); sum != stored {
		return 0, fmt.Errorf("%w: ids file %s has checksum %08x, computed %08x", ErrCorruptLog, s.path, stored, sum)
	}
	return binary.LittleEndian.Uint64(data), nil
}

// store durably records high as the reserved high-water mark: written to a
// temporary file, synced, renamed into place, and the directory synced.
func (s idStore) store(high uint64) error {
	data := binary.LittleEndian.AppendUint64(nil, high)
	data = binary.LittleEndian.AppendUint32(data, crc32.Checksum(data, castagnoli))
	return replaceFile(s.path, data)
}

// replaceFile durably gives the file at path the contents data.
func replaceFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := writeFileSync(tmp, data); err != nil {
		return err
	}
	if err := patiently(100*time.Millisecond, func() error { return os.Rename(tmp, path) }); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// patiently calls do. Windows refuses to replace a file that somebody has
// open, and to open one that is being removed, where other systems say that it
// does not exist. Between an engine and a backup of its directory both last a
// moment, so there patiently calls do again, for about as long as patience
// (D158).
func patiently(patience time.Duration, do func() error) error {
	err := do()
	for wait := time.Millisecond; err != nil && !errors.Is(err, fs.ErrNotExist) && runtime.GOOS == "windows" && wait < patience; wait *= 2 {
		time.Sleep(wait)
		err = do()
	}
	return err
}
