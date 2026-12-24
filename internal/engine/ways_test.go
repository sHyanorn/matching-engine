package engine

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// TestMain runs every test twice: with logs that have rounds of their own,
// as those of few symbols do, and with logs that share theirs, as those of
// many do (D110).
func TestMain(m *testing.M) {
	code := m.Run()
	for _, once := range []string{"test.bench", "test.fuzz", "test.fuzzworker", "test.list"} {
		if v := flag.Lookup(once).Value.String(); v != "" && v != "false" {
			os.Exit(code)
		}
	}
	fmt.Println("again, with rounds that all logs share:")
	maxOwnRounds = 0
	os.Exit(max(code, m.Run()))
}

// TestWayByTheNumberOfSymbols: up to 100 symbols have rounds of their own,
// more share them, and a negative interval has none. The start log says which.
func TestWayByTheNumberOfSymbols(t *testing.T) {
	defer func(n int) { maxOwnRounds = n }(maxOwnRounds)
	maxOwnRounds = 100
	for _, c := range []struct {
		symbols  int
		interval time.Duration
		way      string
	}{
		{100, 0, "each log on its own"},
		{101, 0, "all logs in rounds"},
		{101, -1, "before every answer"},
	} {
		names := make([]string, c.symbols)
		for i := range names {
			names[i] = fmt.Sprintf("S%d", i)
		}
		var logs lockedBuffer
		e, err := New(Config{Symbols: names, DataDir: t.TempDir(), SyncInterval: c.interval, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
		if err != nil {
			t.Fatal(err)
		}
		if shared := e.rounds != nil; shared != (c.way == "all logs in rounds") {
			t.Errorf("%d symbols, interval %v: shared rounds %v", c.symbols, c.interval, shared)
		}
		mustClose(t, e)
		if want := fmt.Sprintf(`"way":%q`, c.way); strings.Count(logs.String(), want) != 1 {
			t.Errorf("%d symbols, interval %v: the start log lacks %s", c.symbols, c.interval, want)
		}
	}
}

// TestWrittenDuringAnFsync: what is written while an fsync runs does not
// count as on disk once that ends, only after the next.
func TestWrittenDuringAnFsync(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	file := &faultyLog{limit: -1, stall: make(chan struct{}), syncing: make(chan struct{})}
	injectFault(e, file)
	place := func() {
		t.Helper()
		if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1)); err != nil {
			t.Fatal(err)
		}
	}
	place()
	<-file.syncing
	place()
	l := e.markets[0].log
	file.stall <- struct{}{} // ends the first fsync, and the next waits
	waitFor(t, "the first record", func() bool { return l.synced.has(1) })
	if l.synced.has(2) {
		t.Fatal("a record written during the fsync counts as on disk")
	}
	close(file.stall)
	waitFor(t, "the second record", func() bool { return l.synced.has(2) })
	mustClose(t, e)
}

// TestCloseFsyncsWhatARoundLeft: a round takes a log by clearing unsynced.
// A close that comes before the round's turn does what the turn would have.
func TestCloseFsyncsWhatARoundLeft(t *testing.T) {
	e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, 100, 1)); err != nil {
		t.Fatal(err)
	}
	l := e.markets[0].log
	l.unsynced.Store(false)
	mustClose(t, e)
	if !l.synced.has(1) {
		t.Fatal("closed with a record that is not on disk")
	}
	l.turn() // of the round, which comes too late
	if err := l.err(); err != nil {
		t.Fatalf("a turn at a closed log: %v", err)
	}
}

// TestStalledFsyncHoldsNoAnswer: while the fsync of one symbol stalls, the
// others and that symbol itself answer.
func TestStalledFsyncHoldsNoAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e, err := New(Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SyncInterval: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	file := &faultyLog{limit: -1, stall: make(chan struct{}), syncing: make(chan struct{})}
	injectFault(e, file)
	for i := range 20 {
		if i == 1 {
			<-file.syncing
		}
		for _, s := range []string{"A", "B"} {
			if _, err := e.PlaceOrder(ctx, limitOrder(s, book.Buy, 100, 1)); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	close(file.stall)
	mustClose(t, e)
}

// TestFailedLogStopsAlone: of three logs due at once the fsync of one
// fails. Its symbol stops, and the others go on and reach the disk.
func TestFailedLogStopsAlone(t *testing.T) {
	ctx := context.Background()
	symbols := []string{"A", "B", "C"}
	e, err := New(Config{Symbols: symbols, DataDir: t.TempDir(), SyncInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	injectFault(e, &faultyLog{limit: -1, syncErr: errInjected})
	for range 2 {
		for i, s := range symbols {
			if _, err := e.PlaceOrder(ctx, limitOrder(s, book.Buy, 100, 1)); err != nil && i > 0 {
				t.Fatalf("%s: %v", s, err)
			}
		}
		waitFor(t, "the failure of A", func() bool { return e.LogErr("A") != nil })
	}
	for _, m := range e.markets[1:] {
		waitFor(t, "the records of "+m.symbol, func() bool { return m.log.synced.has(2) })
	}
	if e.markets[0].log.synced.has(1) {
		t.Error("the records of the failed log count as on disk")
	}
	if err := e.Close(); !errors.Is(err, ErrLogFailed) || e.LogErr("B") != nil || e.LogErr("C") != nil {
		t.Errorf("Close = %v, B %v, C %v; want the failure of A only", err, e.LogErr("B"), e.LogErr("C"))
	}
}

// TestSealWaitsForNoRound: a seal is finished at once, so its snapshot does
// not wait for the next round, here an hour away, nor for more orders.
func TestSealWaitsForNoRound(t *testing.T) {
	sealed, snapped := false, make(chan error, 1)
	e, err := New(Config{
		Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Hour, SegmentSize: 1024, sealAtSize: true,
		onSeal:     func(string, time.Duration) { sealed = true }, // before the answer to the next request
		onSnapshot: func(_ string, _ uint64, err error) { snapped <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	for !sealed {
		if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, 100, 1)); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Depth(context.Background(), "A", 1); err != nil { // sees the seal of the order's batch
			t.Fatal(err)
		}
	}
	select {
	case err := <-snapped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no snapshot 10s after the seal")
	}
	mustClose(t, e)
}

// TestCancelOpenWaitsOnceForTheDisk: the operator's cancel of an account on
// every symbol waits for the round of the last cancel, not for one round
// for each symbol.
func TestCancelOpenWaitsOnceForTheDisk(t *testing.T) {
	const symbols, interval = 20, 100 * time.Millisecond
	ctx := context.Background()
	names := make([]string, symbols)
	for i := range names {
		names[i] = fmt.Sprintf("S%d", i)
	}
	e, err := New(Config{Symbols: names, DataDir: t.TempDir(), SyncInterval: interval})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range names {
		if _, err := e.PlaceOrder(ctx, limitOrder(s, book.Buy, 100, 1)); err != nil {
			t.Fatal(err)
		}
	}
	began := time.Now()
	n, err := e.CancelOpen(ctx, 0, "")
	if took := time.Since(began); err != nil || n != symbols || took > symbols*interval/2 {
		t.Errorf("CancelOpen = %d, %v after %v, want %d in a few rounds of %v", n, err, took, symbols, interval)
	}
	for _, m := range e.markets {
		if !m.log.synced.has(m.log.records) {
			t.Errorf("%s: a cancel is not on disk after the answer", m.symbol)
		}
	}
	mustClose(t, e)
}
