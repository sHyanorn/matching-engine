package engine

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSameContents gives the comparison of a start two contents, read four
// bytes at a time, as a disk that lost a write leaves them.
func TestSameContents(t *testing.T) {
	const memory = "abcdefghij"
	holding := func(s string) func([]byte, int64) (int, error) { return strings.NewReader(s).ReadAt }
	failing := func(at int64, err error) func([]byte, int64) (int, error) {
		return func(b []byte, off int64) (int, error) {
			if off >= at {
				return 0, err
			}
			return strings.NewReader(memory).ReadAt(b, off)
		}
	}
	atEOF := func(read func([]byte, int64) (int, error)) func([]byte, int64) (int, error) {
		return func(b []byte, off int64) (int, error) { // pread has no error at the end
			n, err := read(b, off)
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return n, err
		}
	}
	for _, tc := range []struct {
		name         string
		memory, disk func([]byte, int64) (int, error)
		same         bool
		err          error
	}{
		{"the same", holding(memory), atEOF(holding(memory)), true, nil},
		{"the same, in whole chunks", holding(memory[:8]), atEOF(holding(memory[:8])), true, nil},
		{"both empty", holding(""), atEOF(holding("")), true, nil},
		{"the first page lost", holding(memory), atEOF(holding("\x00\x00\x00\x00efghij")), false, nil},
		{"the end lost", holding(memory), atEOF(holding("abcdefgh\x00\x00")), false, nil},
		{"the disk ends early", holding(memory), atEOF(holding(memory[:9])), false, nil},
		{"the disk ends early, in whole chunks", holding(memory[:8]), atEOF(holding(memory[:4])), false, nil},
		{"the disk ends at once", holding(memory), atEOF(holding("")), false, nil},
		{"the disk fails", holding(memory), failing(4, errInjected), false, nil},
		{"the disk cannot be read alone", holding(memory), failing(0, errors.ErrUnsupported), false, errors.ErrUnsupported},
		{"memory cannot be read", failing(4, errInjected), holding(memory), false, errInjected},
	} {
		same, err := sameContents(make([]byte, 8), tc.memory, tc.disk)
		if same != tc.same || !errors.Is(err, tc.err) {
			t.Errorf("%s: %v, %v; want %v, %v", tc.name, same, err, tc.same, tc.err)
		}
	}
}

// TestOnDisk compares files longer than a chunk with what is on the disk
// under their names: first themselves, then another file that has taken the
// name, whose last byte differs.
func TestOnDisk(t *testing.T) {
	dir := t.TempDir()
	path, other := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	b := make([]byte, diskChunk+5000)
	b[len(b)-1] = 1
	if err := errors.Join(writeFileSync(path, b), writeFileSync(other, b[:len(b)-1])); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() // only read from
	same, err := onDisk(f)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("the file system of the test has no reads past memory")
	}
	if !same || err != nil {
		t.Errorf("a file that is on the disk: %v, %v; want true", same, err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if same, err := onDisk(f); same || err != nil {
		t.Errorf("a file whose end the disk lacks: %v, %v; want false", same, err)
	}
}
