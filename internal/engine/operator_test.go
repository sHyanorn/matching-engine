package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// TestSettledTradesHaveBothAccounts: random traffic of three accounts, with
// a restart from snapshots after each part. An operator that asks for the
// trades after the last one it has gets every trade once, with the accounts
// that placed the two orders and how much of each was filled so far.
func TestSettledTradesHaveBothAccounts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 64 << 10}
	gen := newTraffic("A", 0, layout16, 5)
	owner, filled := make(map[book.OrderID]Account), make(map[book.OrderID]book.Qty)
	var made, got []Trade
	for range 4 {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if page, err := e.SettledTrades(ctx, "A", 0, len(made)+1, 0); err != nil || !slices.Equal(page.Trades, made) {
			t.Fatalf("after a start: %d trades, %v; want the %d made, with their accounts", len(page.Trades), err, len(made))
		}
		if err := gen.watch(e); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			results, err := gen.send(e, 1000)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range results {
				owner[r.OrderID] = r.Status.Account()
			}
			for _, tr := range tradesOf(results) {
				tr.TakerAccount, tr.MakerAccount = owner[tr.Taker], owner[tr.Maker]
				filled[tr.Taker] += tr.Qty
				filled[tr.Maker] += tr.Qty
				tr.TakerFilled, tr.MakerFilled = filled[tr.Taker], filled[tr.Maker]
				made = append(made, tr)
			}
			for len(got) < len(made)-10 { // the rest after a restart
				page, err := e.SettledTrades(ctx, "A", uint64(len(got)), 200, 0)
				if err != nil || page.Last != uint64(len(made)) || page.Oldest != 1 {
					t.Fatalf("trades after %d of %d: last %d, oldest %d, %v", len(got), len(made), page.Last, page.Oldest, err)
				}
				got = append(got, page.Trades...)
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
	if len(got) < 1000 || !slices.Equal(got, made[:len(got)]) {
		t.Fatalf("%d trades of %d, other than those made", len(got), len(made))
	}
}

// v021 is what the engine of testdata/v021 said before it stopped, and those
// of testdata/v040 and v050.
type v021 struct {
	Trades map[string][][7]uint64 // ID, price, qty, taker, maker, their accounts
	Books  map[string]struct {
		Seq        uint64
		Bids, Asks [][3]uint64 // price, qty, orders
	}
	Open map[Account][][4]any // order ID, filled, remaining, client_id
	// Refused, of v050 only: account, order ID, price and quantity of each open
	// order's last amend that was refused, and its number.
	Refused [][5]uint64
	Places  map[Account]map[string]Place // of v050 only
}

// v021Dir is a copy of testdata/v021. v0.2.1 made it with segments of 2,400
// bytes, from random orders and cancels of accounts 1 to 3, some of which
// traded with themselves. BTC-USD and ETH-USD have a snapshot and a segment
// after it, and SOL-USD never had an order.
func v021Dir(t *testing.T) (dir string, said v021) {
	t.Helper()
	return sampleDir(t, "v021")
}

// sampleDir is a copy of testdata/name, and what name.json says of it.
func sampleDir(t *testing.T, name string) (dir string, said v021) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &said); err != nil {
		t.Fatal(err)
	}
	return copyDir(t, filepath.Join("testdata", name)), said
}

// v021Symbols are the symbols of testdata/v021.
var v021Symbols = []string{"BTC-USD", "ETH-USD", "SOL-USD"}

// checkV021 compares the books, each account's open orders and every trade
// with its accounts with what the engine of the earlier version said.
func checkV021(t *testing.T, label string, e *Engine, said v021) {
	t.Helper()
	ctx := context.Background()
	for _, s := range v021Symbols {
		var got [][7]uint64
		page, err := e.SettledTrades(ctx, s, 0, 1000, 0)
		for _, tr := range page.Trades {
			got = append(got, [7]uint64{tr.ID, uint64(tr.Price), uint64(tr.Qty), uint64(tr.Taker), uint64(tr.Maker), uint64(tr.TakerAccount), uint64(tr.MakerAccount)})
		}
		if err != nil || !slices.Equal(got, said.Trades[s]) {
			t.Errorf("%s: %s has trades %v, %v; it made %v", label, s, got, err, said.Trades[s])
		}
		d, err := e.Depth(ctx, s, 1000)
		levels := func(ls []book.Level) (l [][3]uint64) {
			for _, v := range ls {
				l = append(l, [3]uint64{uint64(v.Price), uint64(v.Qty), uint64(v.Orders)})
			}
			return l
		}
		if want := said.Books[s]; err != nil || d.LastSeq != want.Seq || !slices.Equal(levels(d.Bids), want.Bids) || !slices.Equal(levels(d.Asks), want.Asks) {
			t.Errorf("%s: %s has the book %+v, %v; it had %+v", label, s, d, err, want)
		}
		// A stop price is compared with the last trade, also with one of a
		// snapshot that does not name it.
		var last uint64
		if n := len(got); n > 0 {
			last = got[n-1][1]
		}
		m := e.bySymbol[s]
		if p, err := read(ctx, e, m, m.book.LastPrice); err != nil || uint64(p) != last {
			t.Errorf("%s: the last trade of %s was at %d, %v; want %d", label, s, p, err, last)
		}
	}
	for a, want := range said.Open {
		open, _, err := e.OpenOrders(ctx, a, "", "", 0, 1000)
		var got [][4]any
		for _, o := range open {
			got = append(got, [4]any{float64(o.ID), float64(o.Filled), float64(o.Remaining), o.ClientID})
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: account %d has the open orders %v, %v; it had %v", label, a, got, err, want)
		}
	}
}

// TestOpensV021 opens a data directory of v0.2.1, twice, and finds in it what
// v0.2.1 said. The operator gets the trades with both accounts, those of
// the snapshot too, which holds none. The first start changes no file that
// holds an order: each symbol goes on in a segment of this version, whose
// header v0.2.1 refuses, and only a segment that holds no record, as that of
// SOL-USD, is replaced by one of the same name.
func TestOpensV021(t *testing.T) { opensSample(t, "v021") }

// TestOpensV040 does the same with a data directory of v0.4.0, which made it
// as v0.2.1 made its own, with segments of 6,000 bytes. BTC-USD and ETH-USD
// have a snapshot of version 3 and a segment after it, and ETH-USD is halted. The orders of v0.4.0 can then be amended, and one with
// a client_id still answers to what it was placed with.
func TestOpensV040(t *testing.T) {
	ctx := context.Background()
	cfg := opensSample(t, "v040")
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if e.Halted("BTC-USD") || !e.Halted("ETH-USD") {
		t.Errorf("halted: BTC-USD %v, ETH-USD %v; want only ETH-USD", e.Halted("BTC-USD"), e.Halted("ETH-USD"))
	}
	if err := e.Halt(ctx, "ETH-USD", false); err != nil {
		t.Fatal(err)
	}
	amended := map[book.OrderID]OrderStatus{}
	for a := Account(1); a <= 3; a++ {
		open, _, err := e.OpenOrders(ctx, a, "", "", 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range open {
			if o.Amends != 0 {
				t.Errorf("order %d of v0.4.0 has %d amends", o.ID, o.Amends)
			}
			res, err := e.AmendOrder(ctx, Amend{a, o.ID, o.Price, o.Qty + 1, 1, 0})
			if err != nil {
				t.Fatal(err)
			}
			amended[o.ID] = res.Status
			if o.ClientID == "" {
				continue
			}
			again, err := e.PlaceOrder(ctx, NewOrder{a, o.Symbol, o.Side, o.Type, o.TIF, o.Price, o.Qty, o.ClientID, 0})
			if err != nil || again.OrderID != o.ID {
				t.Errorf("%q placed again: order %d, %v; want %d", o.ClientID, again.OrderID, err, o.ID)
			}
		}
	}
	if len(amended) < 10 {
		t.Fatalf("%d orders amended", len(amended))
	}
	mustClose(t, e)
	if e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	for id, want := range amended {
		if st, _, err := e.Order(ctx, id); err != nil || st != want {
			t.Errorf("after a restart order %d is %+v, %v; want %+v", id, st, err, want)
		}
	}
}

// TestOpensV050 does the same with a data directory of commit 7c320c8, which is
// to be v0.5.0. Its log is version 6 and its snapshots version 4, and hold
// amends, some of them refused, and post-only orders. Those refused are refused
// again, with the reason that the snapshot does not tell, each account goes on
// from the place it had, and the orders of both versions meet: a trade with
// one of v0.5.0 triggers a stop order.
func TestOpensV050(t *testing.T) {
	ctx := context.Background()
	cfg := opensSample(t, "v050")
	_, said := sampleDir(t, "v050")
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	if len(said.Refused) < 5 {
		t.Fatalf("%d refused amends", len(said.Refused))
	}
	for _, r := range said.Refused {
		again := Amend{Account(r[0]), book.OrderID(r[1]), book.Price(r[2]), book.Qty(r[3]), uint32(r[4]), 0}
		if _, err := e.AmendOrder(ctx, again); !errors.Is(err, ErrWouldTrade) {
			t.Errorf("%+v sent again: %v, want %v", again, err, ErrWouldTrade)
		}
	}
	for a, want := range said.Places {
		if places, _ := follow(t, e, a, nil, false).Places(); !maps.Equal(places, want) {
			t.Errorf("account %d is at %+v, want %+v", a, places, want)
		}
	}
	asks := said.Books["BTC-USD"].Asks
	stop := NewOrder{Account: 9, Symbol: "BTC-USD", Side: book.Buy, Type: book.Market, TIF: book.IOC, Qty: 1, StopPrice: book.Price(asks[0][0])}
	parked, err := e.PlaceOrder(ctx, stop)
	if err != nil || parked.Status.State != StateParked {
		t.Fatalf("%+v: %+v, %v", stop, parked, err)
	}
	place1(t, e, 8, "BTC-USD", book.Buy, stop.StopPrice, 1)
	if st, _, err := e.Order(ctx, parked.OrderID); err != nil || st.State != StateFilled {
		t.Errorf("after a trade at its stop price the order is %+v, %v", st, err)
	}
}

// opensSample is TestOpensV021 for testdata/name. It returns what the engine
// ran with.
func opensSample(t *testing.T, name string) Config {
	dir, said := sampleDir(t, name)
	before := dirContents(t, dir)
	cfg := Config{Symbols: v021Symbols, DataDir: dir}
	keepSegments(&cfg)
	for start := range 2 {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		checkV021(t, fmt.Sprintf("start %d", start), e, said)
		mustClose(t, e)
	}
	after := dirContents(t, dir)
	for name, b := range before {
		empty := filepath.Ext(name) == ".seg" && len(b) < minRecordSize // only a header
		if name != "ids" && !empty && after[name] != b {
			t.Errorf("%s changed", name)
		}
	}
	files, err := scanDir(dir, v021Symbols)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range v021Symbols {
		segs := files[i].segs
		last := segs[len(segs)-1]
		if got := after[filepath.Base(segPath("", s, last))]; got != string(appendSegHeader(nil, s, i, layout16, last)) {
			t.Errorf("%s: the last segment is %x, want one of version %d with no record", s, got, logVersion)
		}
	}
	return cfg
}

// TestCrashWhileUpgradingV021: the state a crash leaves after each step of
// the first start on a data directory of v0.2.1 opens with what v0.2.1 said,
// and so does a backup of it. A copy of it that lacks a segment is refused
// (D081), unless the segment is the new one after the last, which is empty.
// The states of the snapshots that follow are only opened.
func TestCrashWhileUpgradingV021(t *testing.T) {
	dir, said := v021Dir(t)
	before := dirContents(t, dir)
	// Opened through an os.Root a file can be renamed on Windows too, as
	// another symbol may do while this one's state is copied.
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }() // only read from
	var mu sync.Mutex
	states := map[string]string{}
	e, err := New(Config{Symbols: v021Symbols, DataDir: dir, trace: func(op, name string) {
		mu.Lock()
		defer mu.Unlock()
		state := t.TempDir()
		states[fmt.Sprintf("%d %s %s", len(states), op, name)] = state
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Error(err)
		}
		for _, f := range entries {
			if f.Name() == "LOCK" {
				continue // Windows lets nobody read it while the engine runs
			}
			b, err := root.ReadFile(f.Name())
			if errors.Is(err, fs.ErrNotExist) {
				continue // another symbol has renamed or removed it since
			}
			if err = errors.Join(err, os.WriteFile(filepath.Join(state, f.Name()), b, 0o644)); err != nil {
				t.Error(err)
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitSnapshots(t, e)
	mustClose(t, e)
	refused := 0
	for step, state := range states {
		checkBackupV021(t, "backup after "+step, state, said)
		files := dirContents(t, state)
		snapshots := false
		for name := range files {
			snapshots = snapshots || strings.Contains(name, ".snap") && before[name] == ""
		}
		for name := range files {
			if filepath.Ext(name) != ".seg" || snapshots {
				continue
			}
			without := maps.Clone(files)
			delete(without, name)
			e, err := New(Config{Symbols: v021Symbols, DataDir: writeDir(t, without)})
			if isOld := before[name] != ""; isOld != errors.Is(err, ErrCorruptLog) {
				t.Errorf("after %s, without %s: %v", step, name, err)
			} else if isOld {
				refused++
			}
			if err == nil {
				checkV021(t, "after "+step+", without "+name, e, said)
				mustClose(t, e)
			}
		}
		e, err := New(Config{Symbols: v021Symbols, DataDir: state})
		if err != nil {
			t.Errorf("after %s: %v", step, err)
			continue
		}
		checkV021(t, "after "+step, e, said)
		mustClose(t, e)
	}
	// SOL-USD has no record to fsync.
	if refused != (3+3+2)*3 {
		t.Errorf("%d steps, %d copies refused; want three after each fsync, new segment and directory fsync", len(states), refused)
	}
}

// TestFailedStartLeavesV021: a start that fails while it begins the new
// segments takes them back, so that v0.2.1 can open the directory as before.
func TestFailedStartLeavesV021(t *testing.T) {
	dir, _ := v021Dir(t)
	before := dirContents(t, dir)
	last := filepath.Base(segPath("", "ETH-USD", 0x2e))
	_, err := New(Config{Symbols: v021Symbols, DataDir: dir, trace: func(op, name string) {
		if op == "fsync" && name == last {
			// The new segment's temporary file cannot be written.
			records := segmentRecords(t, filepath.Join(dir, last), "ETH-USD", 1, 0x2e)
			if err := os.Mkdir(segPath(dir, "ETH-USD", 0x2e+records)+".tmp", 0o755); err != nil {
				t.Error(err)
			}
		}
	}})
	if !errors.Is(err, ErrLogFailed) {
		t.Fatalf("New: %v, want a failure to begin a segment", err)
	}
	after := dirContents(t, dir)
	// The reservation of order IDs only grows.
	delete(before, "ids")
	delete(after, "ids")
	delete(after, "LOCK")
	if !maps.Equal(after, before) {
		t.Fatalf("the failed start left %v, want %v as they were", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
}

// TestSnapshotVersion2TradeOfForgottenOrder: a trade of a version 2 snapshot
// has no accounts if one of its orders is no longer remembered. The
// operator is refused it and every one before it, and gets those after it.
func TestSnapshotVersion2TradeOfForgottenOrder(t *testing.T) {
	dir, _ := v021Dir(t)
	path := filepath.Join(dir, "BTC-USD.000000000000008b.snap")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The trades end the snapshot, before its checksum: change the maker of
	// one to order 131072, whose counter went to an order on ETH-USD.
	const forgotten = 40
	last := int(binary.LittleEndian.Uint64(b[len(snapMagic)+6+len("BTC-USD")+8+8+4+8:]))
	at := len(b) - 4 - (last-forgotten+1)*snapTradeSize + 8 + 8 + 1 + 8
	binary.LittleEndian.PutUint64(b[at:], 2<<16)
	binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.Checksum(b[:len(b)-4], castagnoli))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for start := range 2 {
		e, err := New(Config{Symbols: []string{"BTC-USD", "ETH-USD", "SOL-USD"}, DataDir: dir, SegmentSize: 200, SyncInterval: -1})
		if err != nil {
			t.Fatal(err)
		}
		var dropped *TradesDroppedError
		if _, err := e.SettledTrades(ctx, "BTC-USD", forgotten-1, 10, 0); !errors.As(err, &dropped) || dropped.Oldest != forgotten+1 {
			t.Errorf("start %d: trades after %d: %v, want them refused and %d the oldest", start, forgotten-1, err, forgotten+1)
		}
		page, err := e.SettledTrades(ctx, "BTC-USD", forgotten, 1, 0)
		if err != nil || page.Oldest != forgotten+1 || len(page.Trades) != 1 || page.Trades[0].TakerAccount == 0 || page.Trades[0].MakerAccount == 0 {
			t.Errorf("start %d: the trade after %d: %+v, %v", start, forgotten, page, err)
		}
		if got, _, err := e.Trades(ctx, "BTC-USD", 0, 1000); err != nil || len(got) < 76 {
			t.Errorf("start %d: %d trades without the accounts, %v; want all", start, len(got), err)
		}
		for i := range 8 { // a snapshot of version 3 follows
			if _, err := e.PlaceOrder(ctx, limitOrder("BTC-USD", book.Buy, 1, book.Qty(i+1))); err != nil {
				t.Fatal(err)
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
}

// TestSettledTradesWaitForDisk holds the fsyncs of a log and checks that an
// operator is told of a trade only once one that covers it has ended, while
// its buyer and seller have been answered: for a new trade, and for one an
// engine replays that was killed before an fsync.
func TestSettledTradesWaitForDisk(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Millisecond}
	for _, start := range []string{"new", "replayed"} {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		held := &faultyLog{limit: -1, stall: make(chan struct{}), syncing: make(chan struct{})}
		if start == "new" {
			injectFault(e, held)
			for i, side := range []book.Side{book.Sell, book.Buy} {
				o := limitOrder("A", side, 100, 1)
				o.Account = Account(i + 1)
				if r, err := e.PlaceOrder(ctx, o); err != nil || r.FirstTrade != uint64(i) {
					t.Fatalf("order %d: trade %d, %v", i, r.FirstTrade, err)
				}
			}
		}
		type answer struct {
			SettledTrades
			err error
		}
		got := make(chan answer, 1)
		go func() {
			page, err := e.SettledTrades(ctx, "A", 0, 10, 0)
			got <- answer{page, err}
		}()
		if start == "new" {
			<-held.syncing
			select {
			case a := <-got:
				t.Fatalf("the operator got %+v before the fsync ended", a)
			case <-time.After(50 * time.Millisecond):
			}
			close(held.stall)
		}
		if a := <-got; a.err != nil || len(a.Trades) != 1 || a.Trades[0].TakerAccount != 2 || a.Trades[0].MakerAccount != 1 {
			t.Fatalf("%s: the operator got %+v", start, a)
		}
		mustClose(t, e)
	}
	// Records replayed count as on disk: New has put the files there before.
	l, _, err := openLog(cfg.DataDir, "A", 0, layout16, 0, []uint64{1}, false, cfg, make(chan struct{}, 1), func(logRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := l.close(); err != nil || l.synced.n != 2 {
		t.Fatalf("%d records count as on disk, %v; want 2", l.synced.n, err)
	}
}

// TestSettledTradesWaitForATrade: with nothing after the last trade the
// operator waits, gets the next trade as it is made, and an empty answer if
// none comes in time. A failed log ends the wait of one whose trades may
// not be on disk.
func TestSettledTradesWaitForATrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := newTestEngine(t, Config{Symbols: []string{"A"}})
	if page, err := e.SettledTrades(ctx, "A", 0, 10, 20*time.Millisecond); err != nil || len(page.Trades) != 0 || page.Last != 0 || page.Oldest != 1 {
		t.Fatalf("without a trade: %+v, %v; want none", page, err)
	}
	place := func(e *Engine, side book.Side) {
		if _, err := e.PlaceOrder(ctx, limitOrder("A", side, 100, 1)); err != nil {
			t.Error(err)
		}
	}
	place(e, book.Sell)
	time.AfterFunc(20*time.Millisecond, func() { place(e, book.Buy) })
	page, err := e.SettledTrades(ctx, "A", 0, 10, time.Minute)
	if err != nil || len(page.Trades) != 1 || page.Trades[0].ID != 1 {
		t.Fatalf("%+v, %v; want trade 1 as it is made", page, err)
	}
	if _, err := e.SettledTrades(ctx, "A", 2, 10, time.Minute); !errors.Is(err, ErrUnknownTrade) {
		t.Fatalf("trades after 2 of 1: %v, want ErrUnknownTrade", err)
	}
	if _, err := e.SettledTrades(ctx, "B", 0, 10, 0); !errors.Is(err, ErrUnknownSymbol) {
		t.Fatalf("trades of B: %v, want ErrUnknownSymbol", err)
	}

	failing, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	FailSyncs(failing)
	place(failing, book.Sell)
	place(failing, book.Buy)
	if page, err := failing.SettledTrades(ctx, "A", 0, 10, time.Minute); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("a trade whose fsync failed: %+v, %v; want ErrLogFailed", page, err)
	}
	if err := failing.Close(); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("Close: %v, want the log's failure", err)
	}
}

// TestNextNamedAfterFsync: a start that names a next segment a crash left
// fsyncs the segment before it first. The records there may be only in the
// system's cache, and once a segment follows them a torn one is damage.
func TestNextNamedAfterFsync(t *testing.T) {
	var st steps
	dir := t.TempDir()
	order := func(n uint64) logRecord {
		return logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(n, 0), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}}
	}
	for path, b := range map[string][]byte{
		logPath(dir, "A"):    appendHeader(nil, "A", 0, layout16),
		segPath(dir, "A", 1): appendRecord(appendSegHeader(nil, "A", 0, layout16, 1), order(1)),
		nextPath(dir, "A"):   appendRecord(appendSegHeader(nil, "A", 0, layout16, 2), order(2)),
	} {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(Config{Symbols: []string{"A"}, DataDir: dir, trace: st.trace})
	if err != nil {
		t.Fatal(err)
	}
	got := st.take()
	mustClose(t, e)
	first, next := filepath.Base(segPath("", "A", 1)), filepath.Base(segPath("", "A", 2))
	if want := []string{"fsync " + first, "rename " + next, "syncdir " + filepath.Base(dir)}; len(got) < 3 || !slices.Equal(got[:3], want) {
		t.Fatalf("steps %q, want them to begin with %q", got, want)
	}
}

// TestSyncAfterAFailedOne: an fsync that succeeds after one that failed
// says nothing of the records the failed one lost, so they never count as on
// disk, neither while the engine runs nor after Close.
func TestSyncAfterAFailedOne(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	file := &faultyLog{limit: -1}
	file.failOnce.Store(true)
	injectFault(e, file)
	if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Sell, 100, 1)); err != nil {
		t.Fatal(err)
	}
	l := e.markets[0].log
	for range 2 {
		l.turn()
	}
	if l.err() == nil {
		t.Fatal("no fsync failed")
	}
	if err := e.Close(); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("Close: %v, want the log's failure", err)
	}
	if l.synced.n != 0 {
		t.Fatalf("%d records count as on disk", l.synced.n)
	}
}

// TestCancelOpen: random traffic of three accounts on two symbols, then the
// operator's cancels of an account on a symbol, of a symbol and of an
// account. Each cancels exactly the orders named that are open, with reason
// operator_cancel and what they had filled, and leaves every other as it
// was. A restart, from snapshots and from every record, has the same state.
func TestCancelOpen(t *testing.T) {
	ctx := context.Background()
	symbols := []string{"A", "B"}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 16 << 10}
	keepSegments(&cfg)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	gens := []*traffic{newTraffic("A", 0, layout16, 21), newTraffic("B", 1, layout16, 22)}
	openNow := func() (open []OrderStatus) {
		for a := Account(1); a <= 3; a++ {
			page, _, err := e.OpenOrders(ctx, a, "", "", 0, 100_000)
			if err != nil {
				t.Fatal(err)
			}
			open = append(open, page...)
		}
		return open
	}
	for _, c := range []struct {
		account Account
		symbol  string
	}{{2, "A"}, {0, "B"}, {1, ""}, {9, "A"}, {3, "A"}} {
		for i, g := range gens {
			if _, err := g.send(e, 1000); err != nil {
				t.Fatal(err)
			}
			for n := range 3 * (cancelPage + 50) { // far from the others, more than a page for each account
				o := limitOrder(symbols[i], book.Buy, 1, 1)
				o.Account = Account(1 + n%3)
				if _, err := e.PlaceOrder(ctx, o); err != nil {
					t.Fatal(err)
				}
			}
		}
		before := openNow()
		n, err := e.CancelOpen(ctx, c.account, c.symbol)
		if err != nil {
			t.Fatal(err)
		}
		var kept []OrderStatus
		for _, o := range before {
			if (c.account != 0 && o.Account() != c.account) || (c.symbol != "" && o.Symbol != c.symbol) {
				kept = append(kept, o)
				continue
			}
			n--
			want := o
			want.State, want.Reason, want.Remaining = StateCanceled, book.ReasonOperatorCancel, 0
			if got, ok, err := e.Order(ctx, o.ID); err != nil || !ok || got != want {
				t.Fatalf("cancel of account %d on %q: order %+v, %v, %v; want %+v", c.account, c.symbol, got, ok, err, want)
			}
		}
		if after := openNow(); !slices.Equal(after, kept) || n != 0 {
			t.Fatalf("cancel of account %d on %q: %d orders open, want the %d others of %d; its count is off by %d", c.account, c.symbol, len(after), len(kept), len(before), n)
		}
		if c.account != 9 && len(before)-len(kept) <= cancelPage {
			t.Fatalf("cancel of account %d on %q: only %d of %d orders", c.account, c.symbol, len(before)-len(kept), len(before))
		}
	}
	if _, err := e.CancelOpen(ctx, 1, "C"); !errors.Is(err, ErrUnknownSymbol) {
		t.Fatalf("cancel on an unknown symbol: %v", err)
	}
	waitSnapshots(t, e)
	st := closeAndDump(t, e, cfg.DataDir, make([][]book.Event, 2))
	if diff := differing(symbols, scaleState{dumps: st.dumps, events: st.events, logs: st.logs}, scaleState{dumps: replayScale(t, cfg).dumps, events: st.events, logs: st.logs}); len(diff) > 0 {
		t.Errorf("a restart from snapshots differs on %v", diff)
	}
	removeSnapshots(t, cfg.DataDir)
	for i, d := range replayScale(t, cfg).dumps {
		if !bytes.Equal(d, st.dumps[i]) {
			t.Errorf("a replay of every record differs on %s", symbols[i])
		}
	}
}

// TestCancelOpenLeavesLaterOrders: an order placed after the operator's
// cancel was called stays, though some of the cancels follow it, on its symbol
// and on one that the cancel comes to later. Otherwise an account that goes on
// placing orders could hold the cancel up.
func TestCancelOpenLeavesLaterOrders(t *testing.T) {
	ctx := context.Background()
	const early = cancelPage + 10
	g := testclock.New(nil)
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}, Clock: g.Now})
	o := limitOrder("A", book.Buy, 100, 1)
	o.Account = 1
	onB := o
	onB.Symbol = "B"
	for range early {
		if _, err := e.PlaceOrder(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	stalled, release := g.Stall()
	type answer struct {
		n   int
		err error
	}
	got := make(chan answer, 1)
	go func() {
		n, err := e.CancelOpen(ctx, 1, "")
		got <- answer{n, err}
	}()
	<-stalled // on the first cancel
	replies := make(cancelReplies, 1)
	late, err := e.SendOrder(replies, 0, o)
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.PlaceOrder(ctx, onB)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if a := <-got; a.err != nil || a.n != early {
		t.Fatalf("%d canceled, %v; want the %d open before", a.n, a.err, early)
	}
	open, _, err := e.OpenOrders(ctx, 1, "", "", 0, 10)
	if err != nil || len(open) != 2 || open[0].ID != late || open[1].ID != other.OrderID {
		t.Fatalf("open orders %+v, %v; want the later ones, %d and %d", open, err, late, other.OrderID)
	}
}

// TestCancelOpenWaitsForDisk: the operator is answered once the cancels are
// on disk, though the queue holds one request and refuses other commands.
func TestCancelOpenWaitsForDisk(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, Config{Symbols: []string{"A"}, QueueSize: 1, SyncInterval: 50 * time.Millisecond})
	held := &faultyLog{limit: -1, stall: make(chan struct{}), syncing: make(chan struct{})}
	injectFault(e, held)
	o := limitOrder("A", book.Buy, 100, 1)
	o.Account = 1
	for range 100 {
		if _, err := e.PlaceOrder(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	got := make(chan error, 1)
	go func() {
		n, err := e.CancelOpen(ctx, 1, "A")
		if n != 100 {
			err = fmt.Errorf("%d canceled, want 100: %w", n, err)
		}
		got <- err
	}()
	<-held.syncing
	select {
	case err := <-got:
		close(held.stall)
		t.Fatalf("answered before the fsync ended: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(held.stall)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}

// TestCancelOpenFails: a failed log ends the operator's cancel with an error
// and the number canceled.
func TestCancelOpenFails(t *testing.T) {
	ctx := context.Background()
	e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	injectFault(e, &faultyLog{limit: 500*recordSize + 100*recordSize + 7})
	for range 500 {
		o := limitOrder("A", book.Buy, 100, 1)
		o.Account = 1
		if _, err := e.PlaceOrder(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := e.CancelOpen(ctx, 1, ""); !errors.Is(err, ErrLogFailed) || n != 100 {
		t.Fatalf("%d canceled, %v; want the 100 whose records fit and the log's failure", n, err)
	}
	if err := e.Close(); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("Close: %v", err)
	}
	if _, err := e.CancelOpen(ctx, 1, "A"); !errors.Is(err, ErrClosed) {
		t.Fatalf("after Close: %v, want ErrClosed", err)
	}
}

// TestHalt: a halted symbol refuses new orders of every kind and lets
// cancels through, its own and the operator's, while other symbols trade. A
// retry finds the order placed before the halt, and an order refused in a
// halt has not used its client_id up. Refused orders leave no event and no
// record, so the book's Seq does not move. Restarts, from the log and from
// snapshots, keep the symbol halted until it is resumed. Subscribers are
// told of each change once.
func TestHalt(t *testing.T) {
	ctx := context.Background()
	var logs lockedBuffer
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	order := func(symbol, id string, qty book.Qty) NewOrder {
		o := limitOrder(symbol, book.Buy, 100, qty)
		o.Account, o.ClientID = 1, id
		return o
	}
	place := func(o NewOrder) Result {
		t.Helper()
		r, err := e.PlaceOrder(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first, second := place(order("A", "a-1", 5)), place(order("A", "a-2", 5))
	sub, err := e.Subscribe(ctx, "A", 100, 10)
	if err != nil || sub.Snapshot.Halted {
		t.Fatalf("subscribe before the halt: halted %v, %v", sub.Snapshot.Halted, err)
	}
	halt := func(halt bool) {
		t.Helper()
		if err := e.Halt(ctx, "A", halt); err != nil || e.Halted("A") != halt || e.Halted("B") {
			t.Fatalf("Halt(%v): %v; A halted %v, B halted %v", halt, err, e.Halted("A"), e.Halted("B"))
		}
	}
	halt(true)
	halt(true) // again, which changes nothing
	refused := func(label string) {
		t.Helper()
		before, err := e.Depth(ctx, "A", 10)
		if err != nil || !before.Halted || !e.Halted("A") {
			t.Fatalf("%s: depth says halted %v, Halted %v, %v", label, before.Halted, e.Halted("A"), err)
		}
		for _, o := range []NewOrder{
			order("A", "", 1), order("A", "a-3", 1),
			{Account: 1, Symbol: "A", Side: book.Sell, Type: book.Market, TIF: book.IOC, Qty: 1},
			{Account: 1, Symbol: "A", Side: book.Sell, Type: book.Limit, TIF: book.FOK, Price: 100, Qty: 1},
		} {
			if r, err := e.PlaceOrder(ctx, o); !errors.Is(err, ErrHalted) || len(r.Events) > 0 {
				t.Fatalf("%s: order %+v: %+v, %v; want ErrHalted", label, o, r, err)
			}
		}
		if r, err := e.PlaceOrder(ctx, order("A", "a-1", 5)); err != nil || r.OrderID != first.OrderID || len(r.Events) != 0 {
			t.Fatalf("%s: the retry of a-1: %+v, %v; want order %d", label, r, err, first.OrderID)
		}
		if _, err := e.PlaceOrder(ctx, order("A", "a-1", 6)); !errors.Is(err, ErrClientIDReused) {
			t.Fatalf("%s: a-1 with another quantity: %v, want ErrClientIDReused", label, err)
		}
		if after, err := e.Depth(ctx, "A", 10); err != nil || after.LastSeq != before.LastSeq {
			t.Fatalf("%s: the refused orders moved Seq from %d to %d, %v", label, before.LastSeq, after.LastSeq, err)
		}
		place(order("B", "", 1))
	}
	refused("halted")
	if r, err := e.CancelOrder(ctx, 1, second.OrderID); err != nil || r.Status.State != StateCanceled {
		t.Fatalf("cancel in the halt: %+v, %v", r.Status, err)
	}
	sub.Close()
	var told []string
	for u := range sub.C {
		told = append(told, fmt.Sprintf("%d events, halted %v, resumed %v", len(u.Events), u.Halted, u.Resumed))
	}
	if want := []string{"0 events, halted true, resumed false", "1 events, halted false, resumed false"}; !slices.Equal(told, want) {
		t.Fatalf("the subscriber was told %q, want %q", told, want)
	}
	mustClose(t, e)

	// Once from the log and, in segments of one or two records, from
	// snapshots.
	for start := range 4 {
		if start == 1 {
			cfg.SegmentSize = minSegmentSize(cfg.Symbols)
			cfg.SyncInterval = -1
		}
		if e, err = New(cfg); err != nil {
			t.Fatal(err)
		}
		refused(fmt.Sprintf("start %d", start))
		// Each cancel is a record, though it finds no order.
		for range 3 {
			if _, err := e.CancelOrder(ctx, 9, first.OrderID); !errors.Is(err, ErrUnknownOrder) {
				t.Fatal(err)
			}
		}
		waitSnapshots(t, e)
		if start < 3 {
			mustClose(t, e)
		}
	}
	if n := strings.Count(logs.String(), "symbols=[A]"); n != 4 {
		t.Fatalf("%d of 4 starts logged that A is halted:\n%s", n, logs.String())
	}
	if files, err := scanDir(cfg.DataDir, cfg.Symbols); err != nil || len(files[0].snaps) != 1 {
		t.Fatalf("snapshots %v, %v; want one", files[0].snaps, err)
	}
	if n, err := e.CancelOpen(ctx, 0, "A"); err != nil || n != 1 {
		t.Fatalf("the operator's cancel in the halt: %d, %v", n, err)
	}
	halt(false)
	if r := place(order("A", "a-3", 1)); len(r.Events) == 0 {
		t.Fatal("a-3, refused in the halt, names an order")
	}
	mustClose(t, e)
	if e, err = New(cfg); err != nil || e.Halted("A") {
		t.Fatalf("a start after the resumption: halted %v, %v", err == nil && e.Halted("A"), err)
	}
	if err := e.Halt(ctx, "C", true); !errors.Is(err, ErrUnknownSymbol) {
		t.Fatalf("Halt on an unknown symbol: %v", err)
	}
	mustClose(t, e)
}

// TestHaltWithinABatch: orders taken from the queue together with a halt or
// a resumption are judged by their place in the queue.
func TestHaltWithinABatch(t *testing.T) {
	ctx := context.Background()
	g := testclock.New(nil)
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), Clock: g.Now}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.ReleaseAll)
	stalled, release := g.Stall()
	replies := make(cancelReplies, 10)
	order := func() {
		if _, err := e.SendOrder(replies, 0, limitOrder("A", book.Buy, 100, 1)); err != nil {
			t.Fatal(err)
		}
	}
	order()
	<-stalled // the first order is a batch of its own
	m := e.markets[0]
	done := make(chan error, 2)
	change := func(halt bool) {
		n := len(m.in)
		go func() { done <- e.Halt(ctx, "A", halt) }()
		waitFor(t, "the halt to be queued", func() bool { return len(m.in) > n })
	}
	want := []error{nil, nil, ErrHalted, ErrHalted, nil}
	for i := range 4 {
		switch i {
		case 1:
			change(true)
		case 3:
			change(false)
		}
		order()
	}
	release()
	for i, w := range want {
		if r := <-replies; !errors.Is(r.Err, w) || (w == nil) != (len(r.Events) > 0) {
			t.Errorf("order %d: %d events, %v; want %v", i, len(r.Events), r.Err, w)
		}
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	mustClose(t, e)
}

// TestHaltOnAFailedLog: a halt whose fsync fails is answered with the failure
// and is in effect all the same, also after a restart that finds it.
func TestHaltOnAFailedLog(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir()}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	injectFault(e, &faultyLog{limit: -1, syncErr: errInjected})
	if err := e.Halt(context.Background(), "A", true); !errors.Is(err, ErrLogFailed) || !e.Halted("A") {
		t.Errorf("Halt = %v, halted %v; want ErrLogFailed and the symbol halted", err, e.Halted("A"))
	}
	_ = e.Close() // the log's failure
	if e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	if !e.Halted("A") {
		t.Error("not halted after the restart")
	}
	mustClose(t, e)
}

// TestHaltWaitsForDisk: a halt is answered once it is on disk, so that a
// crash of the machine cannot open the symbol again, and takes its turn in a
// full queue, which refuses orders.
func TestHaltWaitsForDisk(t *testing.T) {
	ctx := context.Background()
	g := testclock.New(nil)
	e := newTestEngine(t, Config{Symbols: []string{"A"}, QueueSize: 1, Clock: g.Now})
	held := &faultyLog{limit: -1, stall: make(chan struct{}), syncing: make(chan struct{})}
	injectFault(e, held)
	replies := make(cancelReplies, 2)
	stalled, release := g.Stall()
	defer release()
	for i := range 2 { // one is being handled and one fills the queue
		if _, err := e.SendOrder(replies, 0, limitOrder("A", book.Buy, 100, 1)); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			<-stalled
		}
	}
	if _, err := e.SendOrder(replies, 0, limitOrder("A", book.Buy, 100, 1)); !errors.Is(err, ErrBusy) {
		t.Fatalf("an order on the full queue: %v, want ErrBusy", err)
	}
	got := make(chan error, 1)
	go func() { got <- e.Halt(ctx, "A", true) }()
	select {
	case err := <-got:
		t.Fatalf("on the full queue: %v, want the halt to wait for room", err)
	case <-time.After(20 * time.Millisecond):
	}
	release()
	<-held.syncing
	waitFor(t, "the halt", func() bool { return e.Halted("A") })
	select {
	case err := <-got:
		close(held.stall)
		t.Fatalf("answered before the fsync ended: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(held.stall)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}
