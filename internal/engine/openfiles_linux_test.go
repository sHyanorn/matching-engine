package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// openNow counts the files the process holds open.
func openNow(t *testing.T) int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(fds) - 1 // the one ReadDir opened
}

// TestSegmentsOpenedWithoutAppend: the segment the log writes after a seal
// is open without O_APPEND, with interval fsyncs and with an fsync of every
// batch, as D027 has every log opened.
func TestSegmentsOpenedWithoutAppend(t *testing.T) {
	for _, interval := range []time.Duration{0, -1} {
		cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, SyncInterval: interval, sealAtSize: true}
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		g := newTraffic("A", 0, layout16, 8)
		for {
			f, err := scanDir(cfg.DataDir, cfg.Symbols)
			if err != nil {
				t.Fatal(err)
			}
			if len(f[0].segs) > 1 {
				break
			}
			if _, err := g.send(e, 1); err != nil {
				t.Fatal(err)
			}
		}
		waitSnapshots(t, e) // after the batches and the seal
		fdinfo, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", e.markets[0].log.file.(*os.File).Fd()))
		if err != nil {
			t.Fatal(err)
		}
		var flags int
		for line := range strings.Lines(string(fdinfo)) {
			if v, ok := strings.CutPrefix(line, "flags:"); ok {
				if _, err := fmt.Sscanf(strings.TrimSpace(v), "%o", &flags); err != nil {
					t.Fatal(err)
				}
			}
		}
		if flags&syscall.O_APPEND != 0 {
			t.Errorf("SyncInterval %v: the segment after the seal is open with flags %o, which hold O_APPEND", interval, flags)
		}
		mustClose(t, e)
	}
}

// TestOpenFiles measures the files an engine of 1,000 symbols holds open at
// the worst point of D072: every segment past half full with the next one
// created ahead, then every symbol sealed while the test holds every fsync
// place, so that each keeps its sealed segment open beside the next one.
// The engine must hold no more than openFiles.
func TestOpenFiles(t *testing.T) {
	const n = 1000
	symbols := make([]string, n)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%04d", i)
	}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 4096}
	before := openNow(t)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	started := openNow(t)
	// place has every symbol rest k orders of one record each, 49 bytes.
	price := book.Price(1)
	place := func(k int) {
		t.Helper()
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for _, s := range symbols {
			wg.Go(func() {
				for j := range k {
					o := limitOrder(s, book.Buy, price+book.Price(j), 1)
					o.Account = 1
					if _, err := e.PlaceOrder(context.Background(), o); err != nil {
						errs <- err
						return
					}
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		price += book.Price(k)
	}
	wait := func(what string, done func(m *market) bool) {
		t.Helper()
		for start := time.Now(); ; time.Sleep(time.Millisecond) {
			all := true
			for _, m := range e.markets {
				all = all && done(m)
			}
			if all {
				return
			}
			if time.Since(start) > time.Minute {
				t.Fatalf("not every symbol %s after a minute", what)
			}
		}
	}

	place(45) // past half of 4 KiB
	wait("has its next segment ready", func(m *market) bool { return m.log.next.Load() == nextReady })
	half := openNow(t)
	places := e.markets[0].log.places
	for range cap(places) {
		places <- struct{}{}
	}
	place(45) // past 4 KiB
	wait("has a seal pending", func(m *market) bool { return m.log.pending.Load() != nil })
	peak := openNow(t)
	for range cap(places) {
		<-places
	}
	waitSnapshots(t, e)
	t.Logf("open files: %d before New, %d after it, %d with every segment past half, %d with every seal pending: %.3f a symbol",
		before, started, half, peak, float64(peak-before)/n)
	if got := uint64(peak - before); got < 2*n || got > openFiles(n) {
		t.Errorf("%d symbols held %d files, want from %d to openFiles, %d", n, got, 2*n, openFiles(n))
	}
}

// TestOpenFilesLimit: New refuses symbols that need more open files than the
// process may hold, before it makes the data directory. The test lowers the
// limit in a child process of its own.
func TestOpenFilesLimit(t *testing.T) {
	const n, limit = 100, 150 // more than one file a symbol, fewer than two
	if os.Getenv("ENGINE_TEST_NOFILE") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestOpenFilesLimit$")
		cmd.Env = append(os.Environ(), "ENGINE_TEST_NOFILE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v:\n%s", err, out)
		}
		return
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: limit, Max: limit}); err != nil {
		t.Fatal(err)
	}
	symbols := make([]string, n)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%03d", i)
	}
	dir := filepath.Join(t.TempDir(), "data")
	e, err := New(Config{Symbols: symbols, DataDir: dir})
	if err == nil {
		mustClose(t, e)
		t.Fatalf("New started %d symbols with a limit of %d open files", n, limit)
	}
	if msg := err.Error(); !strings.Contains(msg, "RLIMIT_NOFILE) is 150") || !strings.Contains(msg, "32 network connections") || !strings.Contains(msg, "ulimit -n") {
		t.Errorf("New: %v, want the limit, the need, the connections it leaves room for and how to raise it", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("New made the data directory: %v", err)
	}
}
