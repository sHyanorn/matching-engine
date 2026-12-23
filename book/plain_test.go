package book

import (
	"cmp"
	"slices"
	"testing"
)

// plainBook is the book of SPEC §6 and D095 in its plainest form, to compare
// the real one with event by event: the resting orders in one slice, oldest
// first, which every command reads from the start.
type plainBook struct {
	orders []Order
	seq    uint64
}

// apply returns the events of c.
func (p *plainBook) apply(c Command) (evs []Event) {
	emit := func(e Event) {
		p.seq++
		e.Seq, e.Timestamp = p.seq, c.Timestamp
		evs = append(evs, e)
	}
	reject := func(r Reason) []Event {
		emit(Event{Kind: EventRejected, OrderID: c.OrderID, Reason: r})
		return evs
	}
	// level is the side of o's price level with its quantity and orders now.
	level := func(o Order) Event {
		e := Event{LevelSide: o.Side}
		for _, r := range p.orders {
			if r.Side == o.Side && r.Price == o.Price {
				e.LevelQty += r.Remaining
				e.LevelOrders++
			}
		}
		return e
	}
	if r := c.Validate(); r != ReasonNone {
		return reject(r)
	}
	at := slices.IndexFunc(p.orders, func(o Order) bool { return o.ID == c.OrderID })
	if c.Kind != CommandNewOrder {
		if at < 0 {
			return reject(ReasonUnknownOrder)
		}
		o := p.orders[at]
		p.orders = slices.Delete(p.orders, at, at+1)
		e := level(o)
		e.Kind, e.OrderID, e.Side, e.Price, e.Qty, e.Reason = EventCanceled, o.ID, o.Side, o.Price, o.Remaining, ReasonUserCancel
		if c.Kind == CommandOperatorCancel {
			e.Reason = ReasonOperatorCancel
		}
		emit(e)
		return evs
	}
	if at >= 0 {
		return reject(ReasonDuplicateOrderID)
	}

	// The orders c may trade with, the best price first and the oldest first
	// at each, and those of them before the first that c must not trade with.
	var makers []Order
	var crossable, reachable Qty
	for _, o := range p.orders {
		if o.Side != c.Side && (c.Type == Market || c.Side == Buy && o.Price <= c.Price || c.Side == Sell && o.Price >= c.Price) {
			makers = append(makers, o)
			crossable += o.Remaining
		}
	}
	slices.SortStableFunc(makers, func(a, b Order) int {
		if c.Side == Buy {
			return cmp.Compare(a.Price, b.Price)
		}
		return cmp.Compare(b.Price, a.Price)
	})
	own := slices.IndexFunc(makers, func(o Order) bool { return c.Owner != 0 && !c.AllowSelfTrade && o.Owner == c.Owner })
	if own >= 0 {
		makers = makers[:own]
	}
	for _, o := range makers {
		reachable += o.Remaining
	}
	switch {
	case c.TIF == FOK && crossable < c.Qty:
		return reject(ReasonFOKUnfillable)
	case c.TIF == FOK && reachable < c.Qty:
		return reject(ReasonSelfTrade)
	}

	emit(Event{Kind: EventAccepted, OrderID: c.OrderID, Side: c.Side, Price: c.Price, Qty: c.Qty})
	left := c.Qty
	for _, o := range makers {
		if left == 0 {
			break
		}
		q := min(left, o.Remaining)
		left -= q
		i := slices.IndexFunc(p.orders, func(r Order) bool { return r.ID == o.ID })
		p.orders[i].Filled += q
		if p.orders[i].Remaining -= q; p.orders[i].Remaining == 0 {
			p.orders = slices.Delete(p.orders, i, i+1)
		}
		e := level(o)
		e.Kind, e.OrderID, e.MakerID, e.Side, e.Price, e.Qty = EventTrade, c.OrderID, o.ID, c.Side, o.Price, q
		emit(e)
	}
	rest := Event{Kind: EventCanceled, OrderID: c.OrderID, Side: c.Side, Price: c.Price, Qty: left}
	switch {
	case left == 0:
	case own >= 0:
		rest.Reason = ReasonSelfTrade
		emit(rest)
	case c.TIF == GTC:
		o := Order{
			ID: c.OrderID, Side: c.Side, Type: c.Type, TIF: c.TIF, Owner: c.Owner, Price: c.Price,
			Qty: c.Qty, Filled: c.Qty - left, Remaining: left, Timestamp: c.Timestamp, RestedSeq: p.seq + 1,
		}
		p.orders = append(p.orders, o)
		e := level(o)
		e.Kind, e.OrderID, e.Side, e.Price, e.Qty = EventRested, o.ID, o.Side, o.Price, left
		emit(e)
	default:
		rest.Reason = ReasonIOCRemainder
		emit(rest)
	}
	return evs
}

// check compares the resting orders of b with p's.
func (p *plainBook) check(t *testing.T, b *Book) {
	t.Helper()
	if n := b.orders.len(); n != len(p.orders) {
		t.Fatalf("%d orders rest, %d in the plain book", n, len(p.orders))
	}
	for _, want := range p.orders {
		if o, ok := b.Order(want.ID); !ok || o != want {
			t.Fatalf("order %+v, %v; in the plain book %+v", o, ok, want)
		}
	}
}

// TestAgainstPlainBook applies random commands of seven owners and of nobody
// to a book and to a plainBook, and compares every event, and at the end every
// resting order. TestPropertyRandomCommands requires that such commands reach
// every type of order and every reason; FuzzBook compares the two as well.
func TestAgainstPlainBook(t *testing.T) {
	n := 20_000
	if testing.Short() {
		n = 2_000
	}
	for seed := range uint64(5) {
		b, plain := New(), &plainBook{}
		for i, c := range genCommands(100+seed, n) {
			if got, want := b.Apply(c, nil), plain.apply(c); !slices.Equal(got, want) {
				t.Fatalf("seed %d, command %d %+v:%s\nin the plain book:%s", seed, i, c, formatEvents(got), formatEvents(want))
			}
		}
		plain.check(t, b)
	}
}
