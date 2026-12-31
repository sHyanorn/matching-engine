package engine

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// TestSelfTradeAcrossSettings runs random traffic of three accounts, on a new
// directory and on one of v0.2.1 whose book holds orders of each account on
// both sides, with restarts from snapshots between stretches in which
// accounts may trade with themselves and stretches in which they may not. No
// trade of a stretch of the second kind has one account on both sides, though
// orders of the first kind still rest, and some of the first do. A replay
// judges each order as it was judged live, whatever the setting then: a start
// from snapshots has the same state, and a replay of every record, where
// there is one, the same events too.
func TestSelfTradeAcrossSettings(t *testing.T) {
	t.Run("new", func(t *testing.T) { selfTradeAcrossSettings(t, t.TempDir(), true) })
	t.Run("v0.2.1", func(t *testing.T) {
		dir, _ := v021Dir(t)
		selfTradeAcrossSettings(t, dir, false)
	})
}

func selfTradeAcrossSettings(t *testing.T, dir string, wholeLog bool) {
	ctx := context.Background()
	const symbol = "BTC-USD"
	cfg := Config{Symbols: v021Symbols, DataDir: dir, SegmentSize: 8 << 10, Trades: 100_000}
	keepSegments(&cfg)
	gen := newTraffic(symbol, 0, layout16, 31)
	var live []book.Event
	for stretch, allow := range []bool{true, false, true, false, false} {
		cfg.AllowSelfTrade = allow
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		before, err := e.Depth(ctx, symbol, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := gen.watch(e); err != nil {
			t.Fatal(err)
		}
		results, err := gen.send(e, 1500)
		if err != nil {
			t.Fatal(err)
		}
		stopped := 0
		for _, r := range results {
			live = append(live, r.Events...)
			if r.Status.Reason == book.ReasonSelfTrade {
				stopped++
			}
		}
		page, err := e.SettledTrades(ctx, symbol, before.LastTrade, 100_000, 0)
		if err != nil {
			t.Fatal(err)
		}
		self := 0
		for _, tr := range page.Trades {
			if tr.TakerAccount == tr.MakerAccount {
				self++
			}
		}
		if (self > 0) != allow || (stopped > 0) == allow {
			t.Fatalf("stretch %d, self-trades allowed %v: %d of %d trades were, %d orders stopped", stretch, allow, self, len(page.Trades), stopped)
		}
		waitSnapshots(t, e)
		st := closeAndDump(t, e, cfg.DataDir, nil)
		for _, setting := range []bool{true, false} {
			again := cfg
			again.AllowSelfTrade = setting
			if got := replayScale(t, again); !slices.EqualFunc(got.dumps, st.dumps, bytes.Equal) {
				t.Fatalf("stretch %d: a start from snapshots with AllowSelfTrade %v has another state", stretch, setting)
			}
			if !wholeLog {
				continue
			}
			again.DataDir = copyDir(t, cfg.DataDir)
			removeSnapshots(t, again.DataDir)
			got := replayScale(t, again)
			if !slices.EqualFunc(got.dumps, st.dumps, bytes.Equal) || !slices.Equal(got.events[0], live) {
				t.Fatalf("stretch %d: a replay of every record with AllowSelfTrade %v has another state or other events", stretch, setting)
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

// TestSelfTradeMarkInTheLog: the log's kind byte says which new orders and
// amends must not trade with their account's own, and no other record can say
// it.
func TestSelfTradeMarkInTheLog(t *testing.T) {
	order := book.Command{Kind: book.CommandNewOrder, OrderID: 1 << 16, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 1, Qty: 1, Owner: 7}
	allowed := order
	allowed.AllowSelfTrade = true
	amend := book.Command{Kind: book.CommandAmend, OrderID: 1 << 16, Price: 1, Qty: 1}
	amendAllowed := amend
	amendAllowed.AllowSelfTrade = true
	for _, tc := range []struct {
		rec  logRecord
		kind byte
	}{
		{logRecord{cmd: order, account: 7, clientID: "c"}, 1 + 128}, {logRecord{cmd: allowed, account: 7}, 1},
		{logRecord{cmd: amend, account: 7, amend: 3}, 4 + 128}, {logRecord{cmd: amendAllowed, account: 7, amend: 3}, 4},
	} {
		payload := appendRecord(nil, tc.rec)
		payload = payload[4 : len(payload)-4]
		if got, err := decodePayload(payload); err != nil || got != tc.rec || payload[0] != tc.kind {
			t.Errorf("kind byte %d, read as %+v, %v; want %d and %+v", payload[0], got, err, tc.kind, tc.rec)
		}
	}
	for _, rec := range []logRecord{
		{cmd: book.Command{Kind: book.CommandCancel, OrderID: 1 << 16}, account: 7},
		{cmd: book.Command{Kind: book.CommandOperatorCancel, OrderID: 1 << 16}},
		{cmd: book.Command{Kind: commandHalt}},
	} {
		payload := appendRecord(nil, rec)
		payload = payload[4 : len(payload)-4]
		payload[0] |= 128
		marked, err := decodePayload(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := testMarket(10).replay(marked, nil); err == nil {
			t.Errorf("a marked %v is replayed", rec.cmd.Kind)
		}
	}
}
