package engine

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// withHolds has starts find that the disk holds what the system has of a
// file in memory as held says, until the test ends.
func withHolds(t *testing.T, held func(*os.File) (bool, error)) {
	t.Cleanup(func() { holds = onDisk })
	holds = held
}

// withFlush has starts fsync the files of the log with f until the test ends.
func withFlush(t *testing.T, f func(*os.File) error) {
	t.Cleanup(func() { flush = (*os.File).Sync })
	flush = f
}

// killed returns the configuration of an engine that a kill ended after
// orders for A, with one sealed segment, a next segment in use and no
// snapshot, and the depth it showed.
func killed(t *testing.T) (Config, Depth) {
	t.Helper()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	FailSnapshots(e)
	l := e.markets[0].log
	h := &heldSyncs{File: l.file.(*os.File), release: make(chan struct{})}
	l.file, l.hfile = h, h
	for n := 0; n < 35; n++ {
		if n == 15 {
			waitFor(t, "the next segment", func() bool { return l.next.Load() == nextReady })
			h.hold.Store(true) // the seal is not finished
		}
		if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, book.Price(100+n), 1)); err != nil {
			t.Fatal(err)
		}
	}
	live, err := e.Depth(context.Background(), "A", 100)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DataDir = copyDir(t, cfg.DataDir)
	close(h.release)
	mustClose(t, e)
	return cfg, live
}

// statNow returns what os.SameFile needs of the file at path as it is now.
// Windows would look at the path only once SameFile is called.
func statNow(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	os.SameFile(info, info)
	return info
}

// TestStartWritesLostRecordsAgain: a start that finds that the disk lacks
// what the system still has of the log in memory writes it to new files,
// says so, and has every order (D121).
func TestStartWritesLostRecordsAgain(t *testing.T) {
	cfg, live := killed(t)
	path := segPath(cfg.DataDir, "A", 1)
	before := statNow(t, path)
	var mu sync.Mutex
	var fsynced, checked []string
	withFlush(t, func(f *os.File) error {
		mu.Lock()
		defer mu.Unlock()
		fsynced = append(fsynced, f.Name())
		return f.Sync()
	})
	withHolds(t, func(f *os.File) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(fsynced, f.Name()) {
			t.Errorf("%s is compared before its fsync", f.Name())
		}
		checked = append(checked, f.Name())
		return f.Name() != path, nil
	})
	var st steps
	cfg.trace = st.trace
	warns := startupLogs(t, cfg, slog.LevelWarn)
	cfg.trace = nil
	if len(warns) != 1 || warns[0]["path"] != path {
		t.Errorf("warnings %v, want one of the segment written again", warns)
	}
	// Its name is durable before anything else is done.
	want := []string{"create " + segPath("", "A", 1), "syncdir " + filepath.Base(cfg.DataDir)}
	if got := st.take(); len(got) < 2 || !slices.Equal(got[:2], want) {
		t.Errorf("steps %v, want them to begin with %v", got, want)
	}
	if slices.Sort(checked); !slices.Equal(checked, []string{path, nextPath(cfg.DataDir, "A")}) {
		t.Errorf("compared %v with the disk, want the segment and the next one", checked)
	}
	if after, err := os.Stat(path); err != nil || os.SameFile(before, after) {
		t.Errorf("the segment is the same file as before, %v; want a new one", err)
	}
	holds = onDisk
	sameDepth(t, cfg, live)
}

// TestStartKeepsWhatItCannotWriteAgain: if the disk lacks records and the
// copy in memory is damaged, the start is refused and changes nothing.
func TestStartKeepsWhatItCannotWriteAgain(t *testing.T) {
	cfg, _ := killed(t)
	path := segPath(cfg.DataDir, "A", 1)
	b, err := os.ReadFile(path)
	if err == nil {
		b[len(b)/2] ^= 0xff
		err = os.WriteFile(path, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	before := statNow(t, path)
	next := dirContents(t, cfg.DataDir)["A.next"]
	withHolds(t, func(*os.File) (bool, error) { return false, nil })
	if _, err := New(cfg); !errors.Is(err, ErrCorruptLog) || !strings.Contains(err.Error(), path) {
		t.Errorf("New: %v, want the damage to %s", err, path)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) || dirContents(t, cfg.DataDir)["A.next"] != next {
		t.Errorf("the refused start changed the log: %v", err)
	}
}

// TestStartNeedsWhatItReadsOnDisk: a start is refused and keeps the file if
// the fsync of a file of the log fails, or the comparison with the disk, or
// writing again what the disk lacks. The next start has every order.
func TestStartNeedsWhatItReadsOnDisk(t *testing.T) {
	cfg, live := killed(t)
	path := segPath(cfg.DataDir, "A", 1)
	before := statNow(t, path)
	for name, set := range map[string]func(t *testing.T){
		"fsync": func(t *testing.T) { withFlush(t, func(*os.File) error { return errInjected }) },
		"comparison": func(t *testing.T) {
			withHolds(t, func(*os.File) (bool, error) { return false, errInjected })
		},
		"writing again": func(t *testing.T) {
			withHolds(t, func(f *os.File) (bool, error) { return false, os.Mkdir(f.Name()+".tmp", 0o755) }) // in the way of the new file
		},
	} {
		t.Run(name, func(t *testing.T) {
			set(t)
			if e, err := New(cfg); err == nil {
				mustClose(t, e)
				t.Error("the engine started")
			}
			if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
				t.Errorf("the segment is not the file it was: %v", err)
			}
		})
	}
	sameDepth(t, cfg, live)
}

// TestOneFileWrittenAgainAtATime: a file written again is whole in memory
// meanwhile, so a start with many of them takes one after the other.
func TestOneFileWrittenAgainAtATime(t *testing.T) {
	cfg, live := killed(t)
	var writing, most atomic.Int32
	cfg.trace = func(op, _ string) {
		if op == "create" { // the segment, and the next one
			most.Store(max(most.Load(), writing.Add(1)))
			time.Sleep(50 * time.Millisecond)
			writing.Add(-1)
		}
	}
	withHolds(t, func(*os.File) (bool, error) { return false, nil })
	sameDepth(t, cfg, live)
	if n := most.Load(); n != 1 {
		t.Errorf("%d files written again at once, want 1", n)
	}
}

// TestStartComparesWhatItReplays: with a snapshot a start compares the
// segments after it and no others.
func TestStartComparesWhatItReplays(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true}
	keepSegments(&cfg)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newTraffic("A", 0, layout16, 11).send(e, 100); err != nil {
		t.Fatal(err)
	}
	waitSnapshots(t, e)
	mustClose(t, e)
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	segs, snaps := files[0].segs, files[0].snaps
	if len(segs) < 2 || len(snaps) == 0 {
		t.Fatalf("segments %v and snapshots %v, want some covered", segs, snaps)
	}
	var compared []string
	withHolds(t, func(f *os.File) (bool, error) {
		compared = append(compared, f.Name()) // one file, so one goroutine
		return true, nil
	})
	startupLogs(t, cfg, slog.LevelWarn)
	if want := []string{segPath(cfg.DataDir, "A", snaps[len(snaps)-1]+1)}; !slices.Equal(compared, want) {
		t.Errorf("compared %v, want %v", compared, want)
	}
}

// TestStartSaysItCannotCompare: where the file system reads only through
// memory, a start says once that a failed disk goes unnoticed.
func TestStartSaysItCannotCompare(t *testing.T) {
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir()}
	startupLogs(t, cfg, slog.LevelWarn)
	withHolds(t, func(*os.File) (bool, error) { return false, errors.ErrUnsupported })
	if warns := startupLogs(t, cfg, slog.LevelWarn); len(warns) != 1 || warns[0]["files"] != 2.0 || !strings.Contains(warns[0]["msg"].(string), "engine backup") {
		t.Errorf("warnings %v, want one for the two files that says what to do", warns)
	}
}

// TestUnreadNextSegmentStays: a next segment that cannot be read, here a
// directory, may hold answered commands and is not removed (D120).
func TestUnreadNextSegmentStays(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir()}
	startupLogs(t, cfg, slog.LevelWarn)
	next := nextPath(cfg.DataDir, "A")
	if err := os.Mkdir(next, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	var unread *fs.PathError
	_, _, err := openLog(cfg.DataDir, "A", 0, layout16, 0, []uint64{1}, true, cfg, make(chan struct{}, 1), func(logRecord) error { return nil })
	if !errors.As(err, &unread) {
		t.Errorf("openLog: %v, want the failed read", err)
	}
	if _, err := os.Stat(next); err != nil {
		t.Errorf("the next segment is gone: %v", err)
	}
}

// TestDroppedNextSegmentIsWarned: a next segment whose records follow some
// that are missing is dropped with a warning, an empty one without.
func TestDroppedNextSegmentIsWarned(t *testing.T) {
	cfg, _ := killed(t)
	path := segPath(cfg.DataDir, "A", 1)
	info, err := os.Stat(path)
	if err == nil {
		err = os.Truncate(path, info.Size()-recordSize)
	}
	if err != nil {
		t.Fatal(err)
	}
	if warns := startupLogs(t, cfg, slog.LevelWarn); len(warns) != 1 || !strings.Contains(warns[0]["msg"].(string), "follow some missing") {
		t.Errorf("warnings %v, want one of the next segment dropped", warns)
	}
	if err := os.WriteFile(nextPath(cfg.DataDir, "A"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if warns := startupLogs(t, cfg, slog.LevelWarn); len(warns) != 0 {
		t.Errorf("warnings %v for an empty next segment, want none", warns)
	}
}
