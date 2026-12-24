package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sHyanorn/matching-engine/book"
)

// noWriteAhead is a segment of which the system cannot start the writes,
// while its fsync succeeds.
type noWriteAhead struct{ *os.File }

func (noWriteAhead) Fd() uintptr { return 1 << 30 }

// TestFailedWriteAheadStopsTheLog: ext4 can tell a write for which it finds
// no block to the call that starts it, and not again at the fsync. So such
// a failure stops the log, and its records never count as on disk. The
// other log of the round goes on.
func TestFailedWriteAheadStopsTheLog(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SyncInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if e.rounds == nil {
		mustClose(t, e)
		t.Skip("a log alone in its rounds is not written ahead")
	}
	a, b := e.markets[0].log, e.markets[1].log
	f := noWriteAhead{a.file.(*os.File)}
	a.file, a.hfile = f, f
	for _, s := range []string{"A", "B"} { // both in the first round
		if _, err := e.PlaceOrder(ctx, limitOrder(s, book.Buy, 100, 1)); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the record of B", func() bool { return b.synced.has(1) })
	waitFor(t, "the failure of A", func() bool { return e.LogErr("A") != nil })
	if err := e.LogErr("A"); !errors.Is(err, unix.EBADF) || !strings.Contains(err.Error(), "sync_file_range "+f.Name()) {
		t.Errorf("LogErr(A) = %v, want the call that failed and its file", err)
	}
	if err := e.Close(); !errors.Is(err, ErrLogFailed) {
		t.Errorf("Close = %v, want ErrLogFailed", err)
	}
	if a.synced.has(1) {
		t.Error("the record of A counts as on disk")
	}
	if err := e.LogErr("B"); err != nil {
		t.Errorf("LogErr(B) = %v", err)
	}
}

// TestInterruptedWriteAhead: a signal that interrupts the call is no failure
// of the disk, and the call is made again.
func TestInterruptedWriteAhead(t *testing.T) {
	defer func() { syncFileRange = unix.SyncFileRange }()
	calls := 0
	syncFileRange = func(fd int, off, n int64, flags int) error {
		if calls++; calls < 3 {
			return unix.EINTR
		}
		return unix.SyncFileRange(fd, off, n, flags)
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := startWrites(f); err != nil || calls != 3 {
		t.Errorf("startWrites = %v after %d calls, want the third to succeed", err, calls)
	}
}
