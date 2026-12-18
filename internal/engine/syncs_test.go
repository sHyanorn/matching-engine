package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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
				m.log.file = &stallingFile{f: m.log.file.(*os.File), running: &running, most: &most, entered: entered, release: release}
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
	path := filepath.Join(t.TempDir(), "A.log")
	if err := createLog(path, "A", 0, layout16); err != nil {
		t.Fatal(err)
	}
	l, err := openLog(path, "A", 0, layout16, Config{SyncInterval: time.Hour, Logger: slog.New(slog.DiscardHandler)}, make(chan struct{}, 1), func(logRecord) error { return nil })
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
// makes a log with a header for each missing symbol and leaves the others
// as they are.
func TestCreateLogsLeavesExistingOnes(t *testing.T) {
	dir := t.TempDir()
	symbols := make([]string, 100)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%d", i)
	}
	for i := 0; i < len(symbols); i += 10 {
		if err := os.WriteFile(logPath(dir, symbols[i]), []byte("kept"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	created, err := createLogs(dir, symbols, layout16)
	if err != nil || len(created) != 90 {
		t.Fatalf("createLogs: %d created, %v; want 90", len(created), err)
	}
	for i, s := range symbols {
		f, err := os.Open(logPath(dir, s))
		if err != nil {
			t.Fatal(err)
		}
		if i%10 == 0 {
			b := make([]byte, 16)
			n, _ := f.Read(b)
			if string(b[:n]) != "kept" {
				t.Errorf("%s: existing log now holds %q", s, b[:n])
			}
		} else if _, _, err := readHeader(f, s, i); err != nil {
			t.Errorf("%s: %v", s, err)
		}
		_ = f.Close()
	}
	if again, err := createLogs(dir, symbols, layout16); err != nil || len(again) != 0 {
		t.Errorf("second createLogs: %d created, %v; want none", len(again), err)
	}
}
