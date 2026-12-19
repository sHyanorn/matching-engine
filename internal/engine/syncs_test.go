package engine

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// stallingFile holds every Sync until release is closed, and records how
// many run at once.
type stallingFile struct {
	f       *os.File
	running *atomic.Int64
	most    *atomic.Int64
	entered chan<- struct{}
	release <-chan struct{}
}

func (s *stallingFile) Write(p []byte) (int, error) { return s.f.Write(p) }
func (s *stallingFile) Close() error                { return s.f.Close() }

func (s *stallingFile) Sync() error {
	n := s.running.Add(1)
	for {
		m := s.most.Load()
		if n <= m || s.most.CompareAndSwap(m, n) {
			break
		}
	}
	s.entered <- struct{}{}
	<-s.release
	s.running.Add(-1)
	return s.f.Sync()
}

// TestSyncsSharePlaces blocks the fsyncs of 100 symbols and checks that
// no more than maxSyncs of them run at once: from the market goroutines
// with every batch fsynced, from the helpers at intervals, and on Close
// (D068).
func TestSyncsSharePlaces(t *testing.T) {
	const symbols = 100
	for _, c := range []struct {
		name     string
		interval time.Duration
		onClose  bool
	}{
		{"every batch", -1, false},
		{"interval", time.Millisecond, false},
		{"close", time.Hour, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			names := make([]string, symbols)
			for i := range names {
				names[i] = fmt.Sprintf("S%d", i)
			}
			e, err := New(Config{Symbols: names, DataDir: t.TempDir(), SyncInterval: c.interval})
			if err != nil {
				t.Fatal(err)
			}
			var running, most atomic.Int64
			entered := make(chan struct{}, 4*symbols)
			release := make(chan struct{})
			for _, m := range e.markets {
				f := &stallingFile{f: m.log.file.(*os.File), running: &running, most: &most, entered: entered, release: release}
				m.log.file, m.log.hfile = f, f
			}
			var wg sync.WaitGroup
			for _, s := range names {
				wg.Go(func() {
					if _, err := e.PlaceOrder(context.Background(), limitOrder(s, book.Buy, 100, 1)); err != nil {
						t.Errorf("%s: %v", s, err)
					}
				})
			}
			if c.onClose {
				wg.Wait() // with an interval of an hour, no fsync has run
				wg.Go(func() {
					if err := e.Close(); err != nil {
						t.Errorf("Close: %v", err)
					}
				})
			}
			for range maxSyncs {
				<-entered
			}
			time.Sleep(50 * time.Millisecond) // time for any fsync beyond the bound to start
			if n := running.Load(); n != maxSyncs {
				t.Errorf("%d fsyncs running while all are blocked, want %d", n, maxSyncs)
			}
			close(release)
			for range symbols - maxSyncs {
				<-entered
			}
			wg.Wait()
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			if n := most.Load(); n != maxSyncs {
				t.Errorf("at most %d fsyncs ran at once, want %d", n, maxSyncs)
			}
		})
	}
}

// TestIdleLogHasNoTimer checks that a log sets its timer only while it has
// writes to fsync or the helper's fsyncs to check, so an idle symbol does
// not wake up (D068).
func TestIdleLogHasNoTimer(t *testing.T) {
	dir := t.TempDir()
	if err := createLog(segPath(dir, "A", 1), appendSegHeader(nil, "A", 0, layout16, 1)); err != nil {
		t.Fatal(err)
	}
	cfg := Config{SyncInterval: time.Hour, SegmentSize: 1 << 20, Logger: slog.New(slog.DiscardHandler)}
	l, _, err := openLog(dir, "A", 0, layout16, 0, []uint64{1}, false, cfg, make(chan struct{}, 1), func(logRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	l.start()
	if l.due() != nil {
		t.Fatal("a log with nothing written has a timer set")
	}
	rec := appendRecord(nil, logRecord{cmd: book.Command{Kind: book.CommandCancel, OrderID: 1}})
	if n, err := l.write(rec, []int{len(rec)}); n != 1 || err != nil {
		t.Fatalf("write = %d, %v", n, err)
	}
	if l.due() == nil {
		t.Fatal("a log with an unsynced write has no timer set")
	}
	l.interval = time.Millisecond // let the next ones fire soon
	l.timer.Reset(time.Millisecond)
	for ticks := 0; l.due() != nil; ticks++ {
		if ticks == 1000 {
			t.Fatal("the timer is still set after 1000 ticks with nothing written")
		}
		<-l.due()
		l.tick()
	}
	if l.dirty || l.done.Load() != l.asked {
		t.Fatalf("timer stopped with dirty %v, %d of %d fsyncs done", l.dirty, l.done.Load(), l.asked)
	}
	if err := l.close(); err != nil {
		t.Fatal(err)
	}
}

// TestCreateLogsLeavesExistingOnes checks that New's parallel creation
// makes a log and a first segment, each holding its header, for every
// symbol that has neither, and leaves the others as they are.
func TestCreateLogsLeavesExistingOnes(t *testing.T) {
	dir := t.TempDir()
	symbols := make([]string, 100)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%d", i)
	}
	kept := map[string][]byte{}
	for i := 0; i < len(symbols); i += 10 {
		kept[logPath(dir, symbols[i])] = appendHeader(nil, symbols[i], i, layout16)
		kept[segPath(dir, symbols[i], 1)] = appendRecord(appendSegHeader(nil, symbols[i], i, layout16, 1), logRecord{cmd: book.Command{Kind: book.CommandCancel, OrderID: 1}})
	}
	for path, b := range kept {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prepare := func() []string {
		t.Helper()
		files, err := scanDir(dir, symbols)
		if err != nil {
			t.Fatal(err)
		}
		created, _, err := prepareLogs(dir, symbols, layout16, files, slog.New(slog.DiscardHandler), nil)
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	if created := prepare(); len(created) != 180 {
		t.Fatalf("%d files created, want 180", len(created))
	}
	for i, s := range symbols {
		for path, want := range map[string][]byte{logPath(dir, s): appendHeader(nil, s, i, layout16), segPath(dir, s, 1): appendSegHeader(nil, s, i, layout16, 1)} {
			if k, ok := kept[path]; ok {
				want = k
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s holds %x, %v; want %x", path, got, err, want)
			}
		}
	}
	if again := prepare(); len(again) != 0 {
		t.Errorf("a second start created %d files, want none", len(again))
	}
}
