package engine

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// dirContents maps each file in dir to its contents, but LOCK, which
// Windows keeps from reads while an engine runs.
func dirContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(entries))
	for _, e := range entries {
		if e.Name() == "LOCK" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(b)
	}
	return files
}

// logV2Dir copies testdata/logv2 into a new directory and returns it. The
// engine of main on 2026-12-18 made it, with version 2 logs, which v0.1.0
// writes too: on BTC-USD account 1 placed order 256, a buy of 5 at 10000
// named a-1, and account 2's sell of 2 at 9990, also named a-1, filled
// against it as order 768; on ETH-USD account 1 rested 513, a sell of 2 at
// 3000 named a-2, and 1281, a buy of 1 at 2990 named a-3; its order 1024 on
// BTC-USD was canceled.
func logV2Dir(t *testing.T) string {
	t.Helper()
	src := filepath.Join("testdata", "logv2")
	dir := t.TempDir()
	for name, b := range dirContents(t, src) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestEngineOpensLogV2DataDir upgrades a data directory of version 2 logs: its
// orders keep their IDs and client_ids, a retry gets the order it names,
// and new orders, in new logs too, get IDs with the symbol in 8 bits, as
// the directory's logs have them (D070).
func TestEngineOpensLogV2DataDir(t *testing.T) {
	ctx := context.Background()
	dir := logV2Dir(t)
	before := dirContents(t, dir)
	cfg := Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	checkOrders := func(want map[book.OrderID]OrderState) {
		t.Helper()
		for id, state := range want {
			if st, found, err := e.Order(ctx, id); err != nil || !found || st.State != state {
				t.Errorf("order %d: %v, found %v, %v; want %v", id, st.State, found, err, state)
			}
		}
	}
	checkOrders(map[book.OrderID]OrderState{256: StateOpen, 513: StateOpen, 768: StateFilled, 1024: StateCanceled, 1281: StateOpen})

	o := limitOrder("BTC-USD", book.Buy, 10000, 5)
	o.Account, o.ClientID = 1, "a-1"
	r, err := e.PlaceOrder(ctx, o)
	if err != nil || r.OrderID != 256 || len(r.Events) != 0 || r.Status.Remaining != 3 || r.Status.ClientID != "a-1" {
		t.Fatalf("retry of a-1 = order %d remaining %d with %d events, %v; want order 256 remaining 3 with none", r.OrderID, r.Status.Remaining, len(r.Events), err)
	}
	o.Qty = 6
	if _, err := e.PlaceOrder(ctx, o); !errors.Is(err, ErrClientIDReused) {
		t.Fatalf("a-1 with another qty: %v, want ErrClientIDReused", err)
	}
	n := limitOrder("ETH-USD", book.Sell, 3100, 1)
	n.Account = 1
	placed, err := e.PlaceOrder(ctx, n)
	if err != nil || placed.OrderID&0xff != 1 || placed.OrderID>>8 <= 1281>>8 {
		t.Fatalf("new order on ETH-USD = %d, %v; want ETH-USD's index 1 in the low 8 bits and a counter above 5", placed.OrderID, err)
	}
	if c, err := e.CancelOrder(ctx, 1, 513); err != nil || c.Status.State != StateCanceled || c.Status.Symbol != "ETH-USD" {
		t.Fatalf("cancel of 513 = %+v, %v; want it canceled on ETH-USD", c.Status, err)
	}
	mustClose(t, e)
	after := dirContents(t, dir)
	for _, s := range cfg.Symbols {
		if seg := after[segPath("", s, 1)]; !strings.HasPrefix(seg, before[s+".log"]) {
			t.Errorf("%s: the log was rewritten; want it kept as segment 1 and appended to", s)
		}
	}

	// A symbol added later gets a log whose IDs hold the symbol in 8 bits.
	cfg.Symbols = append(cfg.Symbols, "SOL-USD")
	e, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	checkOrders(map[book.OrderID]OrderState{256: StateOpen, 513: StateCanceled, placed.OrderID: StateOpen, 1281: StateOpen})
	s := limitOrder("SOL-USD", book.Buy, 100, 1)
	s.Account = 1
	if r, err := e.PlaceOrder(ctx, s); err != nil || r.OrderID&0xff != 2 || r.OrderID>>8 <= placed.OrderID>>8 {
		t.Fatalf("order on SOL-USD = %d, %v; want index 2 in the low 8 bits and a higher counter", r.OrderID, err)
	}
	mustClose(t, e)
	if head := dirContents(t, dir)["SOL-USD.log"]; head != string(appendHeader(nil, "SOL-USD", 2, layout8)) {
		t.Fatalf("SOL-USD.log header % x, want version %d with 8 bits", head, logVersion)
	}
}

// TestEngineRefusesLogV2DataDirOver256Symbols: IDs with the symbol in 8 bits
// name at most 256 symbols, so a directory of version 2 logs started with
// more is refused, with the way out, and left as it was (D070).
func TestEngineRefusesLogV2DataDirOver256Symbols(t *testing.T) {
	dir := logV2Dir(t)
	before := dirContents(t, dir)
	symbols := []string{"BTC-USD", "ETH-USD"}
	for i := len(symbols); i < 300; i++ {
		symbols = append(symbols, fmt.Sprintf("S%03d", i))
	}
	e, err := New(Config{Symbols: symbols, DataDir: dir})
	if err == nil {
		mustClose(t, e)
	}
	if err == nil || !strings.Contains(err.Error(), "at most 256 symbols; 300 configured") || !strings.Contains(err.Error(), "new data directory") {
		t.Fatalf("New err = %v, want a refusal past 256 symbols that names a new data directory", err)
	}
	if after := dirContents(t, dir); !maps.Equal(after, before) {
		t.Fatalf("the directory changed: %d files before, %d after", len(before), len(after))
	}
}

// TestEngineRefusesMixedIDLayouts refuses a log whose IDs hold the symbol
// in other bits than the data directory's first log, and leaves the
// directory as it was.
func TestEngineRefusesMixedIDLayouts(t *testing.T) {
	data, err := hex.DecodeString(logV3)
	if err != nil {
		t.Fatal(err)
	}
	data[len(logMagic)+4] = 8 // the header's ID symbol bits
	dir := t.TempDir()
	for name, b := range map[string][]byte{"X.log": appendHeader(nil, "X", 0, layout16), segPath("", "X", 1): appendSegHeader(nil, "X", 0, layout16, 1), "A.log": data, "LOCK": nil} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before := dirContents(t, dir)
	e, err := New(Config{Symbols: []string{"X", "Y", "Z", "A"}, DataDir: dir})
	if err == nil {
		mustClose(t, e)
	}
	if err == nil || !strings.Contains(err.Error(), "symbol in 8 bits, the data directory's first log in 16") {
		t.Fatalf("New err = %v, want a refusal of the ID layout", err)
	}
	if after := dirContents(t, dir); !maps.Equal(after, before) {
		t.Fatalf("the directory changed: %d files before, %d after", len(before), len(after))
	}
}
