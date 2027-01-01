package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/spin"
)

// newTestEngine starts an engine with a fixed clock that counts up from 1,
// so every command's timestamp is predictable, and closes it at the end.
func newTestEngine(t *testing.T, cfg Config) *Engine {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	if cfg.Clock == nil {
		var now atomic.Int64
		cfg.Clock = func() int64 { return now.Add(1) }
	}
	e := mustNew(t, cfg)
	t.Cleanup(func() { mustClose(t, e) })
	return e
}

// mustNew starts an engine with cfg, for a test that closes it itself.
func mustNew(tb testing.TB, cfg Config) *Engine {
	tb.Helper()
	e, err := New(cfg)
	if err != nil {
		tb.Fatal(err)
	}
	return e
}

// mustClose closes c, an engine or a follower that has no failure to report.
func mustClose(tb testing.TB, c io.Closer) {
	tb.Helper()
	if err := c.Close(); err != nil {
		tb.Fatal(err)
	}
}

// mustPlace places o, which reaches its book.
func mustPlace(tb testing.TB, e *Engine, o NewOrder) Result {
	tb.Helper()
	r, err := e.PlaceOrder(tb.Context(), o)
	if err != nil {
		tb.Fatal(err)
	}
	return r
}

// mustDepth returns the book of symbol, n levels a side.
func mustDepth(tb testing.TB, e *Engine, symbol string, n int) Depth {
	tb.Helper()
	d, err := e.Depth(tb.Context(), symbol, n)
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

// mustScan returns what dir holds of each of symbols.
func mustScan(tb testing.TB, dir string, symbols []string) []symbolFiles {
	tb.Helper()
	files, err := scanDir(dir, symbols)
	if err != nil {
		tb.Fatal(err)
	}
	return files
}

func mustWrite(tb testing.TB, path string, data []byte) {
	tb.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		tb.Fatal(err)
	}
}

func limitOrder(sym string, s book.Side, p book.Price, q book.Qty) NewOrder {
	return NewOrder{Symbol: sym, Side: s, Type: book.Limit, TIF: book.GTC, Price: p, Qty: q}
}

func TestNewValidatesConfig(t *testing.T) {
	tooMany := make([]string, MaxSymbols+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("S%d", i)
	}
	for _, tc := range []struct {
		name    string
		symbols []string
	}{
		{"no symbols", nil},
		{"too many symbols", tooMany},
		{"lower case", []string{"btc-usd"}},
		{"path separator", []string{"BTC/USD"}},
		{"dot dot", []string{"..X"}},
		{"too long", []string{"ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456"}},
		{"duplicate", []string{"BTC-USD", "BTC-USD"}},
	} {
		if _, err := New(Config{Symbols: tc.symbols, DataDir: t.TempDir()}); err == nil {
			t.Errorf("%s: New accepted %v", tc.name, tc.symbols)
		}
	}
	if _, err := New(Config{Symbols: []string{"A"}}); err == nil {
		t.Error("New accepted a config without DataDir")
	}
	if _, err := New(Config{Symbols: []string{"btc-usd"}, DataDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), `"btc-usd", want a match of ^[A-Z0-9]`) {
		t.Errorf("New with a lower case symbol: err = %v, want it to show the symbol and the pattern", err)
	}
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"History", Config{History: -1}},
		{"QueueSize", Config{QueueSize: -1}},
		{"MaxBatch", Config{MaxBatch: -1}},
	} {
		tc.cfg.Symbols, tc.cfg.DataDir = []string{"A"}, t.TempDir()
		if e, err := New(tc.cfg); err == nil {
			t.Errorf("New accepted a negative %s", tc.name)
			_ = e.Close()
		}
	}
	e := mustNew(t, Config{Symbols: []string{"BTC-USD", "ETH_USD", "X.1"}, DataDir: t.TempDir()})
	mustClose(t, e)
}

func TestPlaceCancelAndQuery(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, Config{Symbols: []string{"BTC-USD"}})

	sell := mustPlace(t, e, NewOrder{Symbol: "BTC-USD", Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 101, Qty: 10, ClientID: "c-1"})
	want := []book.Event{
		{Seq: 1, Timestamp: 1, Kind: book.EventAccepted, OrderID: sell.OrderID, Side: book.Sell, Price: 101, Qty: 10},
		{Seq: 2, Timestamp: 1, Kind: book.EventRested, OrderID: sell.OrderID, Side: book.Sell, Price: 101, Qty: 10, LevelSide: book.Sell, LevelQty: 10, LevelOrders: 1},
	}
	if !slices.Equal(sell.Events, want) {
		t.Fatalf("sell events = %+v\nwant %+v", sell.Events, want)
	}

	buy := mustPlace(t, e, limitOrder("BTC-USD", book.Buy, 102, 4))
	want = []book.Event{
		{Seq: 3, Timestamp: 2, Kind: book.EventAccepted, OrderID: buy.OrderID, Side: book.Buy, Price: 102, Qty: 4},
		{Seq: 4, Timestamp: 2, Kind: book.EventTrade, OrderID: buy.OrderID, MakerID: sell.OrderID, Side: book.Buy, Price: 101, Qty: 4, LevelSide: book.Sell, LevelQty: 6, LevelOrders: 1},
	}
	if !slices.Equal(buy.Events, want) {
		t.Fatalf("buy events = %+v\nwant %+v", buy.Events, want)
	}

	d := mustDepth(t, e, "BTC-USD", 10)
	if d.LastSeq != 4 || d.Bids != nil || !slices.Equal(d.Asks, []book.Level{{Price: 101, Qty: 6, Orders: 1}}) {
		t.Fatalf("depth = %+v", d)
	}
	o, found, err := e.Order(ctx, sell.OrderID)
	if err != nil || !found || o.Remaining != 6 || o.Filled != 4 {
		t.Fatalf("Order = %+v, %v, %v", o, found, err)
	}

	c, err := e.CancelOrder(ctx, 0, sell.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	want = []book.Event{{Seq: 5, Timestamp: 3, Kind: book.EventCanceled, OrderID: sell.OrderID, Side: book.Sell, Price: 101, Qty: 6, Reason: book.ReasonUserCancel, LevelSide: book.Sell}}
	if !slices.Equal(c.Events, want) {
		t.Fatalf("cancel events = %+v\nwant %+v", c.Events, want)
	}
	st, found, _ := e.Order(ctx, sell.OrderID)
	if !found || st.State != StateCanceled || st.Reason != book.ReasonUserCancel || st.Filled != 4 || st.Remaining != 0 || st.ClientID != "c-1" {
		t.Fatalf("canceled order status = %+v, %v", st, found)
	}
	if c.Status.State != StateCanceled || c.Status.ID != sell.OrderID {
		t.Fatalf("cancel result status = %+v", c.Status)
	}
}

func TestOrderIDsCarryTheirSymbol(t *testing.T) {
	ctx := context.Background()
	syms := []string{"A", "B", "C"}
	e := newTestEngine(t, Config{Symbols: syms})
	seen := map[book.OrderID]bool{}
	for round := range 3 {
		for i, s := range syms {
			r := mustPlace(t, e, limitOrder(s, book.Buy, 100, 1))
			if symbolIndexOf(r.OrderID) != i || seen[r.OrderID] {
				t.Fatalf("round %d, %s: ID %d has symbol index %d (or repeats)", round, s, r.OrderID, symbolIndexOf(r.OrderID))
			}
			seen[r.OrderID] = true
			if want := uint64(round*len(syms) + i + 1); counterOf(r.OrderID) != want {
				t.Fatalf("ID %d has counter %d, want %d", r.OrderID, counterOf(r.OrderID), want)
			}
		}
	}
	// A cancel of B's order goes to B's book.
	b, _ := e.PlaceOrder(ctx, limitOrder("B", book.Sell, 200, 1))
	c, err := e.CancelOrder(ctx, 0, b.OrderID)
	if err != nil || len(c.Events) != 1 || c.Events[0].Kind != book.EventCanceled {
		t.Fatalf("cancel of B's order: %+v, %v", c, err)
	}
}

func TestInvalidAndUnknownRequests(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}})

	_, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 0))
	var inv *InvalidError
	if !errors.As(err, &inv) || inv.Reason != book.ReasonInvalidQty {
		t.Fatalf("qty 0: err = %v", err)
	}
	if _, err := e.PlaceOrder(ctx, limitOrder("Z", book.Buy, 100, 1)); !errors.Is(err, ErrUnknownSymbol) {
		t.Fatalf("unknown symbol: err = %v", err)
	}
	long := NewOrder{Symbol: "A", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 1, Qty: 1, ClientID: string(make([]byte, MaxClientIDLen+1))}
	if _, err := e.PlaceOrder(ctx, long); !errors.Is(err, ErrClientIDLen) {
		t.Fatalf("long client_id: err = %v", err)
	}
	// Nothing above reached a book: Seq did not move.
	if d, _ := e.Depth(ctx, "A", 1); d.LastSeq != 0 {
		t.Fatalf("LastSeq = %d after rejected requests", d.LastSeq)
	}

	if _, err := e.CancelOrder(ctx, 0, 0); !errors.As(err, &inv) || inv.Reason != book.ReasonInvalidOrderID {
		t.Fatalf("cancel 0: err = %v", err)
	}
	if _, err := e.CancelOrder(ctx, 0, makeOrderID(1, 7)); !errors.Is(err, ErrUnknownOrder) {
		t.Fatalf("cancel with no such symbol index: err = %v", err)
	}
	// IDs the engine cannot have issued never reach a book: counter 0, a
	// counter not reached yet, and a symbol index at or past the last one.
	for _, id := range []book.OrderID{makeOrderID(0, 1), makeOrderID(99, 1), makeOrderID(1, 2)} {
		if _, err := e.CancelOrder(ctx, 0, id); !errors.Is(err, ErrUnknownOrder) {
			t.Fatalf("cancel of never-issued ID %d: err = %v", id, err)
		}
		if _, found, err := e.Order(ctx, id); found || err != nil {
			t.Fatalf("Order of never-issued ID %d: %v, %v", id, found, err)
		}
	}
	if d, _ := e.Depth(ctx, "B", 1); d.LastSeq != 0 {
		t.Fatalf("B's LastSeq = %d after cancels of never-issued IDs", d.LastSeq)
	}
	// An issued ID that is not resting is logged but never reaches its
	// book: no event, and LastSeq stays (D061).
	placed, _ := e.PlaceOrder(ctx, NewOrder{Symbol: "B", Side: book.Buy, Type: book.Limit, TIF: book.IOC, Price: 1, Qty: 1})
	seq := func() uint64 { d, _ := e.Depth(ctx, "B", 1); return d.LastSeq }
	before := seq()
	r, err := e.CancelOrder(ctx, 0, placed.OrderID)
	if !errors.Is(err, ErrOrderFinished) || len(r.Events) != 0 || r.Status.State != StateCanceled {
		t.Fatalf("cancel of its own finished order: %+v, %v", r, err)
	}
	r, err = e.CancelOrder(ctx, 1, placed.OrderID)
	if !errors.Is(err, ErrUnknownOrder) || len(r.Events) != 0 || r.Status != (OrderStatus{}) {
		t.Fatalf("cancel of another account's finished order: %+v, %v", r, err)
	}
	if after := seq(); after != before {
		t.Fatalf("B's LastSeq went from %d to %d on cancels that did not reach the book", before, after)
	}
	if _, err := e.Depth(ctx, "Z", 1); !errors.Is(err, ErrUnknownSymbol) {
		t.Fatalf("depth of unknown symbol: err = %v", err)
	}
}

func TestContextAlreadyDone(t *testing.T) {
	e := newTestEngine(t, Config{Symbols: []string{"A"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 100 { // the result must not depend on select's random choice
		if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1)); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	}
	if d, _ := e.Depth(context.Background(), "A", 1); d.LastSeq != 0 {
		t.Fatalf("a command with a done context was applied (LastSeq %d)", d.LastSeq)
	}
}

// TestConcurrentClients places orders on several symbols from many
// goroutines at once. Each book still sees a gap-free Seq and every ID is
// unique.
func TestConcurrentClients(t *testing.T) { concurrentClients(t, nil) }

// concurrentClients runs the symbols on the cores of pool, if there is one.
func concurrentClients(t *testing.T, pool *spin.Pool) {
	syms := []string{"A", "B", "C", "D"}
	e := newTestEngine(t, Config{Symbols: syms, QueueSize: 16, MaxBatch: 4, Spin: pool})
	const clients, perClient = 8, 200
	var mu sync.Mutex
	results := map[string][]Result{}
	var wg sync.WaitGroup
	for c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range perClient {
				s := syms[(c+i)%len(syms)]
				side := book.Buy
				if i%2 == 0 {
					side = book.Sell
				}
				r, err := e.PlaceOrder(context.Background(), limitOrder(s, side, book.Price(100+i%5), book.Qty(1+i%3)))
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				results[s] = append(results[s], r)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	ids := map[book.OrderID]bool{}
	total := 0
	for _, s := range syms {
		rs := results[s]
		stream(t, rs) // sorts rs by Seq and checks it has no gaps
		for _, r := range rs {
			if ids[r.OrderID] {
				t.Fatalf("ID %d issued twice", r.OrderID)
			}
			ids[r.OrderID] = true
		}
		total += len(rs)
	}
	if total != clients*perClient {
		t.Fatalf("%d results, want %d", total, clients*perClient)
	}
}

// TestCloseDrainsAndRefuses races Close against 50 concurrent orders, 20
// times: every order is either applied or refused with ErrClosed.
func TestCloseDrainsAndRefuses(t *testing.T) {
	for range 20 {
		closeDuringTraffic(t, nil)
	}
}

// closeDuringTraffic runs the symbol on a core of pool, if there is one.
func closeDuringTraffic(t *testing.T, pool *spin.Pool) {
	e := mustNew(t, Config{Symbols: []string{"A"}, QueueSize: 64, DataDir: t.TempDir(), Spin: pool})
	var wg sync.WaitGroup
	var applied, refused int
	var mu sync.Mutex
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, 100, 1))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				applied++
			case errors.Is(err, ErrClosed):
				refused++
			default:
				t.Error(err)
			}
		}()
	}
	mustClose(t, e)
	wg.Wait()
	if applied+refused != 50 {
		t.Fatalf("applied %d + refused %d != 50", applied, refused)
	}
	if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, 100, 1)); !errors.Is(err, ErrClosed) {
		t.Fatalf("after Close: err = %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// A start that fails removes the logs it created: one left behind would
// bind its symbol to the failed attempt's index and reject the corrected
// configuration.
func TestFailedStartRemovesNewLogs(t *testing.T) {
	dir := t.TempDir()
	e := mustNew(t, Config{Symbols: []string{"A", "B"}, DataDir: dir})
	mustClose(t, e)
	if _, err := New(Config{Symbols: []string{"A", "X", "B"}, DataDir: dir}); err == nil {
		t.Fatal("New with B moved to index 2 succeeded")
	}
	for _, path := range []string{logPath(dir, "X"), segPath(dir, "X", 1)} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s after the failed start: %v, want it removed", path, err)
		}
	}
	e = mustNew(t, Config{Symbols: []string{"A", "B", "X"}, DataDir: dir})
	mustClose(t, e)
}

// A symbol whose log name the OS maps to a device, as some Windows
// versions do with NUL.log, is refused; elsewhere such names are symbols.
func TestDeviceNamesAsSymbols(t *testing.T) {
	for _, s := range []string{"CON", "PRN", "AUX", "NUL", "COM1", "LPT1"} {
		e, err := New(Config{Symbols: []string{s}, DataDir: t.TempDir()})
		switch {
		case !filepath.IsLocal(s + ".log"):
			if err == nil {
				mustClose(t, e)
				t.Errorf("New with symbol %s, a device here, succeeded", s)
			}
		case err != nil:
			t.Errorf("New with symbol %s: %v", s, err)
		default:
			mustClose(t, e)
		}
	}
}

func TestDataDirLocked(t *testing.T) {
	dir := t.TempDir()
	e := mustNew(t, Config{Symbols: []string{"A"}, DataDir: dir})
	if _, err := New(Config{Symbols: []string{"A", "B"}, DataDir: dir}); !errors.Is(err, ErrDataDirInUse) {
		t.Fatalf("second New on the directory: %v, want ErrDataDirInUse", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "B.log")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("B.log after the refused start: %v, want none", err)
	}
	mustPlace(t, e, limitOrder("A", book.Buy, 100, 1))
	mustClose(t, e)
	e = mustNew(t, Config{Symbols: []string{"A", "B"}, DataDir: dir})
	mustClose(t, e)
}

// A PlaceOrder after Close must not extend the ID reservation: the
// directory is unlocked by then, and another engine may own the ids file.
func TestNoReservationAfterClose(t *testing.T) {
	dir := t.TempDir()
	e := mustNew(t, Config{Symbols: []string{"A"}, DataDir: dir})
	ctx := context.Background()
	for range idBlock { // invalid orders take IDs without being logged
		if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 0)); err == nil {
			t.Fatal("an order of qty 0 was accepted")
		}
	}
	mustClose(t, e)
	before, err := os.ReadFile(filepath.Join(dir, "ids"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1)); !errors.Is(err, ErrClosed) {
		t.Fatalf("PlaceOrder after Close: %v, want ErrClosed", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "ids")); !slices.Equal(after, before) {
		t.Fatal("a closed engine rewrote the ID reservation")
	}
}

// A failed extension of the ID reservation fails every new order and is
// reported, logged once, until an extension succeeds (D021).
func TestReservationErr(t *testing.T) {
	dir := t.TempDir()
	var logs lockedBuffer
	e := mustNew(t, Config{Symbols: []string{"A"}, DataDir: dir, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
	defer mustClose(t, e)
	ctx := context.Background()
	for range idBlock { // invalid orders take IDs without being logged
		if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 0)); err == nil {
			t.Fatal("an order of qty 0 was accepted")
		}
	}
	if err := e.ReservationErr(); err != nil {
		t.Fatalf("ReservationErr = %v before any failure", err)
	}
	tmp := filepath.Join(dir, "ids.tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil { // the reservation cannot be written
		t.Fatal(err)
	}
	for range 2 {
		if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1)); err == nil {
			t.Fatal("an order was accepted beyond the reservation")
		}
	}
	if err := e.ReservationErr(); err == nil {
		t.Fatal("ReservationErr = nil while reserving fails")
	}
	if errs := logRecords(t, logs.String(), slog.LevelError); len(errs) != 1 {
		t.Fatalf("error logs = %v, want one", errs)
	}
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 100, 1)); err != nil {
		t.Fatalf("PlaceOrder once reserving works again: %v", err)
	}
	if err := e.ReservationErr(); err != nil {
		t.Fatalf("ReservationErr = %v after a reservation succeeded", err)
	}
}
