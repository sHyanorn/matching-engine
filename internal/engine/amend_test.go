package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// amendRig is an engine with one symbol, for tests of amends.
type amendRig struct {
	*testing.T
	cfg Config
	e   *Engine
}

func newAmendRig(t *testing.T, cfg Config) *amendRig {
	t.Helper()
	cfg.Symbols, cfg.DataDir, cfg.sealAtSize = []string{"A"}, t.TempDir(), true
	r := &amendRig{T: t, cfg: cfg}
	r.start()
	t.Cleanup(func() { mustClose(t, r.e) })
	return r
}

func (r *amendRig) start() {
	r.Helper()
	e, err := New(r.cfg)
	if err != nil {
		r.Fatal(err)
	}
	r.e = e
}

// restart starts the engine again, with the configuration as edit leaves it.
func (r *amendRig) restart(edit func(*Config)) {
	r.Helper()
	mustClose(r.T, r.e)
	edit(&r.cfg)
	r.start()
}

func (r *amendRig) place(o NewOrder) book.OrderID {
	r.Helper()
	res, err := r.e.PlaceOrder(context.Background(), o)
	if err != nil {
		r.Fatal(err)
	}
	return res.OrderID
}

func (r *amendRig) amend(a Amend) Result {
	r.Helper()
	res, err := r.e.AmendOrder(context.Background(), a)
	if err != nil {
		r.Fatalf("%+v: %v", a, err)
	}
	return res
}

// state is all that an amend can change: the order, the book and the log.
func (r *amendRig) state(id book.OrderID) string {
	r.Helper()
	ctx := context.Background()
	st, _, err1 := r.e.Order(ctx, id)
	d, err2 := r.e.Depth(ctx, "A", 100)
	records, err3 := read(ctx, r.e, r.e.markets[0], func() uint64 { return r.e.markets[0].log.records })
	if err := errors.Join(err1, err2, err3); err != nil {
		r.Fatal(err)
	}
	return fmt.Sprintf("%+v %+v %d records", st, d, records)
}

// of returns o as an order of account a.
func of(a Account, o NewOrder) NewOrder {
	o.Account = a
	return o
}

// TestAmendRefused: an amend that is refused leaves the order, the book and
// its Seq as they were, and its number is still the next one. One that is
// refused for its limits is not logged, one that is refused for its order is.
func TestAmendRefused(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{Limits: map[string]Limits{"A": {MinPrice: 90, MaxPrice: 110, MinQty: 2, MaxQty: 50}}})
	id := r.place(of(1, limitOrder("A", book.Buy, 100, 5)))
	r.amend(Amend{1, id, 101, 6, 1, 0})
	filled := r.place(of(1, limitOrder("A", book.Buy, 105, 5)))
	r.place(of(2, limitOrder("A", book.Sell, 105, 5)))
	other := r.place(of(2, limitOrder("A", book.Sell, 109, 5)))
	for _, tc := range []struct {
		name   string
		a      Amend
		want   error
		reason book.Reason
		logged bool
	}{
		{"another account's order", Amend{1, other, 108, 5, 1, 0}, ErrUnknownOrder, 0, true},
		{"an order never issued", Amend{1, makeOrderID(1000, 0), 100, 5, 1, 0}, ErrUnknownOrder, 0, false},
		{"order 0", Amend{1, 0, 100, 5, 1, 0}, ErrUnknownOrder, 0, false},
		{"a filled order", Amend{1, filled, 104, 5, 1, 0}, ErrOrderFinished, 0, true},
		{"number 0", Amend{1, id, 100, 5, 0, 0}, ErrAmendStale, 0, true},
		{"the number of the amend before, with other values", Amend{1, id, 100, 5, 1, 0}, ErrAmendStale, 0, true},
		{"a number too far", Amend{1, id, 100, 5, 3, 0}, ErrAmendStale, 0, true},
		{"the price and quantity it has, with a number too far", Amend{1, id, 101, 6, 3, 0}, ErrAmendStale, 0, true},
		{"a price above the limits", Amend{1, id, 111, 5, 2, 0}, nil, book.ReasonInvalidPrice, false},
		{"a price below the limits", Amend{1, id, 89, 5, 2, 0}, nil, book.ReasonInvalidPrice, false},
		{"no price", Amend{1, id, 0, 5, 2, 0}, nil, book.ReasonInvalidPrice, false},
		{"a quantity above the limits", Amend{1, id, 100, 51, 2, 0}, nil, book.ReasonInvalidQty, false},
		{"a quantity below the limits", Amend{1, id, 100, 1, 2, 0}, nil, book.ReasonInvalidQty, false},
	} {
		about := tc.a.OrderID
		before := r.state(about)
		res, err := r.e.AmendOrder(ctx, tc.a)
		var inv *InvalidError
		if (tc.want != nil && !errors.Is(err, tc.want)) || len(res.Events) > 0 ||
			(tc.reason != 0 && (!errors.As(err, &inv) || inv.Reason != tc.reason)) {
			t.Errorf("%s: %+v, %v", tc.name, res, err)
		}
		if tc.reason != 0 && tc.a.Price > 0 && !strings.Contains(err.Error(), "90 to 110") && !strings.Contains(err.Error(), "2 to 50") {
			t.Errorf("%s: %v does not name the limits", tc.name, err)
		}
		if tc.logged {
			var records int
			if _, err := fmt.Sscanf(before[strings.LastIndex(before, "} ")+2:], "%d records", &records); err != nil {
				t.Fatal(err)
			}
			before = strings.Replace(before, fmt.Sprintf("} %d records", records), fmt.Sprintf("} %d records", records+1), 1)
		}
		if after := r.state(about); after != before {
			t.Errorf("%s: left\n%s\nwant\n%s", tc.name, after, before)
		}
	}
	if res := r.amend(Amend{1, id, 100, 5, 2, 0}); res.Status.Amends != 2 || res.Status.Price != 100 || res.Status.Qty != 5 {
		t.Errorf("the next amend after all of them: %+v", res.Status)
	}
}

// TestAmendNotTheNext: an amend that is not the next of an open order of its
// account gets the answer that says so, also in a halt and outside the limits,
// where the next one is refused for these.
func TestAmendNotTheNext(t *testing.T) {
	r := newAmendRig(t, Config{Limits: map[string]Limits{"A": {MinPrice: 90, MaxPrice: 110, MinQty: 1, MaxQty: 50}}})
	id := r.place(of(1, limitOrder("A", book.Buy, 100, 5)))
	ended := r.place(of(1, limitOrder("A", book.Buy, 100, 5)))
	if _, err := r.e.CancelOrder(t.Context(), 1, ended); err != nil {
		t.Fatal(err)
	}
	other := r.place(of(2, limitOrder("A", book.Buy, 100, 5)))
	check := func(when string, price book.Price, next func(error) bool) {
		t.Helper()
		for _, c := range []struct {
			id   book.OrderID
			n    uint32
			want func(error) bool
		}{
			{ended, 1, func(err error) bool { return errors.Is(err, ErrOrderFinished) }},
			{other, 1, func(err error) bool { return errors.Is(err, ErrUnknownOrder) }},
			{id, 2, func(err error) bool { return errors.Is(err, ErrAmendStale) }},
			{id, 1, next},
		} {
			if _, err := r.e.AmendOrder(t.Context(), Amend{Account: 1, OrderID: c.id, Price: price, Qty: 5, Number: c.n}); !c.want(err) {
				t.Errorf("%s: amend %d of order %d: %v", when, c.n, c.id, err)
			}
		}
	}
	check("outside the limits", 111, func(err error) bool { var inv *InvalidError; return errors.As(err, &inv) })
	if err := r.e.Halt(t.Context(), "A", true); err != nil {
		t.Fatal(err)
	}
	check("in a halt", 99, func(err error) bool { return errors.Is(err, ErrHalted) })
}

// TestAmendSentAgain: an amend whose answer was lost is sent again, at once,
// after the order has traded, and after a restart from the log and from a
// snapshot. It is done once: the answer is the order's status, without
// events, and nothing is logged. One that comes after a later amend is
// refused, though its order would take it. A halt is no reason to refuse it.
// One that asks for what the order has is an amend like any other: it uses its
// number up, and a halt refuses it. It has no event, and the order keeps its
// place.
func TestAmendSentAgain(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{SegmentSize: minSegmentSize([]string{"A"}) + 10*minRecordSize})
	id := r.place(of(1, limitOrder("A", book.Buy, 100, 5)))
	behind := r.place(of(2, limitOrder("A", book.Buy, 100, 5)))
	again := func(when string, a Amend) OrderStatus {
		t.Helper()
		before := r.state(a.OrderID)
		res := r.amend(a)
		if len(res.Events) > 0 || r.state(a.OrderID) != before {
			t.Errorf("%s: %+v sent again made %+v and left\n%s\nwant\n%s", when, a, res.Events, r.state(a.OrderID), before)
		}
		return res.Status
	}
	first := Amend{1, id, 100, 4, 1, 0}
	if res := r.amend(first); len(res.Events) != 1 || res.Events[0].Requeued() || res.Status.Amends != 1 {
		t.Fatalf("less quantity: %+v", res)
	}
	again("at once", first)
	nothing := Amend{1, id, 100, 4, 2, 0}
	if res := r.amend(nothing); len(res.Events) > 0 || res.Status.Amends != 2 {
		t.Fatalf("what the order has: %+v", res)
	}
	again("what the order has", nothing)

	second := Amend{1, id, 100, 6, 3, 0}
	if res := r.amend(second); len(res.Events) != 3 || res.Events[2].LevelOrders != 2 {
		t.Fatalf("more quantity: %+v", res)
	}
	if _, err := r.e.AmendOrder(ctx, first); !errors.Is(err, ErrAmendStale) {
		t.Errorf("the first amend after the second: %v", err)
	}
	r.place(of(3, limitOrder("A", book.Sell, 100, 7))) // all of behind, which is now ahead, and 2
	if st, _, _ := r.e.Order(ctx, behind); st.State != StateFilled {
		t.Fatalf("the order that was behind is %+v", st)
	}
	if st := again("after a trade", second); st.Filled != 2 || st.Remaining != 4 {
		t.Errorf("after a trade: %+v", st)
	}
	if err := r.e.Halt(ctx, "A", true); err != nil {
		t.Fatal(err)
	}
	again("in a halt", second)
	if _, err := r.e.AmendOrder(ctx, Amend{1, id, 100, 6, 4, 0}); !errors.Is(err, ErrHalted) {
		t.Errorf("what the order has, in a halt: %v", err)
	}
	if err := r.e.Halt(ctx, "A", false); err != nil {
		t.Fatal(err)
	}
	r.restart(func(*Config) {})
	again("after a restart from the log", second)
	for range 12 { // seals the segment
		r.place(of(4, limitOrder("A", book.Buy, 1, 1)))
	}
	waitSnapshots(t, r.e)
	r.restart(func(*Config) {})
	if r.e.snaps.state[0].covered == 0 {
		t.Fatal("no snapshot")
	}
	again("after a restart from a snapshot", second)

	last := Amend{1, id, 100, 2, 4, 0} // as much as has traded
	if res := r.amend(last); len(res.Events) != 1 || res.Status.State != StateCanceled || res.Status.Reason != book.ReasonAmended {
		t.Fatalf("no more than has traded: %+v", res)
	}
	again("after it ended the order", last)
	if _, err := r.e.AmendOrder(ctx, Amend{1, id, 100, 9, 5, 0}); !errors.Is(err, ErrOrderFinished) {
		t.Errorf("an amend of the ended order: %v", err)
	}

	id = r.place(of(1, limitOrder("A", book.Buy, 90, 5)))
	r.place(of(2, limitOrder("A", book.Sell, 95, 5)))
	if res := r.amend(Amend{1, id, 95, 5, 1, 0}); res.Status.State != StateFilled || res.FirstTrade != 3 {
		t.Fatalf("a price that crosses: %+v", res)
	}
	again("after it filled the order", Amend{1, id, 95, 5, 1, 0})
}

// TestHeldAmend: an amend to a price that trades is held up on its way, and one
// with the same number for what the order has is answered meanwhile. The first
// one is stale when it arrives after a restart from the log, and after one from
// a snapshot.
func TestHeldAmend(t *testing.T) {
	r := newAmendRig(t, Config{SegmentSize: minSegmentSize([]string{"A"}) + 10*minRecordSize})
	r.place(of(2, limitOrder("A", book.Sell, 85, 10)))
	id := r.place(of(1, limitOrder("A", book.Buy, 80, 10)))
	want := r.amend(Amend{Account: 1, OrderID: id, Price: 80, Qty: 10, Number: 1}).Status
	arrives := func(when string) {
		t.Helper()
		_, err := r.e.AmendOrder(t.Context(), Amend{Account: 1, OrderID: id, Price: 85, Qty: 10, Number: 1})
		if st, _, _ := r.e.Order(t.Context(), id); !errors.Is(err, ErrAmendStale) || st != want {
			t.Errorf("%s: %v, and it left %+v, want %+v", when, err, st, want)
		}
	}
	r.restart(func(*Config) {})
	arrives("after a replay")
	for range 12 { // seals the segment
		r.place(of(4, limitOrder("A", book.Buy, 1, 1)))
	}
	waitSnapshots(t, r.e)
	r.restart(func(*Config) {})
	if r.e.snaps.state[0].covered == 0 {
		t.Fatal("no snapshot")
	}
	arrives("after a restart from a snapshot")
}

// TestAmendNumberIsAnsweredOnce: once number n of an order has been answered
// with its status or ErrWouldTrade, no other amend with number n changes the
// order, its place or the book. The amends ask for anything, also for what
// the order has, and come twice and in any order, among trades and restarts.
func TestAmendNumberIsAnsweredOnce(t *testing.T) {
	for seed := range uint64(4) {
		r := newAmendRig(t, Config{SegmentSize: minSegmentSize([]string{"A"}) + 200*minRecordSize})
		rng := rand.New(rand.NewPCG(seed, 0x126))
		answered := map[Amend]Amend{} // by order and number alone
		var ids []book.OrderID
		var sent []Amend
		look := func(id book.OrderID) (OrderStatus, []book.Order) {
			st, _, err1 := r.e.Order(t.Context(), id)
			m := r.e.markets[0]
			resting, err2 := read(t.Context(), r.e, m, func() []book.Order { return m.book.Orders(nil) })
			if err := errors.Join(err1, err2); err != nil {
				t.Fatal(err)
			}
			return st, resting
		}
		late := 0
		for step := range 2000 {
			k := rng.IntN(100)
			if k == 0 {
				waitSnapshots(t, r.e)
				r.restart(func(*Config) {})
				continue
			}
			if k < 15 || len(ids) == 0 {
				o := of(Account(1+rng.IntN(2)), limitOrder("A", book.Side(1+rng.IntN(2)), book.Price(95+rng.IntN(11)), book.Qty(1+rng.IntN(9))))
				if rng.IntN(3) == 0 {
					o.TIF = book.PostOnly
				}
				if id := r.place(o); o.Account == 1 {
					ids = append(ids, id)
				}
				continue
			}
			id := ids[len(ids)-1-rng.IntN(min(len(ids), 6))]
			st, _ := look(id)
			a := Amend{Account: 1, OrderID: id, Price: book.Price(95 + rng.IntN(11)), Qty: book.Qty(1 + rng.IntN(12)), Number: st.Amends + uint32(rng.IntN(3))}
			if rng.IntN(3) == 0 {
				a.Price, a.Qty = st.Price, st.Qty
			}
			if len(sent) > 0 && rng.IntN(3) == 0 {
				a = sent[len(sent)-1-rng.IntN(min(len(sent), 20))]
			}
			sent = append(sent, a)
			before, restingBefore := look(a.OrderID)
			_, err := r.e.AmendOrder(t.Context(), a)
			after, resting := look(a.OrderID)
			key := Amend{OrderID: a.OrderID, Number: a.Number}
			first, ok := answered[key]
			if ok && (after != before || !slices.Equal(resting, restingBefore)) {
				t.Fatalf("seed %d, step %d: %+v was answered, and %+v, %v, then made\n%+v of\n%+v", seed, step, first, a, err, after, before)
			}
			if ok && a != first {
				late++
			}
			if !ok && (err == nil || errors.Is(err, ErrWouldTrade)) {
				answered[key] = a
			}
		}
		if late < 50 {
			t.Errorf("seed %d: %d amends came after another one with their number, want many", seed, late)
		}
	}
}

// TestRefusedAmendSentAgain: an amend that would trade is held up on its way,
// and the copy sent after it is refused. When the market has moved away the
// first one arrives, and is refused too, so that the client's last answer
// holds: at once, in a halt, after a replay and after a restart from a
// snapshot (D126). The refused number with other values is stale, the next one
// is done, and after the order has ended every number finds it finished.
func TestRefusedAmendSentAgain(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{SegmentSize: minSegmentSize([]string{"A"}) + 10*minRecordSize})
	post := of(1, limitOrder("A", book.Buy, 95, 5))
	post.TIF, post.ClientID = book.PostOnly, "p"
	id := r.place(post)
	r.amend(Amend{1, id, 96, 5, 1, 0})
	refused := func(when string, a Amend, why error, next string) {
		t.Helper()
		before, _, _ := r.e.Order(ctx, id)
		res, err := r.e.AmendOrder(ctx, a)
		if !errors.Is(err, why) || !strings.HasSuffix(err.Error(), next) || len(tradesOf([]Result{res})) > 0 {
			t.Errorf("%s: %+v: %+v, %v; want %v, with %q", when, a, res, err, why, next)
		}
		if after, _, _ := r.e.Order(ctx, id); after != before {
			t.Errorf("%s: %+v left %+v, want %+v", when, a, after, before)
		}
	}
	ask := r.place(of(2, limitOrder("A", book.Sell, 105, 5)))
	late := Amend{1, id, 105, 5, 2, 0}
	const next = "the next number is 3"
	if _, err := r.e.AmendOrder(ctx, late); !errors.Is(err, ErrWouldTrade) || !strings.HasSuffix(err.Error(), next) {
		t.Fatalf("to a price that trades: %v, want %v", err, ErrWouldTrade)
	}
	if _, err := r.e.CancelOrder(ctx, 2, ask); err != nil {
		t.Fatal(err)
	}
	refused("at once", late, ErrWouldTrade, next)
	refused("the number with another quantity", Amend{1, id, 105, 4, 2, 0}, ErrAmendStale, "the next is 3")
	refused("the number with what the order has", Amend{1, id, 96, 5, 2, 0}, ErrAmendStale, "the next is 3")
	if err := r.e.Halt(ctx, "A", true); err != nil {
		t.Fatal(err)
	}
	refused("in a halt", late, ErrWouldTrade, next)
	if err := r.e.Halt(ctx, "A", false); err != nil {
		t.Fatal(err)
	}
	r.restart(func(*Config) {})
	refused("after a replay", late, ErrWouldTrade, next)
	for range 12 { // seals the segment
		r.place(of(4, limitOrder("A", book.Buy, 1, 1)))
	}
	waitSnapshots(t, r.e)
	r.restart(func(*Config) {})
	if r.e.snaps.state[0].covered == 0 {
		t.Fatal("no snapshot")
	}
	refused("after a restart from a snapshot", late, ErrWouldTrade, next)

	if res := r.amend(Amend{1, id, 97, 5, 3, 0}); len(res.Events) != 3 || res.Status.Amends != 3 {
		t.Errorf("the next amend: %+v", res)
	}
	refused("after the next one", late, ErrAmendStale, "the next is 4")
	r.place(of(2, limitOrder("A", book.Sell, 105, 5)))
	if _, err := r.e.AmendOrder(ctx, Amend{1, id, 105, 5, 4, 0}); !errors.Is(err, ErrWouldTrade) {
		t.Fatal(err)
	}
	if _, err := r.e.CancelOrder(ctx, 1, id); err != nil {
		t.Fatal(err)
	}
	refused("after the order ended", Amend{1, id, 105, 5, 4, 0}, ErrOrderFinished, "")
	refused("after the order ended, what it had", Amend{1, id, 97, 5, 4, 0}, ErrOrderFinished, "")
	if n := len(r.e.markets[0].orders.refused); n != 0 {
		t.Errorf("%d refused amends are remembered, and no order is open that had one", n)
	}
}

// TestAmendUnderOtherLimits: a restart under limits that no order and no
// amend of the log meets, with a snapshot and without, leaves every order as
// its last amend did, in its place, and holds only the amends that come after
// it to the new limits (D094). The settings of the restart, and that the
// symbol was halted when an amend was refused, do not enter a replay.
func TestAmendUnderOtherLimits(t *testing.T) {
	ctx := context.Background()
	for _, snapshot := range []bool{false, true} {
		cfg := Config{Limits: map[string]Limits{"A": {MinPrice: 90, MaxPrice: 110, MinQty: 1, MaxQty: 50}}}
		if snapshot {
			cfg.SegmentSize = minSegmentSize([]string{"A"}) + 8*minRecordSize
		}
		r := newAmendRig(t, cfg)
		kept := r.place(of(1, limitOrder("A", book.Buy, 100, 9)))
		moved := r.place(of(1, limitOrder("A", book.Buy, 100, 9)))
		post := of(1, limitOrder("A", book.Buy, 95, 9))
		post.TIF = book.PostOnly
		only := r.place(post)
		r.place(of(2, limitOrder("A", book.Sell, 105, 9)))
		r.amend(Amend{1, kept, 100, 8, 1, 0})
		r.amend(Amend{1, moved, 101, 9, 1, 0})
		refused := func(why error, a Amend) {
			t.Helper()
			if _, err := r.e.AmendOrder(ctx, a); !errors.Is(err, why) {
				var inv *InvalidError
				if why != nil || !errors.As(err, &inv) {
					t.Errorf("%+v: %v, want %v", a, err, why)
				}
			}
		}
		refused(ErrWouldTrade, Amend{1, only, 105, 9, 1, 0})
		refused(nil, Amend{1, kept, 111, 9, 2, 0})
		if err := r.e.Halt(ctx, "A", true); err != nil {
			t.Fatal(err)
		}
		refused(ErrHalted, Amend{1, kept, 101, 9, 2, 0})
		if err := r.e.Halt(ctx, "A", false); err != nil {
			t.Fatal(err)
		}
		waitSnapshots(t, r.e)
		mustClose(t, r.e)
		live := dumpMarket(r.e.markets[0])
		r.cfg.Limits = map[string]Limits{"A": {MinPrice: 1000, MaxPrice: 2000, MinQty: 100, MaxQty: 200}}
		r.start()
		if covered := r.e.snaps.state[0].covered; (covered > 0) != snapshot {
			t.Fatalf("a snapshot of %d records, want one: %v", covered, snapshot)
		}
		mustClose(t, r.e)
		if !slices.Equal(dumpMarket(r.e.markets[0]), live) {
			t.Errorf("snapshot %v: the restart under other limits has another state", snapshot)
		}
		r.start()
		refused(nil, Amend{1, kept, 100, 7, 2, 0})
		if res := r.amend(Amend{1, moved, 1000, 100, 2, 0}); len(res.Events) < 3 {
			t.Errorf("an amend within the new limits: %+v", res)
		}
	}
}

// TestAmendedOrderAnswersToItsClientID: an order is placed again under its
// client_id after an amend. It is found by what it was placed with, and not
// by what it has now, live, after a replay and after a restart from a
// snapshot.
func TestAmendedOrderAnswersToItsClientID(t *testing.T) {
	ctx := context.Background()
	r := newAmendRig(t, Config{SegmentSize: minSegmentSize([]string{"A"}) + 10*minRecordSize})
	o := of(1, limitOrder("A", book.Buy, 100, 5))
	o.ClientID = "c-1"
	id := r.place(o)
	r.amend(Amend{1, id, 101, 7, 1, 0})
	changed := o
	changed.Price, changed.Qty = 101, 7
	check := func(when string) {
		t.Helper()
		if res, err := r.e.PlaceOrder(ctx, o); err != nil || res.OrderID != id || len(res.Events) > 0 || res.Status.Price != 101 || res.Status.Amends != 1 {
			t.Errorf("%s: placed again: %+v, %v; want order %d as it is", when, res, err, id)
		}
		if _, err := r.e.PlaceOrder(ctx, changed); !errors.Is(err, ErrClientIDReused) {
			t.Errorf("%s: placed with the amended values: %v", when, err)
		}
	}
	check("live")
	r.restart(func(*Config) {})
	check("after a replay")
	for range 12 {
		r.place(of(4, limitOrder("A", book.Buy, 1, 1)))
	}
	waitSnapshots(t, r.e)
	r.restart(func(*Config) {})
	if r.e.snaps.state[0].covered == 0 {
		t.Fatal("no snapshot")
	}
	check("after a restart from a snapshot")
}

// TestTradesOfAnAmendedOrder: the operator's list has the trades of an order
// before and after its amends under one order ID and with its account, as
// maker and as taker, and they add up to its filled quantity.
func TestTradesOfAnAmendedOrder(t *testing.T) {
	r := newAmendRig(t, Config{})
	id := r.place(of(1, limitOrder("A", book.Buy, 100, 10)))
	r.place(of(2, limitOrder("A", book.Sell, 100, 3))) // 3 as maker
	r.place(of(3, limitOrder("A", book.Sell, 102, 4)))
	r.amend(Amend{1, id, 102, 12, 1, 0})               // 4 as taker, 5 left
	r.place(of(2, limitOrder("A", book.Sell, 101, 1))) // 1 as maker
	r.amend(Amend{1, id, 102, 9, 2, 0})                // 1 left
	r.place(of(2, limitOrder("A", book.Sell, 101, 5))) // 1 as maker
	page, err := r.e.SettledTrades(context.Background(), "A", 0, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got [][4]uint64
	sum := book.Qty(0)
	for _, tr := range page.Trades {
		mine, account := tr.Maker, tr.MakerAccount
		if tr.TakerAccount == 1 {
			mine, account = tr.Taker, tr.TakerAccount
		}
		got = append(got, [4]uint64{uint64(mine), uint64(account), uint64(tr.Price), uint64(tr.Qty)})
		sum += tr.Qty
	}
	want := [][4]uint64{{uint64(id), 1, 100, 3}, {uint64(id), 1, 102, 4}, {uint64(id), 1, 102, 1}, {uint64(id), 1, 102, 1}}
	st, _, err := r.e.Order(context.Background(), id)
	if err != nil || !slices.Equal(got, want) || st.State != StateFilled || st.Qty != 9 || st.Filled != sum || sum != 9 {
		t.Errorf("trades %v, %d in all, want %v; the order is %+v, %v", got, sum, want, st, err)
	}
}

// TestAmendsWithinABatch: amends of one order that are taken from the queue
// at once see each other, though none is in effect when the batch is logged.
func TestAmendsWithinABatch(t *testing.T) {
	g := testclock.New(nil)
	r := newAmendRig(t, Config{Clock: g.Now})
	t.Cleanup(g.ReleaseAll)
	id := r.place(of(1, limitOrder("A", book.Buy, 100, 5)))
	stalled, release := g.Stall()
	replies := make(cancelReplies, 20)
	if _, err := r.e.SendOrder(replies, 0, limitOrder("A", book.Buy, 1, 1)); err != nil {
		t.Fatal(err)
	}
	<-stalled
	steps := []struct {
		a      Amend
		want   error
		events int
	}{
		{Amend{1, id, 101, 5, 1, 0}, nil, 3},
		{Amend{1, id, 101, 5, 1, 0}, nil, 0},           // sent again
		{Amend{1, id, 100, 5, 1, 0}, ErrAmendStale, 0}, // what the order had before the batch
		{Amend{1, id, 100, 5, 2, 0}, nil, 3},
		{Amend{1, id, 100, 4, 3, 0}, nil, 1},
		{Amend{1, id, 100, 4, 4, 0}, nil, 0}, // what the order has
		{Amend{1, id, 100, 3, 4, 0}, ErrAmendStale, 0},
		{Amend{1, id, 100, 3, 5, 0}, nil, 1},
	}
	for _, s := range steps {
		if err := r.e.SendAmend(replies, 0, s.a); err != nil {
			t.Fatal(err)
		}
	}
	release()
	<-replies
	for i, s := range steps {
		if got := <-replies; !errors.Is(got.Err, s.want) || len(got.Events) != s.events {
			t.Errorf("amend %d, %+v: %d events, %v; want %d, %v", i, s.a, len(got.Events), got.Err, s.events, s.want)
		}
	}
	if st, _, _ := r.e.Order(context.Background(), id); st.Amends != 5 || st.Price != 100 || st.Qty != 3 {
		t.Errorf("the order is %+v", st)
	}

	// So do a refused one, its copy and the next.
	post := of(1, limitOrder("A", book.Buy, 95, 5))
	post.TIF = book.PostOnly
	only := r.place(post)
	r.place(of(2, limitOrder("A", book.Sell, 105, 5)))
	stalled, release = g.Stall()
	if _, err := r.e.SendOrder(replies, 0, limitOrder("A", book.Buy, 1, 1)); err != nil {
		t.Fatal(err)
	}
	<-stalled
	refusal := []struct {
		a      Amend
		want   error
		events int
	}{
		{Amend{1, only, 105, 5, 1, 0}, ErrWouldTrade, 1},
		{Amend{1, only, 105, 5, 1, 0}, ErrWouldTrade, 0},
		{Amend{1, only, 96, 5, 1, 0}, ErrAmendStale, 0},
		{Amend{1, only, 96, 5, 2, 0}, nil, 3},
		{Amend{1, only, 105, 5, 1, 0}, ErrAmendStale, 0},
	}
	for _, s := range refusal {
		if err := r.e.SendAmend(replies, 0, s.a); err != nil {
			t.Fatal(err)
		}
	}
	release()
	<-replies
	for i, s := range refusal {
		if got := <-replies; !errors.Is(got.Err, s.want) || len(got.Events) != s.events {
			t.Errorf("amend %d, %+v: %d events, %v; want %d, %v", i, s.a, len(got.Events), got.Err, s.events, s.want)
		}
	}
	if _, err := r.e.CancelOrder(context.Background(), 1, only); err != nil {
		t.Fatal(err)
	}

	// One that was done before the batch is not logged, also behind a later one.
	stalled, release = g.Stall()
	if _, err := r.e.SendOrder(replies, 0, limitOrder("A", book.Buy, 1, 1)); err != nil {
		t.Fatal(err)
	}
	<-stalled
	done := Amend{1, id, 100, 3, 5, 0}
	for _, a := range []Amend{done, {1, id, 100, 2, 6, 0}, done} {
		if err := r.e.SendAmend(replies, 0, a); err != nil {
			t.Fatal(err)
		}
	}
	release()
	<-replies
	for i, want := range []error{nil, nil, ErrAmendStale} {
		if got := <-replies; !errors.Is(got.Err, want) || len(got.Events) != i%2 {
			t.Errorf("amend %d: %d events, %v; want %d, %v", i, len(got.Events), got.Err, i%2, want)
		}
	}
	if want := fmt.Sprintf(" %d records", 1+1+len(steps)+2+1+len(refusal)+1+1+1); !strings.HasSuffix(r.state(id), want) {
		t.Errorf("%s; want%s", r.state(id), want)
	}
}

// TestCancelOpenFindsAmendedOrders: an amend that queues an order again puts
// it behind orders placed after the operator's cancel was called, or after
// the account's last stream broke, and it is canceled all the same (D128,
// D132).
func TestCancelOpenFindsAmendedOrders(t *testing.T) {
	const early = cancelPage + 10
	t.Run("operator", func(t *testing.T) {
		cancelsAmended(t, early, func(e *Engine) func() {
			return func() {
				if n, err := e.CancelOpen(context.Background(), 1, "A"); err != nil || n != early {
					t.Errorf("%d canceled, %v; want the %d open before", n, err, early)
				}
			}
		})
	})
	t.Run("broken stream", func(t *testing.T) {
		cancelsAmended(t, early, func(e *Engine) func() { return follow(t, e, 1, nil, true).Broke })
	})
}

func cancelsAmended(t *testing.T, early int, begin func(e *Engine) (cancel func())) {
	ctx := context.Background()
	g := testclock.New(nil)
	r := newAmendRig(t, Config{Clock: g.Now})
	t.Cleanup(g.ReleaseAll)
	cancel := begin(r.e)
	var ids []book.OrderID
	for range early {
		ids = append(ids, r.place(of(1, limitOrder("A", book.Buy, 100, 1))))
	}
	stalled, release := g.Stall()
	done := make(chan struct{})
	go func() {
		defer close(done)
		cancel()
	}()
	<-stalled // on the first cancel, with the first page read
	replies := make(cancelReplies, 2)
	late, err := r.e.SendOrder(replies, 0, of(1, limitOrder("A", book.Buy, 100, 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.SendAmend(replies, 0, Amend{1, ids[early-1], 101, 1, 1, 0}); err != nil {
		t.Fatal(err)
	}
	release()
	<-done
	for range 2 {
		if rep := <-replies; rep.Err != nil || len(rep.Events) == 0 {
			t.Errorf("%+v", rep)
		}
	}
	open, _, err := r.e.OpenOrders(ctx, 1, "A", "", 0, 10)
	if err != nil || len(open) != 1 || open[0].ID != late {
		t.Errorf("open orders %+v, %v; want only the later one, %d", open, err, late)
	}
}

// TestAmendRecordHoldsItsNumber: an amend in the log has a number of four
// bytes, and any other length is damage.
func TestAmendRecordHoldsItsNumber(t *testing.T) {
	for _, tail := range []string{"", "abc", "abcde"} {
		b := appendRecord(nil, logRecord{cmd: book.Command{Kind: book.CommandCancel, OrderID: 1 << 16, Price: 1, Qty: 1}, clientID: tail})
		b[4] = byte(book.CommandAmend)
		if rec, err := decodePayload(b[4 : len(b)-4]); err == nil {
			t.Errorf("a number of %d bytes is read as %+v", len(tail), rec)
		}
	}
}
