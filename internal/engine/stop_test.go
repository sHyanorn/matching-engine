package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// stopOrder is a stop-limit order, or with price 0 a stop-market one.
func stopOrder(symbol string, side book.Side, stop, price book.Price, qty book.Qty) NewOrder {
	o := limitOrder(symbol, side, price, qty)
	if price == 0 {
		o.Type, o.TIF = book.Market, book.IOC
	}
	o.StopPrice = stop
	return o
}

// TestStopIsNoBusinessOfOthers: whoever sends the command that triggers orders
// is told what became of its own order until then, and its status after it,
// and nothing of the others (D138). The count of open orders, which everybody
// can read, leaves the parked ones out.
func TestStopIsNoBusinessOfOthers(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{})
	sink := &keepSink{}
	parked := []book.OrderID{
		r.place(of(1, stopOrder("A", book.Sell, 100, 98, 2))),
		r.place(of(2, stopOrder("A", book.Buy, 100, 0, 9))),
		r.place(of(3, stopOrder("A", book.Buy, 5000, 0, 9))),
	}
	r.place(of(4, limitOrder("A", book.Sell, 100, 1)))
	if n := r.e.OpenOrderCount("A"); n != 1 {
		t.Errorf("%d open orders are counted, want the one in the book", n)
	}
	if _, err := r.e.SendOrder(sink, 1, of(5, limitOrder("A", book.Buy, 100, 5))); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.Depth(ctx, "A", 1); err != nil { // after the answer
		t.Fatal(err)
	}
	got := sink.replies[0]
	kinds := []book.EventKind{}
	for _, e := range got.Events {
		kinds = append(kinds, e.Kind)
		if e.OrderID != got.OrderID {
			t.Errorf("the sender of order %d is told %+v", got.OrderID, e)
		}
	}
	// Its order trades 1 and rests with 4. The sell stop then takes 2 of
	// them. The buy stop, first in turn, finds nobody.
	if want := []book.EventKind{book.EventAccepted, book.EventTrade, book.EventRested}; !slices.Equal(kinds, want) {
		t.Errorf("events %v, want %v", kinds, want)
	}
	if st := got.Status; st.State != StateOpen || st.Filled != 3 || st.Remaining != 2 || got.Trades != 2 {
		t.Errorf("status %+v after %d trades, want 3 filled and 2 left after 2 trades", st, got.Trades)
	}
	for i, want := range []OrderState{StateFilled, StateCanceled, StateParked} {
		if st, _, err := r.e.Order(ctx, parked[i]); err != nil || st.State != want {
			t.Errorf("stop order %d is %+v, %v; want it %v", i, st, err, want)
		}
	}
	if n := r.e.OpenOrderCount("A"); n != 1 {
		t.Errorf("%d open orders are counted at the end, want the one in the book", n)
	}
}

// keepSink keeps the replies, and a copy of their events.
type keepSink struct{ replies []Reply }

func (s *keepSink) Reply(_ uint64, r Reply) {
	r.Events = slices.Clone(r.Events)
	s.replies = append(s.replies, r)
}
func (s *keepSink) Flush() {}

// TestStopAnswersAgain: a stop order and its amends are sent again after the
// first answer, in a halt, after a replay and after a start from a snapshot,
// and each gets the answer that it had: the order of its client_id, unless the
// stop price is another one, and the refusal of an amend, though the last trade
// has moved away since (D126, D136).
func TestStopAnswersAgain(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{SegmentSize: minSegmentSize([]string{"A"}) + 10*minRecordSize})
	trade := func(p book.Price) {
		r.place(of(4, limitOrder("A", book.Sell, p, 1)))
		r.place(of(5, limitOrder("A", book.Buy, p, 1)))
	}
	trade(100)
	stop, market := of(1, stopOrder("A", book.Buy, 110, 120, 5)), of(1, stopOrder("A", book.Sell, 90, 0, 5))
	stop.ClientID, market.ClientID = "s", "m"
	limit := of(1, limitOrder("A", book.Buy, 50, 5))
	ids := []book.OrderID{r.place(stop), r.place(market), r.place(limit)}
	moved := r.amend(Amend{1, ids[0], 121, 6, 1, 111}) // the retry still names what the order was placed with
	if st := moved.Status; st.State != StateParked || st.Price != 121 || st.StopPrice != 111 || st.Qty != 6 || len(moved.Events) != 1 || !moved.Events[0].Requeued() {
		t.Fatalf("amended: %+v", moved)
	}
	refusals := []struct {
		amend Amend
		err   error
		says  string
	}{
		{Amend{1, ids[0], 121, 6, 2, 100}, ErrStopReached, "it was at 100: amend 2 of"},
		{Amend{1, ids[1], 95, 5, 1, 90}, ErrAmendMismatch, "the next number is 2"},
		{Amend{1, ids[2], 60, 5, 1, 90}, ErrAmendMismatch, "the next number is 2"},
	}
	first := make([]string, len(refusals))
	for i, tc := range refusals {
		_, err := r.e.AmendOrder(ctx, tc.amend)
		if !errors.Is(err, tc.err) || !strings.Contains(fmt.Sprint(err), tc.says) {
			t.Fatalf("%+v: %v, want %v with %q", tc.amend, err, tc.err, tc.says)
		}
		first[i] = err.Error()
	}
	again := func(when string) {
		t.Helper()
		for i, tc := range refusals {
			if _, err := r.e.AmendOrder(ctx, tc.amend); fmt.Sprint(err) != first[i] {
				t.Errorf("%s: %+v: %v, and the first time %v", when, tc.amend, err, first[i])
			}
		}
		for i, o := range []NewOrder{stop, market} {
			if res, err := r.e.PlaceOrder(ctx, o); err != nil || res.OrderID != ids[i] || res.Status.State != StateParked || len(res.Events) > 0 {
				t.Errorf("%s: %+v: %+v, %v; want order %d", when, o, res, err, ids[i])
			}
			o.StopPrice++
			if _, err := r.e.PlaceOrder(ctx, o); !errors.Is(err, ErrClientIDReused) {
				t.Errorf("%s: %+v, with another stop price: %v, want %v", when, o, err, ErrClientIDReused)
			}
		}
	}
	trade(95)
	again("at once")
	if err := r.e.Halt(ctx, "A", true); err != nil {
		t.Fatal(err)
	}
	again("in a halt")
	if _, err := r.e.PlaceOrder(ctx, of(1, stopOrder("A", book.Buy, 110, 0, 5))); !errors.Is(err, ErrHalted) {
		t.Errorf("a stop order in a halt: %v", err)
	}
	if err := r.e.Halt(ctx, "A", false); err != nil {
		t.Fatal(err)
	}
	r.restart(func(*Config) {})
	again("after a replay")
	for range 12 { // seals the segment
		r.place(of(4, limitOrder("A", book.Buy, 1, 1)))
	}
	waitSnapshots(t, r.e)
	r.restart(func(*Config) {})
	if r.e.snaps.state[0].covered == 0 {
		t.Fatal("no snapshot")
	}
	again("after a start from a snapshot")

	// The last amend that was done, once its order has been triggered since,
	// is done still. The next one has to fit the order as it is now.
	r.place(of(4, limitOrder("A", book.Sell, 130, 1)))
	if st := r.amend(Amend{1, ids[0], 121, 5, 3, 111}).Status; st.State != StateParked {
		t.Fatalf("%+v", st)
	}
	r.place(of(5, limitOrder("A", book.Buy, 130, 1)))
	if res := r.amend(Amend{1, ids[0], 121, 5, 3, 111}); res.Status.State != StateOpen || len(res.Events) > 0 {
		t.Errorf("sent again after the trigger: %+v, want the status of an open order", res)
	}
	if _, err := r.e.AmendOrder(ctx, Amend{1, ids[0], 121, 4, 4, 111}); !errors.Is(err, ErrAmendMismatch) {
		t.Errorf("with a stop price after the trigger: %v, want %v", err, ErrAmendMismatch)
	}
	if st := r.amend(Amend{1, ids[0], 121, 4, 5, 0}).Status; st.State != StateOpen || st.Qty != 4 || st.StopPrice != 111 {
		t.Errorf("as an open order: %+v", st)
	}
}

// TestStopLimits: the limits of a symbol hold for a stop price, in a new order
// and in an amend, and for the other two as ever. What they are when the order
// is triggered does not matter (D135).
func TestStopLimits(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{Limits: map[string]Limits{"A": {MinPrice: 90, MaxPrice: 110, MinQty: 2, MaxQty: 50}}})
	id := r.place(of(1, stopOrder("A", book.Buy, 105, 110, 5)))
	market := r.place(of(1, stopOrder("A", book.Buy, 105, 0, 5)))
	records := r.state(id)
	for _, tc := range []struct {
		what error
		why  book.Reason
	}{
		{second(r.e.PlaceOrder(ctx, stopOrder("A", book.Buy, 111, 110, 5))), book.ReasonInvalidStopPrice},
		{second(r.e.PlaceOrder(ctx, stopOrder("A", book.Sell, 89, 0, 5))), book.ReasonInvalidStopPrice},
		{second(r.e.PlaceOrder(ctx, stopOrder("A", book.Buy, 110, 111, 5))), book.ReasonInvalidPrice},
		{second(r.e.PlaceOrder(ctx, stopOrder("A", book.Buy, 110, 0, 1))), book.ReasonInvalidQty},
		{second(r.e.AmendOrder(ctx, Amend{1, id, 110, 5, 1, 89})), book.ReasonInvalidStopPrice},
		{second(r.e.AmendOrder(ctx, Amend{1, id, 89, 5, 1, 105})), book.ReasonInvalidPrice},
		{second(r.e.AmendOrder(ctx, Amend{1, market, 0, 51, 1, 105})), book.ReasonInvalidQty},
	} {
		var inv *InvalidError
		if !errors.As(tc.what, &inv) || inv.Reason != tc.why {
			t.Errorf("%v, want %v", tc.what, tc.why)
		}
	}
	if now := r.state(id); now != records {
		t.Errorf("the refused ones left %s, want %s", now, records)
	}
	r.amend(Amend{1, market, 0, 6, 1, 105})
	r.restart(func(c *Config) {
		c.Limits = map[string]Limits{"A": {MinPrice: 105, MaxPrice: 106, MinQty: 7, MaxQty: 8}}
	})
	r.place(of(2, limitOrder("A", book.Sell, 105, 7)))
	r.place(of(3, limitOrder("A", book.Buy, 105, 7)))
	if st, _, err := r.e.Order(ctx, id); err != nil || st.State != StateOpen || st.Price != 110 {
		t.Errorf("triggered under other limits: %+v, %v; want it in the book at 110", st, err)
	}
}

func second(_ Result, err error) error { return err }

// TestAnswerAfterManyTriggers: whoever triggers orders is answered with the
// status of its own order, however many end after it in the same command. The
// symbol remembers four. The command is a new order, an amend, or a new order
// that rests until the first one it triggers fills it. The stop orders after
// that find nobody, or end an order of another account each.
func TestAnswerAfterManyTriggers(t *testing.T) {
	const history = 4
	ctx := context.Background()
	for _, way := range []string{"new", "amend", "maker"} {
		for _, trade := range []bool{false, true} {
			for n := range 3 * history {
				e := newTestEngine(t, Config{Symbols: []string{"A"}, History: history})
				place1(t, e, 2, "A", book.Buy, 100, 1)
				stop := func(o NewOrder) {
					t.Helper()
					if r, err := e.PlaceOrder(ctx, of(1, o)); err != nil || r.Status.State != StateParked {
						t.Fatal(r, err)
					}
				}
				qty := book.Qty(1)
				if way == "maker" {
					stop(stopOrder("A", book.Buy, 100, 0, 1))
					qty = 2
				}
				for range n {
					if trade {
						place1(t, e, 2, "A", book.Buy, 99, 1)
					}
					stop(stopOrder("A", book.Sell, 100, 0, 1))
				}
				var r Result
				if way == "amend" {
					id := place1(t, e, 3, "A", book.Sell, 120, 1).OrderID
					var err error
					if r, err = e.AmendOrder(ctx, Amend{Account: 3, OrderID: id, Price: 100, Qty: 1, Number: 1}); err != nil {
						t.Fatal(err)
					}
				} else {
					r = place1(t, e, 3, "A", book.Sell, 100, qty)
				}
				if st := r.Status; st.ID != r.OrderID || st.State != StateFilled || st.Filled != qty || st.Account() != 3 || st.Symbol != "A" {
					t.Errorf("%s, %d orders triggered, each trades: %v: the answer has %+v, want order %d filled", way, n, trade, st, r.OrderID)
				}
			}
		}
	}
}

// TestMaxStops: an account has three stop orders parked on each symbol at
// most (D143). The next one is refused and leaves nothing behind, its
// client_id included. Amends and orders sent again are not counted, and a
// cancel or a trigger makes room.
func TestMaxStops(t *testing.T) {
	ctx := context.Background()
	g := testclock.New(nil)
	r := newAmendRig(t, Config{MaxStops: 3, Clock: g.Now})
	t.Cleanup(g.ReleaseAll)
	stop := func(a Account, symbol string, price book.Price, name string) NewOrder {
		o := of(a, stopOrder(symbol, book.Buy, price, 0, 1))
		o.ClientID = name
		return o
	}
	first := r.place(stop(1, "A", 101, "first"))
	other := r.place(stop(1, "A", 102, ""))
	r.place(stop(1, "A", 103, ""))
	r.place(stop(2, "A", 101, ""))
	before := r.state(first)
	full := func(when, name string) {
		t.Helper()
		if res, err := r.e.PlaceOrder(ctx, stop(1, "A", 104, name)); !errors.Is(err, ErrTooManyStops) || len(res.Events) != 0 {
			t.Errorf("%s: %+v, %v; want ErrTooManyStops", when, res, err)
		}
	}
	full("with three", "again")
	if now := r.state(first); now != before {
		t.Errorf("the refused one left %s, want %s", now, before)
	}
	if res, err := r.e.PlaceOrder(ctx, stop(1, "A", 101, "first")); err != nil || res.OrderID != first {
		t.Errorf("the first one sent again: %+v, %v", res, err)
	}
	r.amend(Amend{1, first, 0, 2, 1, 150})
	r.place(of(1, limitOrder("A", book.Buy, 1, 1))) // no stop order
	if _, err := r.e.CancelOrder(ctx, 1, other); err != nil {
		t.Fatal(err)
	}
	if id := r.place(stop(1, "A", 104, "again")); id == 0 {
		t.Error("the client_id of the refused one is taken")
	}
	full("after a cancel and a new one", "")

	// Five in one batch, after an amend, and after a trade that triggers the two
	// at 103 and 104.
	r.place(of(3, limitOrder("A", book.Sell, 104, 1)))
	r.place(of(4, limitOrder("A", book.Buy, 104, 1)))
	stalled, release := g.Stall()
	replies := make(cancelReplies, 20)
	if _, err := r.e.SendOrder(replies, 0, of(5, limitOrder("A", book.Buy, 1, 1))); err != nil {
		t.Fatal(err)
	}
	<-stalled
	if err := r.e.SendAmend(replies, 0, Amend{1, first, 0, 2, 2, 151}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		for _, a := range []Account{1, 5} {
			if _, err := r.e.SendOrder(replies, 0, stop(a, "A", book.Price(110+i), "")); err != nil {
				t.Fatal(err)
			}
		}
	}
	release()
	<-replies
	if got := <-replies; got.Err != nil {
		t.Error(got.Err)
	}
	taken := map[Account][]bool{}
	for i := range 10 {
		got, a := <-replies, []Account{1, 5}[i%2]
		if got.Err != nil && !errors.Is(got.Err, ErrTooManyStops) {
			t.Error(got.Err)
		}
		taken[a] = append(taken[a], got.Err == nil)
	}
	if want := map[Account][]bool{1: {true, true, false, false, false}, 5: {true, true, true, false, false}}; !maps.EqualFunc(taken, want, slices.Equal) {
		t.Errorf("in one batch the engine takes %v, want %v", taken, want)
	}

	// A lower limit leaves what is parked.
	r.restart(func(c *Config) { c.MaxStops = 2 })
	open, _, err := r.e.OpenOrders(ctx, 1, "A", "", 0, 100)
	if err != nil || len(open) != 4 {
		t.Errorf("%d orders of account 1 are open after the restart, %v; want its three stop orders and the other one", len(open), err)
	}
	full("after a restart with a lower limit", "")
	for range 2 {
		open, _, _ = r.e.OpenOrders(ctx, 1, "A", "", 0, 100)
		i := slices.IndexFunc(open, func(o OrderStatus) bool { return o.State == StateParked })
		if _, err := r.e.CancelOrder(ctx, 1, open[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	r.place(stop(1, "A", 120, ""))
	full("with the lower limit reached again", "")
}
