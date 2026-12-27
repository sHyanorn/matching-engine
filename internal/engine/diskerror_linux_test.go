package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// scripts/disk-error.sh runs these tests by turns, each in a process of its
// own, as root on a disk that fails. Without -bad-mount they are skipped.
var (
	badMount   = flag.String("bad-mount", "", "mount point of a file system whose disk fails every write to a new place; its directory d holds the data")
	badState   = flag.String("bad-state", "", "file elsewhere for what was answered and what counted as on disk")
	badSymbols = flag.Int("bad-symbols", 3, "symbols to serve")
	badShared  = flag.Bool("bad-shared", false, "have the logs share their rounds")
	badFill    = flag.String("bad-fill", "", "file to grow until its disk is full, which is when the writes begin to fail")
	badCopy    = flag.String("bad-copy", "", "directory on another disk to back the data up to, and to start on")
)

// badCounts holds, for each symbol, the commands answered with events, the
// amends among them and the records that counted as on disk.
type badCounts struct{ Answered, Amended, Synced []uint64 }

// badConfig returns the configuration of the tests, and skips them if the
// script does not run them.
func badConfig(t *testing.T) Config {
	if *badMount == "" {
		t.Skip("-bad-mount is not set")
	}
	maxOwnRounds = math.MaxInt
	if *badShared {
		maxOwnRounds = 0
	}
	return Config{Symbols: restartSymbolNames(*badSymbols), DataDir: filepath.Join(*badMount, "d"), Logger: slog.New(slog.DiscardHandler)}
}

func readBadCounts(t *testing.T) (c badCounts) {
	t.Helper()
	b, err := os.ReadFile(*badState)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeBadCounts(t *testing.T, c badCounts) {
	t.Helper()
	b, err := json.Marshal(c)
	if err == nil {
		err = os.WriteFile(*badState, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// placeAll sends an order to every symbol and amends it, counts in c the
// commands that took effect and returns how many logs have failed.
func placeAll(t *testing.T, e *Engine, c badCounts) (failed int) {
	t.Helper()
	ctx := context.Background()
	for i, m := range e.markets {
		r, err := e.PlaceOrder(ctx, limitOrder(m.symbol, book.Buy, 100, 1))
		if len(r.Events) > 0 { // also with ErrLogFailed
			c.Answered[i]++
		}
		if err == nil {
			if r, err = e.AmendOrder(ctx, Amend{0, r.OrderID, 101, 2, 1, 0}); len(r.Events) > 0 {
				c.Answered[i]++
				c.Amended[i]++
			}
		}
		if errors.Is(err, ErrLogFailed) {
			failed++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	return failed
}

// TestDiskError sends orders and amends to every symbol, has the disk fail and
// sends more, until each log has failed. It ends as a kill would.
func TestDiskError(t *testing.T) {
	cfg := badConfig(t)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n := len(cfg.Symbols)
	c := badCounts{make([]uint64, n), make([]uint64, n), make([]uint64, n)}
	for range 20 {
		placeAll(t, e, c)
	}
	for _, m := range e.markets {
		waitFor(t, "40 records on disk", func() bool { return m.log.synced.has(40) })
	}
	f, err := os.Create(*badFill)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, endless{}); err == nil {
		t.Fatal("the disk does not fill")
	}
	for placeAll(t, e, c) < n {
	}
	all, good := uint64(0), uint64(0)
	for i, m := range e.markets {
		s := &m.log.synced
		s.mu.Lock()
		c.Synced[i] = s.n
		s.mu.Unlock()
		all += c.Answered[i]
		good += c.Synced[i]
	}
	writeBadCounts(t, c)
	fmt.Printf("every log failed: %d commands answered with events, %d counted as on disk; first failure: %v\n", all, good, e.LogErr(cfg.Symbols[0]))
	os.Exit(0)
}

type endless struct{}

func (endless) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// TestAfterDiskError reads the logs from the disk after it was mounted
// again: every record that counted as on disk must be there, whole.
func TestAfterDiskError(t *testing.T) {
	cfg := badConfig(t)
	for i, want := range readBadCounts(t).Synced {
		name := cfg.Symbols[i]
		f, err := os.Open(segPath(cfg.DataDir, name, 1))
		if err != nil {
			t.Fatal(err)
		}
		got := uint64(0)
		_, _, err = replaySegment(f, name, i, layout16, 1, false, cfg.Logger, func(logRecord) error { got++; return nil })
		if got < want {
			t.Errorf("%s holds %d whole records, %v; %d counted as on disk", name, got, err, want)
		}
		_ = f.Close() // read only
	}
	if !t.Failed() {
		fmt.Printf("after a new mount: %d logs hold what counted as on disk\n", len(cfg.Symbols))
		os.Exit(0)
	}
}

// TestStartAfterDiskError starts on the directory, or with -bad-copy on a
// backup of it: the logs hold what was answered with events and nothing else.
// On the directory it then takes more orders, for the next start.
func TestStartAfterDiskError(t *testing.T) {
	cfg := badConfig(t)
	if *badCopy != "" {
		if _, err := Backup(cfg.DataDir, *badCopy); err != nil {
			t.Fatal(err)
		}
		cfg.DataDir = *badCopy
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, all := readBadCounts(t), uint64(0)
	for i, m := range e.markets {
		if m.log.records != c.Answered[i] {
			t.Errorf("%s has %d commands, %d were answered with events", m.symbol, m.log.records, c.Answered[i])
		}
		all += m.log.records
		amended := uint64(0)
		open, _, err := e.OpenOrders(context.Background(), 0, m.symbol, "", 0, int(m.log.records))
		for _, o := range open {
			if o.Amends == 1 && o.Price == 101 && o.Qty == 2 {
				amended++
			}
		}
		if err != nil || amended != c.Amended[i] {
			t.Errorf("%s has %d amended orders, %v; %d amends were answered with events", m.symbol, amended, err, c.Amended[i])
		}
	}
	if *badCopy == "" {
		for range 20 {
			if n := placeAll(t, e, c); n > 0 {
				t.Fatalf("%d logs failed", n)
			}
		}
		writeBadCounts(t, c)
	}
	if err := e.Close(); err != nil {
		t.Error(err)
	}
	if !t.Failed() {
		fmt.Printf("%d commands, as answered\n", all)
		os.Exit(0)
	}
}
