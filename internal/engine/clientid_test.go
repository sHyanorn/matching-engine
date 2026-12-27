package engine

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// heldName is a name as a value, without its links.
type heldName struct {
	clientKey
	order book.OrderID
	price book.Price
	stop  book.Price
	qty   book.Qty
	side  book.Side
	typ   book.OrderType
	tif   book.TIF
	open  bool
	ended int64
}

// namesOf returns the names in the table that orders of m's symbol took, by
// order ID. Call it only while no goroutine runs m.
func namesOf(m *market) []heldName {
	var held []heldName
	for _, n := range m.names.table.names {
		for ; n != nil; n = n.other {
			if m.layout.symbol(n.order) == m.index {
				held = append(held, heldName{n.key(), n.order, n.price, n.stop, n.qty, n.side, n.typ, n.tif, n.open, n.ended})
			}
		}
	}
	slices.SortFunc(held, func(a, b heldName) int { return cmp.Compare(a.order, b.order) })
	return held
}

// TestRetryAfterRestartPlacesOnce sends an order again with its account and
// client_id after a restart, as a client does whose request timed out: the
// engine answers with the order it already has and rests nothing more.
func TestRetryAfterRestartPlacesOnce(t *testing.T) {
	ctx := context.Background()
	cfg := Config{Symbols: []string{"BTC-USD"}, DataDir: t.TempDir()}
	o := limitOrder("BTC-USD", book.Sell, 100, 5)
	o.Account, o.ClientID = 1, "c-1"

	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.PlaceOrder(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)

	e = newTestEngine(t, cfg)
	again, err := e.PlaceOrder(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if again.OrderID != first.OrderID || again.Status.State != StateOpen || again.Status.Remaining != 5 || len(again.Events) != 0 {
		t.Errorf("retry after restart = order %d %v remaining %d with %d events, want order %d open remaining 5 with no events",
			again.OrderID, again.Status.State, again.Status.Remaining, len(again.Events), first.OrderID)
	}
	d, err := e.Depth(ctx, "BTC-USD", 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []book.Level{{Price: 100, Qty: 5, Orders: 1}}; len(d.Asks) != 1 || d.Asks[0] != want[0] {
		t.Errorf("asks after the retry = %+v, want %+v", d.Asks, want)
	}
}

// TestRetryInOneRun: an order sent again with its account and client_id is
// answered with the order's current status and changes nothing, also when
// both are in one batch; another account may use the same client_id.
func TestRetryInOneRun(t *testing.T) {
	ctx := context.Background()
	g := testclock.New(nil)
	e := newTestEngine(t, Config{Symbols: []string{"A"}, History: 1, Clock: g.Now})
	t.Cleanup(g.ReleaseAll)
	o := limitOrder("A", book.Sell, 100, 5)
	o.Account, o.ClientID = 1, "c-1"

	// Hold the book on an order without a client_id, so that the order and
	// its retry are queued behind it and taken in one batch.
	stalled, release := g.Stall()
	go func() {
		if _, err := e.PlaceOrder(ctx, limitOrder("A", book.Sell, 200, 1)); err != nil {
			t.Error(err)
		}
	}()
	<-stalled
	sink := &chanSink{ch: make(chan call, 2)}
	for tag := range uint64(2) {
		if _, err := e.SendOrder(sink, tag, o); err != nil {
			t.Fatal(err)
		}
	}
	release()
	first, retry := (<-sink.ch).reply, (<-sink.ch).reply
	if first.Err != nil || len(first.Events) == 0 {
		t.Fatalf("first: %v with %d events, want the order placed", first.Err, len(first.Events))
	}
	if retry.Err != nil || retry.OrderID != first.OrderID || len(retry.Events) != 0 || retry.Status.Remaining != 5 {
		t.Errorf("retry in the same batch = order %d remaining %d with %d events, err %v; want order %d remaining 5, no events",
			retry.OrderID, retry.Status.Remaining, len(retry.Events), retry.Err, first.OrderID)
	}

	// A later retry sees the order as it is now: partly filled.
	buy := limitOrder("A", book.Buy, 100, 2)
	buy.Account = 2
	if _, err := e.PlaceOrder(ctx, buy); err != nil {
		t.Fatal(err)
	}
	again, err := e.PlaceOrder(ctx, o)
	if err != nil || again.OrderID != first.OrderID || again.Status.Filled != 2 || again.Status.Remaining != 3 || len(again.Events) != 0 {
		t.Errorf("retry after a fill = order %d filled %d remaining %d with %d events, err %v; want order %d filled 2 remaining 3",
			again.OrderID, again.Status.Filled, again.Status.Remaining, len(again.Events), err, first.OrderID)
	}

	// The same client_id from another account is another order.
	other := o
	other.Account = 2
	res, err := e.PlaceOrder(ctx, other)
	if err != nil || res.OrderID == first.OrderID || len(res.Events) == 0 {
		t.Errorf("another account's order = %d with %d events, err %v; want a new order", res.OrderID, len(res.Events), err)
	}
	d, err := e.Depth(ctx, "A", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Asks) != 2 || d.Asks[0] != (book.Level{Price: 100, Qty: 8, Orders: 2}) {
		t.Errorf("asks = %+v, want 2 orders, 8 at 100, then the order at 200", d.Asks)
	}

	// Once the order has finished and left the history (History 1), a
	// retry still places nothing: it gets ErrOrderFinished with the ID.
	if _, err := e.CancelOrder(ctx, 1, first.OrderID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.CancelOrder(ctx, 2, res.OrderID); err != nil {
		t.Fatal(err)
	}
	gone, err := e.PlaceOrder(ctx, o)
	if !errors.Is(err, ErrOrderFinished) || gone.OrderID != first.OrderID || len(gone.Events) != 0 {
		t.Errorf("retry of a forgotten order = order %d with %d events, err %v; want order %d, ErrOrderFinished",
			gone.OrderID, len(gone.Events), err, first.OrderID)
	}
}

// TestLateCopyOfARefusedOrder: an order is held up on its way, and the copy
// sent after it is refused by a halt. The client then sends an order with the
// same client_id, the same one or another. When the first one arrives after
// that, it places nothing.
func TestLateCopyOfARefusedOrder(t *testing.T) {
	ctx := context.Background()
	for _, price := range []book.Price{100, 101} {
		e := newTestEngine(t, Config{Symbols: []string{"A"}})
		late := limitOrder("A", book.Sell, 100, 5)
		late.Account, late.ClientID = 1, "c-1"
		if err := e.Halt(ctx, "A", true); err != nil {
			t.Fatal(err)
		}
		if _, err := e.PlaceOrder(ctx, late); !errors.Is(err, ErrHalted) {
			t.Fatalf("in a halt: %v", err)
		}
		if err := e.Halt(ctx, "A", false); err != nil {
			t.Fatal(err)
		}
		now := late
		now.Price = price
		placed, err := e.PlaceOrder(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.PlaceOrder(ctx, late)
		if same := price == late.Price; len(res.Events) > 0 || (same && (err != nil || res.OrderID != placed.OrderID)) || (!same && !errors.Is(err, ErrClientIDReused)) {
			t.Errorf("the late copy after one at %d: %+v, %v", price, res, err)
		}
		if open, _, err := e.OpenOrders(ctx, 1, "A", "", 0, 10); err != nil || len(open) != 1 || open[0].Price != price {
			t.Errorf("open orders %+v, %v; want the one at %d", open, err, price)
		}
	}
}

// TestClientIDReusedForAnotherOrder: a client_id that names an order cannot
// name another one, in any symbol and after a restart; the attempt changes
// nothing.
func TestClientIDReusedForAnotherOrder(t *testing.T) {
	ctx := context.Background()
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir()}
	o := limitOrder("A", book.Sell, 100, 5)
	o.Account, o.ClientID = 1, "c-1"
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.PlaceOrder(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	e = newTestEngine(t, cfg)

	for _, tc := range []struct {
		name   string
		change func(*NewOrder)
	}{
		{"symbol", func(o *NewOrder) { o.Symbol = "B" }},
		{"side", func(o *NewOrder) { o.Side = book.Buy }},
		{"type", func(o *NewOrder) { o.Type, o.TIF, o.Price = book.Market, book.IOC, 0 }},
		{"tif", func(o *NewOrder) { o.TIF = book.IOC }},
		{"price", func(o *NewOrder) { o.Price = 101 }},
		{"qty", func(o *NewOrder) { o.Qty = 6 }},
	} {
		changed := o
		tc.change(&changed)
		res, err := e.PlaceOrder(ctx, changed)
		if !errors.Is(err, ErrClientIDReused) || len(res.Events) != 0 {
			t.Errorf("other %s: %d events, err %v; want ErrClientIDReused", tc.name, len(res.Events), err)
		}
	}
	for _, sym := range cfg.Symbols {
		d, err := e.Depth(ctx, sym, 10)
		if err != nil {
			t.Fatal(err)
		}
		if levels := len(d.Bids) + len(d.Asks); levels != map[string]int{"A": 1, "B": 0}[sym] || d.LastSeq != map[string]uint64{"A": 2, "B": 0}[sym] {
			t.Errorf("%s after the refused orders: %d levels, seq %d; want only the first order", sym, levels, d.LastSeq)
		}
	}
	if st, _, _ := e.Order(ctx, first.OrderID); st.Remaining != 5 {
		t.Errorf("first order remaining %d, want 5", st.Remaining)
	}
}
