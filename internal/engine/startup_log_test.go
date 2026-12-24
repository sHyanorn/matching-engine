package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// startupLogs starts an engine on cfg, closes it and returns the records
// its logger got at the given level.
func startupLogs(t *testing.T, cfg Config, level slog.Level) []map[string]any {
	t.Helper()
	var logs lockedBuffer
	cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	return logRecords(t, logs.String(), level)
}

// logRecords returns the records at the given level of a JSON log.
func logRecords(t *testing.T, logs string, level slog.Level) []map[string]any {
	t.Helper()
	var recs []map[string]any
	for line := range strings.Lines(logs) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["level"] == level.String() {
			recs = append(recs, rec)
		}
	}
	return recs
}

// TestFreshStartLogsEmptyBook checks that a first start on an empty data
// directory says, at info level, that the symbol's log was not found.
func TestFreshStartLogsEmptyBook(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir()}
	infos := startupLogs(t, cfg, slog.LevelInfo)
	if len(infos) != 3 || infos[0]["symbol"] != "A" || !strings.Contains(infos[0]["msg"].(string), "empty book") {
		t.Fatalf("info logs = %v, want one naming symbol A and the empty book, then what was recovered and how the logs are fsynced", infos)
	}
	if warns := startupLogs(t, cfg, slog.LevelWarn); len(warns) != 0 {
		t.Fatalf("restart with the log in place warned: %v", warns)
	}
}

// TestMissingLogWithEarlierStateWarned deletes a symbol's log and segment
// and keeps the ids file, as a wrong volume or a deleted log would. The engine still
// starts, and warns that the symbol's log is not there. A symbol just
// added to the list gets the same warning, so it says that this is then as
// it should be.
func TestMissingLogWithEarlierStateWarned(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Symbols: []string{"A"}, DataDir: dir}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	if err := errors.Join(os.Remove(logPath(dir, "A")), os.Remove(segPath(dir, "A", 1))); err != nil {
		t.Fatal(err)
	}
	warns := startupLogs(t, cfg, slog.LevelWarn)
	if len(warns) != 1 || warns[0]["symbol"] != "A" || !strings.Contains(warns[0]["msg"].(string), "expected if you have just added it") ||
		!strings.Contains(warns[0]["msg"].(string), "its log was deleted") {
		t.Fatalf("warnings = %v, want one naming symbol A that says when it is expected and what is wrong otherwise", warns)
	}
}

// TestStartSaysWhatItRecovered: a start logs one line for the whole engine
// with the symbols, the open orders and the commands replayed, whether the
// orders come from the logs or from a snapshot.
func TestStartSaysWhatItRecovered(t *testing.T) {
	ctx := context.Background()
	snapped := make(chan error, 1)
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SegmentSize: 200, sealAtSize: true,
		onSnapshot: func(_ string, _ uint64, err error) { snapped <- err }}
	recovered := func() string {
		t.Helper()
		var got []string
		for _, rec := range startupLogs(t, cfg, slog.LevelInfo) {
			if rec["msg"] == "recovered" {
				got = append(got, fmt.Sprintf("%v symbols, %v open orders, %v commands", rec["symbol_count"], rec["open_orders"], rec["commands_replayed"]))
				if _, err := time.ParseDuration(rec["took"].(string)); err != nil {
					t.Error(err)
				}
			}
		}
		return strings.Join(got, "; ")
	}
	place := func(n int, symbol string) (last book.OrderID) {
		t.Helper()
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			r, err := e.PlaceOrder(ctx, limitOrder(symbol, book.Buy, 100, 1))
			if err != nil {
				t.Fatal(err)
			}
			last = r.OrderID
		}
		if _, err := e.CancelOrder(ctx, 0, last); err != nil {
			t.Fatal(err)
		}
		if symbol == "A" {
			if err := <-snapped; err != nil {
				t.Fatal(err)
			}
		}
		mustClose(t, e)
		return last
	}
	if got, want := recovered(), "2 symbols, 0 open orders, 0 commands"; got != want {
		t.Errorf("an empty directory: %s, want %s", got, want)
	}
	place(2, "B")
	if got, want := recovered(), "2 symbols, 1 open orders, 3 commands"; got != want {
		t.Errorf("after 2 orders and a cancel: %s, want %s", got, want)
	}
	place(5, "A") // seals a segment of 200 bytes once
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil || len(files[0].snaps) != 1 {
		t.Fatalf("files %+v, %v; want a snapshot of A", files, err)
	}
	if got, want := recovered(), fmt.Sprintf("2 symbols, 5 open orders, %d commands", 3+6-files[0].snaps[0]); got != want {
		t.Errorf("with a snapshot of the first %d commands of A: %s, want %s", files[0].snaps[0], got, want)
	}
}

// TestConversionIsLogged: the start that converts a directory of an earlier
// version says once that an older engine can no longer open it. A start
// that fails puts the logs back and does not say so.
func TestConversionIsLogged(t *testing.T) {
	dir := logV2Dir(t)
	ids, err := os.ReadFile(filepath.Join(dir, "ids"))
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	cfg := Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir, Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	start := func() (converted int, err error) {
		before := strings.Count(logs.String(), "an older engine can no longer open it")
		e, err := New(cfg)
		if err == nil {
			mustClose(t, e)
		}
		return strings.Count(logs.String(), "an older engine can no longer open it") - before, err
	}
	if err := os.WriteFile(filepath.Join(dir, "ids"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := start(); err == nil || n != 0 {
		t.Errorf("a start that failed (%v) logged %d conversions, want none", err, n)
	}
	if err := os.WriteFile(filepath.Join(dir, "ids"), ids, 0o644); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{1, 0} {
		if n, err := start(); err != nil || n != want {
			t.Errorf("start %d: %d conversions logged, %v; want %d", i+1, n, err, want)
		}
	}
}
