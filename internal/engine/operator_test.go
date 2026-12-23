package engine

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// TestSettledTradesHaveBothAccounts: random traffic of three accounts, with
// a restart from snapshots after each part. An operator that asks for the
// trades after the last one it has gets every trade once, with the accounts
// that placed the two orders.
func TestSettledTradesHaveBothAccounts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 8 << 10}
	gen := newTraffic("A", 0, layout16, 5)
	owner := make(map[book.OrderID]Account)
	var made, got []Trade
	for range 4 {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if page, err := e.SettledTrades(ctx, "A", 0, len(made)+1, 0); err != nil || !slices.Equal(page.Trades, made) {
			t.Fatalf("after a start: %d trades, %v; want the %d made, with their accounts", len(page.Trades), err, len(made))
		}
		for range 20 {
			results, err := gen.send(e, 200)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range results {
				owner[r.OrderID] = r.Status.Account
			}
			for _, tr := range tradesOf(results) {
				tr.TakerAccount, tr.MakerAccount = owner[tr.Taker], owner[tr.Maker]
				made = append(made, tr)
			}
			for len(got) < len(made)-10 { // the rest after a restart
				page, err := e.SettledTrades(ctx, "A", uint64(len(got)), 50, 0)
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

// v021 is what the engine of testdata/v021 said before it stopped.
type v021 struct {
	Trades map[string][][7]uint64 // ID, price, qty, taker, maker, their accounts
	Books  map[string]struct {
		Seq        uint64
		Bids, Asks [][3]uint64 // price, qty, orders
	}
	Open map[Account][][4]any // order ID, filled, remaining, client_id
}

// v021Dir is a copy of testdata/v021. v0.2.1 made it with segments of 2,400
// bytes, from random orders and cancels of accounts 1 to 3, some of which
// traded with themselves. BTC-USD and ETH-USD have a snapshot and a segment
// after it, and SOL-USD never had an order.
func v021Dir(t *testing.T) (dir string, said v021) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "v021.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &said); err != nil {
		t.Fatal(err)
	}
	return testDir(t, "v021"), said
}

// TestOpensV021 opens a data directory of v0.2.1, twice, and compares the
// books, each account's open orders and every trade with what v0.2.1 said.
// The operator gets the trades with both accounts, those of the snapshot
// too, which holds none.
func TestOpensV021(t *testing.T) {
	ctx := context.Background()
	dir, said := v021Dir(t)
	cfg := Config{Symbols: []string{"BTC-USD", "ETH-USD", "SOL-USD"}, DataDir: dir}
	for start := range 2 {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range cfg.Symbols {
			var got [][7]uint64
			page, err := e.SettledTrades(ctx, s, 0, 1000, 0)
			for _, tr := range page.Trades {
				got = append(got, [7]uint64{tr.ID, uint64(tr.Price), uint64(tr.Qty), uint64(tr.Taker), uint64(tr.Maker), uint64(tr.TakerAccount), uint64(tr.MakerAccount)})
			}
			if err != nil || !slices.Equal(got, said.Trades[s]) {
				t.Errorf("start %d: %s has trades %v, %v; v0.2.1 made %v", start, s, got, err, said.Trades[s])
			}
			d, err := e.Depth(ctx, s, 1000)
			levels := func(ls []book.Level) (l [][3]uint64) {
				for _, v := range ls {
					l = append(l, [3]uint64{uint64(v.Price), uint64(v.Qty), uint64(v.Orders)})
				}
				return l
			}
			if want := said.Books[s]; err != nil || d.LastSeq != want.Seq || !slices.Equal(levels(d.Bids), want.Bids) || !slices.Equal(levels(d.Asks), want.Asks) {
				t.Errorf("start %d: %s has the book %+v, %v; v0.2.1 had %+v", start, s, d, err, want)
			}
		}
		for a, want := range said.Open {
			open, _, err := e.OpenOrders(ctx, a, "", "", 0, 1000)
			var got [][4]any
			for _, o := range open {
				got = append(got, [4]any{float64(o.ID), float64(o.Filled), float64(o.Remaining), o.ClientID})
			}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("start %d: account %d has the open orders %v, %v; v0.2.1 had %v", start, a, got, err, want)
			}
		}
		mustClose(t, e)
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
	// Records replayed count as on disk only after an fsync of this start.
	l, _, err := openLog(cfg.DataDir, "A", 0, layout16, 0, []uint64{1}, false, cfg, make(chan struct{}, 1), func(logRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if l.synced.n != 0 || !l.dirty {
		t.Fatalf("%d of %d records replayed count as on disk before an fsync, and one is due: %v", l.synced.n, l.records, l.dirty)
	}
	if err := l.close(); err != nil || l.synced.n != 2 {
		t.Fatalf("%d records on disk after close, %v; want 2", l.synced.n, err)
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
	l.mark.Store(1)
	for n := range uint64(2) {
		l.wake <- struct{}{}
		waitFor(t, "the fsync", func() bool { return l.done.Load() > n })
	}
	if l.helperErr.Load() == nil {
		t.Fatal("no fsync failed")
	}
	if err := e.Close(); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("Close: %v, want the log's failure", err)
	}
	if l.synced.n != 0 {
		t.Fatalf("%d records count as on disk", l.synced.n)
	}
}
