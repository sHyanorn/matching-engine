package book

import (
	"cmp"
	"slices"
	"testing"
)

// plainBook is the book of the package documentation in its plainest form, to
// compare the real one with event by event: the resting orders in one slice,
// oldest first, which every command reads from the start.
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
	// emitAt emits e, of order o at its price, with o's level as it is now.
	// The side of a trade is the taker's, which is not o's.
	emitAt := func(o Order, e Event) {
		e.Side, e.Price, e.LevelSide = o.Side, o.Price, o.Side
		if e.Kind == EventTrade {
			e.Side = o.Side.Opposite()
		}
		for _, r := range p.orders {
			if r.Side == o.Side && r.Price == o.Price {
				e.LevelQty += r.Remaining
				e.LevelOrders++
			}
		}
		emit(e)
	}
	if r := c.Validate(); r != ReasonNone {
		return reject(r)
	}
	at := slices.IndexFunc(p.orders, func(o Order) bool { return o.ID == c.OrderID })
	if c.Kind == CommandNewOrder {
		if at >= 0 {
			return reject(ReasonDuplicateOrderID)
		}
		o := Order{
			ID: c.OrderID, Side: c.Side, Type: c.Type, TIF: c.TIF, Owner: c.Owner, Price: c.Price,
			Qty: c.Qty, Remaining: c.Qty, Timestamp: c.Timestamp,
		}
		makers, own, why := p.makers(o, c.AllowSelfTrade)
		if why != ReasonNone {
			return reject(why)
		}
		emit(Event{Kind: EventAccepted, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty})
		p.trade(o, makers, own, emit, emitAt)
		return evs
	}

	if at < 0 {
		return reject(ReasonUnknownOrder)
	}
	o := p.orders[at]
	why := map[CommandKind]Reason{CommandCancel: ReasonUserCancel, CommandOperatorCancel: ReasonOperatorCancel, CommandAmend: ReasonAmended}[c.Kind]
	if c.Kind == CommandAmend && c.Qty > o.Filled {
		n := o
		n.Price, n.Qty, n.Remaining = c.Price, c.Qty, c.Qty-o.Filled
		amended := Event{Kind: EventAmended, OrderID: o.ID, MakerID: OrderID(n.Remaining), Side: o.Side, Price: n.Price, Qty: n.Qty}
		switch {
		case n == o: // nothing changes
			return nil
		case n.Price == o.Price && n.Qty < o.Qty: // it keeps its place
			p.orders[at] = n
			emitAt(n, amended)
			return evs
		}
		makers, own, why := p.makers(n, c.AllowSelfTrade)
		if why != ReasonNone {
			return reject(why)
		}
		emit(amended)
		p.orders = slices.Delete(p.orders, at, at+1)
		emitAt(o, Event{Kind: EventDequeued, OrderID: o.ID, Qty: o.Remaining})
		p.trade(n, makers, own, emit, emitAt)
		return evs
	}
	p.orders = slices.Delete(p.orders, at, at+1)
	emitAt(o, Event{Kind: EventCanceled, OrderID: o.ID, Qty: o.Remaining, Reason: why})
	return evs
}

// makers returns the orders that o, which does not rest, may trade with: the
// best price first, the oldest first at each, and those before the first of
// its owner's, unless allow. own says that there is one of those. why is the
// reason o is refused for, if it is.
func (p *plainBook) makers(o Order, allow bool) (makers []Order, own bool, why Reason) {
	var crossable, reachable Qty
	for _, r := range p.orders {
		if r.Side != o.Side && (o.Type == Market || o.Side == Buy && r.Price <= o.Price || o.Side == Sell && r.Price >= o.Price) {
			makers = append(makers, r)
			crossable += r.Remaining
		}
	}
	slices.SortStableFunc(makers, func(a, b Order) int {
		if o.Side == Buy {
			return cmp.Compare(a.Price, b.Price)
		}
		return cmp.Compare(b.Price, a.Price)
	})
	if o.TIF == PostOnly && len(makers) > 0 {
		return nil, false, ReasonWouldTrade
	}
	if i := slices.IndexFunc(makers, func(r Order) bool { return o.Owner != 0 && !allow && r.Owner == o.Owner }); i >= 0 {
		makers, own = makers[:i], true
	}
	for _, r := range makers {
		reachable += r.Remaining
	}
	switch {
	case o.TIF == FOK && crossable < o.Remaining:
		return nil, false, ReasonFOKUnfillable
	case o.TIF == FOK && reachable < o.Remaining:
		return nil, false, ReasonSelfTrade
	}
	return makers, own, ReasonNone
}

// trade trades o with makers in turn. What is left of it then rests, behind
// every order so far, or is canceled.
func (p *plainBook) trade(o Order, makers []Order, own bool, emit func(Event), emitAt func(Order, Event)) {
	for _, m := range makers {
		if o.Remaining == 0 {
			break
		}
		q := min(o.Remaining, m.Remaining)
		o.Filled, o.Remaining = o.Filled+q, o.Remaining-q
		i := slices.IndexFunc(p.orders, func(r Order) bool { return r.ID == m.ID })
		p.orders[i].Filled += q
		if p.orders[i].Remaining -= q; p.orders[i].Remaining == 0 {
			p.orders = slices.Delete(p.orders, i, i+1)
		}
		emitAt(m, Event{Kind: EventTrade, OrderID: o.ID, MakerID: m.ID, Qty: q})
	}
	switch {
	case o.Remaining == 0:
	case own:
		emit(Event{Kind: EventCanceled, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Remaining, Reason: ReasonSelfTrade})
	case o.TIF == IOC:
		emit(Event{Kind: EventCanceled, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Remaining, Reason: ReasonIOCRemainder})
	default:
		o.RestedSeq = p.seq + 1
		p.orders = append(p.orders, o)
		emitAt(o, Event{Kind: EventRested, OrderID: o.ID, Qty: o.Remaining})
	}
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
