package engine

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// TestSelfTradeAcrossSettings runs random traffic of three accounts with
// restarts from snapshots between stretches in which accounts may trade with
// themselves and stretches in which they may not. No trade of a stretch of
// the second kind has one account on both sides, though orders of the first
// kind still rest, and some of the first do. The orders are judged alike on
// a replay: a restart, from snapshots and from every record, under either
// setting has the same state.
func TestSelfTradeAcrossSettings(t *testing.T) {
	ctx := context.Background()
	symbols := []string{"A"}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 8 << 10, Trades: 100_000}
	keepSegments(&cfg)
	gen := newTraffic("A", 0, layout16, 31)
	last := uint64(0)
	for stretch, allow := range []bool{true, false, true, false, false} {
		cfg.AllowSelfTrade = allow
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		results, err := gen.send(e, 1500)
		if err != nil {
			t.Fatal(err)
		}
		stopped := 0
		for _, r := range results {
			if r.Status.Reason == book.ReasonSelfTrade {
				stopped++
			}
		}
		page, err := e.SettledTrades(ctx, "A", last, 100_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		self := 0
		for _, tr := range page.Trades {
			if tr.TakerAccount == tr.MakerAccount {
				self++
			}
		}
		if last = page.Last; (self > 0) != allow || (stopped > 0) == allow {
			t.Fatalf("stretch %d, self-trades allowed %v: %d of %d trades were, %d orders stopped", stretch, allow, self, len(page.Trades), stopped)
		}
		waitSnapshots(t, e)
		st := closeAndDump(t, e, cfg.DataDir, make([][]book.Event, 1))
		for _, setting := range []bool{true, false} {
			again := cfg
			again.AllowSelfTrade = setting
			if d := replayScale(t, again).dumps[0]; !bytes.Equal(d, st.dumps[0]) {
				t.Fatalf("stretch %d: a start from snapshots with AllowSelfTrade %v has another state", stretch, setting)
			}
			again.DataDir = copyDir(t, cfg.DataDir)
			removeSnapshots(t, again.DataDir)
			if d := replayScale(t, again).dumps[0]; !bytes.Equal(d, st.dumps[0]) {
				t.Fatalf("stretch %d: a replay of every record with AllowSelfTrade %v has another state", stretch, setting)
			}
		}
	}
}

// TestV021OrdersDoNotSelfTrade: an order that v0.2.1 left resting does not
// trade with a new one of its account, though its record does not say so.
// The new order is stopped at the first order of its own account in the
// priority v0.2.1's book gave.
func TestV021OrdersDoNotSelfTrade(t *testing.T) {
	ctx := context.Background()
	for _, side := range []book.Side{book.Buy, book.Sell} {
		dir, said := v021Dir(t)
		e, err := New(Config{Symbols: v021Symbols, DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		own := make(map[book.OrderID]Account)
		for a := range said.Open {
			open, _, err := e.OpenOrders(ctx, a, "BTC-USD", "", 0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range open {
				own[o.ID] = a
			}
		}
		if len(own) < 20 {
			t.Fatalf("%d orders open in the sample", len(own))
		}
		stopped := 0
		for _, a := range slices.Sorted(maps.Keys(said.Open)) {
			o := NewOrder{Account: a, Symbol: "BTC-USD", Side: side, Type: book.Market, TIF: book.IOC, Qty: book.MaxQty}
			r, err := e.PlaceOrder(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range r.Events {
				if ev.Kind == book.EventTrade && own[ev.MakerID] == a {
					t.Fatalf("account %d traded with its own order %d of v0.2.1", a, ev.MakerID)
				}
			}
			if r.Status.Reason == book.ReasonSelfTrade {
				stopped++
			}
		}
		if stopped == 0 {
			t.Fatalf("no %v order was stopped by one of v0.2.1", side)
		}
		mustClose(t, e)
	}
}

// TestSelfTradeMarkInTheLog: the log's kind byte says which new orders must
// not trade with their own account, and no other record can have the mark.
func TestSelfTradeMarkInTheLog(t *testing.T) {
	order := book.Command{Kind: book.CommandNewOrder, OrderID: 1 << 16, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 1, Qty: 1}
	owned := order
	owned.Owner = 7
	for _, want := range []logRecord{{cmd: order, account: 7}, {cmd: owned, account: 7, clientID: "c"}} {
		payload := appendRecord(nil, want)
		payload = payload[4 : len(payload)-4]
		if got, err := decodePayload(payload); err != nil || got != want {
			t.Errorf("%+v, %v; want %+v", got, err, want)
		}
		if marked := payload[0] == 1+128; marked != (want.cmd.Owner != 0) || (!marked && payload[0] != 1) {
			t.Errorf("owner %d: kind byte %d", want.cmd.Owner, payload[0])
		}
	}
	for _, kind := range []book.CommandKind{book.CommandCancel, book.CommandOperatorCancel} {
		payload := appendRecord(nil, logRecord{cmd: book.Command{Kind: kind, OrderID: 1 << 16}, account: 7})
		payload = payload[4 : len(payload)-4]
		payload[0] |= 128
		rec, err := decodePayload(payload)
		if err != nil {
			t.Fatal(err)
		}
		m := testMarket(10)
		if err := m.replay(rec, nil); err == nil {
			t.Errorf("a marked %v is replayed", kind)
		}
	}
}
