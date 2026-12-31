package book

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"testing"
)

// plainBook is the book of the package documentation in its plainest form, to
// compare the real one with event by event: the resting orders in one slice,
// oldest first, which every command reads from the start, and the parked ones
// in another.
type plainBook struct {
	orders  []Order
	stops   []Order
	reached map[OrderID]bool // of stops, since the command began
	last    Price            // of the last trade, 0 before the first
	seq     uint64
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
			p.last = e.Price
			for _, s := range p.stops {
				p.reached[s.ID] = p.reached[s.ID] || reaches(e.Price, s)
			}
		}
		for _, r := range p.orders {
			if r.Side == o.Side && r.Price == o.Price {
				e.LevelQty += r.Remaining
				e.LevelOrders++
			}
		}
		emit(e)
	}
	// park puts o behind the parked orders.
	park := func(o Order) {
		o.RestedSeq = p.seq + 1
		p.stops = append(p.stops, o)
		emit(Event{Kind: EventParked, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty, LevelQty: Qty(o.StopPrice)})
	}
	stopReached := Event{Kind: EventRejected, OrderID: c.OrderID, Price: p.last, Reason: ReasonStopReached}
	if r := c.Validate(); r != ReasonNone {
		return reject(r)
	}
	p.reached = map[OrderID]bool{}
	at := slices.IndexFunc(p.orders, func(o Order) bool { return o.ID == c.OrderID })
	parked := slices.IndexFunc(p.stops, func(o Order) bool { return o.ID == c.OrderID })
	if c.Kind == CommandNewOrder {
		if at >= 0 || parked >= 0 {
			return reject(ReasonDuplicateOrderID)
		}
		o := Order{
			ID: c.OrderID, Side: c.Side, Type: c.Type, TIF: c.TIF, Owner: c.Owner, Price: c.Price,
			Qty: c.Qty, Remaining: c.Qty, Timestamp: c.Timestamp, StopPrice: c.StopPrice,
		}
		if o.StopPrice != 0 {
			if reaches(p.last, o) {
				emit(stopReached)
				return evs
			}
			emit(Event{Kind: EventAccepted, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty})
			park(o)
			return evs
		}
		makers, own, why := p.makers(o, c.AllowSelfTrade)
		if why != ReasonNone {
			return reject(why)
		}
		emit(Event{Kind: EventAccepted, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty})
		p.trade(o, makers, own, emit, emitAt)
		p.trigger(c.AllowSelfTrade, emit, emitAt)
		return evs
	}

	why := map[CommandKind]Reason{CommandCancel: ReasonUserCancel, CommandOperatorCancel: ReasonOperatorCancel, CommandAmend: ReasonAmended}[c.Kind]
	if parked >= 0 {
		o := p.stops[parked]
		if c.Kind != CommandAmend {
			p.stops = slices.Delete(p.stops, parked, parked+1)
			emit(Event{Kind: EventCanceled, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty, Reason: why})
			return evs
		}
		n := o
		n.Price, n.StopPrice, n.Qty, n.Remaining = c.Price, c.StopPrice, c.Qty, c.Qty
		switch {
		case c.StopPrice == 0, o.Type == Market && c.Price != 0, o.Type == Limit && c.Price == 0:
			return reject(ReasonAmendMismatch)
		case n == o:
			return nil
		case reaches(p.last, n):
			emit(stopReached)
			return evs
		}
		amended := Event{Kind: EventAmended, OrderID: o.ID, MakerID: OrderID(n.Qty), Side: o.Side, Price: n.Price, Qty: n.Qty, LevelQty: Qty(n.StopPrice)}
		if n.Price == o.Price && n.StopPrice == o.StopPrice && n.Qty < o.Qty { // it keeps its place
			p.stops[parked] = n
		} else {
			amended.LevelOrders = 1
			n.RestedSeq = p.seq + 1
			p.stops = append(slices.Delete(p.stops, parked, parked+1), n)
		}
		emit(amended)
		return evs
	}
	if at < 0 {
		return reject(ReasonUnknownOrder)
	}
	if c.StopPrice != 0 {
		return reject(ReasonAmendMismatch)
	}
	o := p.orders[at]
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
		p.trigger(c.AllowSelfTrade, emit, emitAt)
		return evs
	}
	p.orders = slices.Delete(p.orders, at, at+1)
	emitAt(o, Event{Kind: EventCanceled, OrderID: o.ID, Qty: o.Remaining, Reason: why})
	return evs
}

// reaches reports whether a trade at price last reaches the stop price of o. A
// last of 0 is no trade.
func reaches(last Price, o Order) bool {
	return last != 0 && (o.Side == Buy && last >= o.StopPrice || o.Side == Sell && last <= o.StopPrice)
}

// trigger triggers the parked orders that a trade of the command has reached,
// a buy and a sell in turns, and those that the trades of these reach.
func (p *plainBook) trigger(allow bool, emit func(Event), emitAt func(Order, Event)) {
	// next returns the index in stops of the order of side that goes first, or
	// -1 if none is reached. The oldest comes first in stops.
	next := func(side Side) int {
		first := -1
		for i, o := range p.stops {
			if o.Side != side || !p.reached[o.ID] {
				continue
			}
			if first < 0 || side == Buy && o.StopPrice < p.stops[first].StopPrice || side == Sell && o.StopPrice > p.stops[first].StopPrice {
				first = i
			}
		}
		return first
	}
	for side := Buy; ; side = side.Opposite() {
		i := next(side)
		if i < 0 {
			side = side.Opposite()
			i = next(side)
		}
		if i < 0 {
			return
		}
		o := p.stops[i]
		p.stops = slices.Delete(p.stops, i, i+1)
		emit(Event{Kind: EventTriggered, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty, LevelQty: Qty(o.StopPrice)})
		makers, own, _ := p.makers(o, allow) // neither FOK nor PostOnly, so never refused
		p.trade(o, makers, own, emit, emitAt)
	}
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

// check compares the resting and parked orders of b with p's.
func (p *plainBook) check(t *testing.T, b *Book) {
	t.Helper()
	if n, stops := b.orders.len(), b.stops.index.len(); n != len(p.orders) || stops != len(p.stops) {
		t.Fatalf("%d orders rest and %d are parked, %d and %d in the plain book", n, stops, len(p.orders), len(p.stops))
	}
	for _, want := range slices.Concat(p.orders, p.stops) {
		if o, ok := b.Order(want.ID); !ok || o != want {
			t.Fatalf("order %+v, %v; in the plain book %+v", o, ok, want)
		}
	}
}

// TestAgainstPlainBook applies random commands of seven owners and of nobody
// to a book and to a plainBook, and compares every event, and at the end every
// order. TestPropertyRandomCommands requires that such commands reach
// every type of order and every reason; FuzzBook compares the two as well. The
// commands of random fuzz inputs are there for the turns of buys and sells:
// their few prices make one command trigger both.
func TestAgainstPlainBook(t *testing.T) {
	n, inputs := 20_000, 1_000
	if testing.Short() {
		n, inputs = 2_000, 200
	}
	commands, triggered, turns := 0, 0, 0
	compare := func(name string, seed int, cmds []Command) {
		b, plain := New(), &plainBook{}
		for i, c := range cmds {
			got, want := b.Apply(c, nil), plain.apply(c)
			if !slices.Equal(got, want) {
				t.Fatalf("%s %d, command %d %+v:%s\nin the plain book:%s", name, seed, i, c, formatEvents(got), formatEvents(want))
			}
			var sides [Sell + 1]int
			for _, e := range got {
				if e.Kind == EventTriggered {
					sides[e.Side]++
				}
			}
			triggered += sides[Buy] + sides[Sell]
			if min(sides[Buy], sides[Sell]) > 0 && sides[Buy]+sides[Sell] > 2 {
				turns++
			}
		}
		plain.check(t, b)
		commands += len(cmds)
	}
	for seed := range 5 {
		compare("seed", seed, genCommands(100+uint64(seed), n))
	}
	r := rand.New(rand.NewPCG(135, 1))
	data := make([]byte, fuzzCommandSize*maxFuzzCommands)
	for input := range inputs {
		for i := range data {
			data[i] = byte(r.Uint32())
		}
		compare("input", input, decodeCommands(data))
	}
	if turns == 0 {
		t.Error("no command triggered three orders of both sides")
	}
	t.Logf("%d commands compared; %d orders triggered, %d commands triggered three and more of both sides", commands, triggered, turns)
}
