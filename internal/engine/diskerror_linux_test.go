package engine

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// scripts/disk-error.sh runs TestDiskError and TestAfterDiskError, as root
// on a disk that fails. Without -bad-mount both are skipped.
var (
	badMount   = flag.String("bad-mount", "", "mount point of a file system whose disk fails every write to a new place; its directory d holds the data")
	badState   = flag.String("bad-state", "", "file elsewhere for how many records counted as on disk")
	badSymbols = flag.Int("bad-symbols", 3, "symbols to serve")
	badFill    = flag.String("bad-fill", "", "file to grow until its disk is full, which is when the writes begin to fail")
)

// TestDiskError sends orders to every symbol, has the disk fail and sends
// more, until each log has failed. It notes how many records of each count
// as on disk.
func TestDiskError(t *testing.T) {
	if *badMount == "" {
		t.Skip("-bad-mount is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	names := make([]string, *badSymbols)
	for i := range names {
		names[i] = fmt.Sprintf("S%d", i)
	}
	e, err := New(Config{Symbols: names, DataDir: filepath.Join(*badMount, "d"), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	place := func() (failed int) {
		for _, s := range names {
			if _, err := e.PlaceOrder(ctx, limitOrder(s, book.Buy, 100, 1)); errors.Is(err, ErrLogFailed) {
				failed++
			} else if err != nil {
				t.Fatal(err)
			}
		}
		return failed
	}
	for range 20 {
		place()
	}
	time.Sleep(100 * time.Millisecond) // for the rounds
	for _, m := range e.markets {
		if !m.log.synced.has(20) {
			t.Fatalf("%s: 20 records are not on disk after 100 ms", m.symbol)
		}
	}
	f, err := os.Create(*badFill)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, endless{}); err == nil {
		t.Fatal("the disk does not fill")
	}
	answered := 0
	for place() < len(names) {
		answered++
	}
	synced, good := make([]uint64, len(names)), uint64(0)
	for i, m := range e.markets {
		s := &m.log.synced
		s.mu.Lock()
		synced[i] = s.n
		s.mu.Unlock()
		good += synced[i] - 20
	}
	b, err := json.Marshal(synced)
	if err == nil {
		err = os.WriteFile(*badState, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); !errors.Is(err, ErrLogFailed) {
		t.Errorf("Close = %v, want ErrLogFailed", err)
	}
	fmt.Printf("DISK symbols %d shared rounds %v: all logs failed after up to %d answers, %d records counted as on disk since; first failure: %v\n",
		len(names), e.rounds != nil, answered, good, e.LogErr(names[0]))
	os.Exit(0) // once, whatever TestMain does
}

type endless struct{}

func (endless) Read(b []byte) (int, error) { clear(b); return len(b), nil }

// TestAfterDiskError reads the logs from the disk after it was mounted
// again: every record that counted as on disk must be there, whole.
func TestAfterDiskError(t *testing.T) {
	if *badMount == "" {
		t.Skip("-bad-mount is not set")
	}
	var synced []uint64
	b, err := os.ReadFile(*badState)
	if err == nil {
		err = json.Unmarshal(b, &synced)
	}
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range synced {
		name := fmt.Sprintf("S%d", i)
		f, err := os.Open(segPath(filepath.Join(*badMount, "d"), name, 1))
		if err != nil {
			t.Fatal(err)
		}
		got := uint64(0)
		_, _, err = replaySegment(f, name, i, layout16, 1, false, slog.New(slog.DiscardHandler), func(logRecord) error { got++; return nil })
		if got < want {
			t.Errorf("%s holds %d whole records, %v; %d counted as on disk", name, got, err, want)
		}
		_ = f.Close() // read only
	}
	fmt.Printf("DISK %d logs checked\n", len(synced))
	if !t.Failed() {
		os.Exit(0)
	}
}
