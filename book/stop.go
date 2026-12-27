package book

// stopBook holds the parked orders: two trees of queues like those of the
// book, by stop price, with the order that is triggered first at the front
// (D135). A parked order's level is that of its stop price. The orders have an
// index of their own, so that the book's stays small, and as fast, however
// many are parked.
type stopBook struct {
	buys  levelTree // lowest stop price first
	sells levelTree // highest stop price first
	index orderIndex
	// highest is the highest ID that was ever parked. The engine gives a new
	// order a higher one than those before it, so get spares most new orders
	// the look into the index (D139).
	highest OrderID
	// nextBuy and nextSell are the best prices of the two trees, or prices
	// that no trade reaches. They spare each match a look at two levels.
	nextBuy, nextSell Price
	reached           bool // a trade of the command has reached one of them
}

// newStopBook leaves the index to the first order that is parked, as a book
// of an idle symbol among thousands should be small.
func newStopBook() stopBook {
	return stopBook{buys: newLevelTree(Sell), sells: newLevelTree(Buy), nextBuy: MaxPrice + 1}
}

// get returns the parked order with this ID, or nil.
func (s *stopBook) get(id OrderID) *orderNode {
	if id > s.highest || s.index.len() == 0 {
		return nil
	}
	return s.index.get(id)
}

// side returns the tree of the parked orders on side sd.
func (s *stopBook) side(sd Side) *levelTree {
	if sd == Buy {
		return &s.buys
	}
	return &s.sells
}

// traded notes trades from price first to price last.
func (s *stopBook) traded(first, last Price) {
	if max(first, last) >= s.nextBuy || min(first, last) <= s.nextSell {
		s.reached = true
	}
}

// setNext follows a change of the trees.
func (s *stopBook) setNext() {
	s.nextBuy, s.nextSell = MaxPrice+1, 0
	if s.buys.best != nil {
		s.nextBuy = s.buys.best.price
	}
	if s.sells.best != nil {
		s.nextSell = s.sells.best.price
	}
}

// add puts o behind the other orders of its stop price.
func (s *stopBook) add(o *orderNode) {
	tree := s.side(o.Side)
	level := tree.find(o.StopPrice)
	if level == nil {
		level = tree.insert(o.StopPrice)
	}
	level.pushBack(o)
	if s.index.cur.slots == nil {
		s.index = newOrderIndex()
	}
	s.index.put(o.ID, o)
	s.highest = max(s.highest, o.ID)
	s.setNext()
}

// remove takes o out.
func (s *stopBook) remove(o *orderNode) {
	level := o.level
	level.unlinkOrder(o)
	s.index.del(o.ID)
	if level.head == nil {
		tree := s.side(o.Side)
		tree.remove(level)
		tree.release(level)
		s.setNext()
	}
}

// due returns the first order of side sd that trades at prices from low to
// high reach, or nil if they reach none.
func (s *stopBook) due(sd Side, low, high Price) *orderNode {
	level := s.side(sd).best
	if level == nil || sd == Buy && level.price > high || sd == Sell && level.price < low {
		return nil
	}
	return level.head
}

// stopReached reports whether the last trade has reached stop price p of an
// order on side s.
func (b *Book) stopReached(s Side, p Price) bool {
	return b.last != 0 && (s == Buy && b.last >= p || s == Sell && b.last <= p)
}

// rejectReached rejects cmd because its stop price is reached.
func (b *Book) rejectReached(out []Event, cmd *Command) []Event {
	return b.emit(out, cmd.Timestamp, Event{Kind: EventRejected, OrderID: cmd.OrderID, Price: b.last, Reason: ReasonStopReached})
}

// newStop handles a new order with a stop price, whose ID no other order has.
func (b *Book) newStop(out []Event, cmd *Command) []Event {
	if b.stopReached(cmd.Side, cmd.StopPrice) {
		return b.rejectReached(out, cmd)
	}
	out = b.emit(out, cmd.Timestamp, Event{
		Kind: EventAccepted, OrderID: cmd.OrderID, Side: cmd.Side, Price: cmd.Price, Qty: cmd.Qty,
	})
	o := b.node()
	o.Order = Order{
		ID: cmd.OrderID, Side: cmd.Side, Type: cmd.Type, TIF: cmd.TIF, Owner: cmd.Owner, Price: cmd.Price,
		Qty: cmd.Qty, Remaining: cmd.Qty, Timestamp: cmd.Timestamp, StopPrice: cmd.StopPrice,
	}
	return b.park(out, cmd.Timestamp, o)
}

// park parks o at the time ts.
func (b *Book) park(out []Event, ts int64, o *orderNode) []Event {
	b.stops.add(o)
	out = b.emit(out, ts, stopEvent(EventParked, o))
	o.RestedSeq = b.seq // the Seq of the Parked event just emitted
	return out
}

func stopEvent(kind EventKind, o *orderNode) Event {
	return Event{Kind: kind, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Remaining, LevelQty: Qty(o.StopPrice)}
}

// cancelStop cancels parked order o.
func (b *Book) cancelStop(out []Event, o *orderNode, ts int64, reason Reason) []Event {
	out = b.emit(out, ts, Event{Kind: EventCanceled, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Remaining, Reason: reason})
	b.stops.remove(o)
	b.release(o)
	return out
}

// amendStop gives parked order o the prices and the quantity of cmd. With less
// quantity and the same prices it keeps its place (D136).
func (b *Book) amendStop(out []Event, o *orderNode, cmd *Command) []Event {
	samePrices := cmd.StopPrice == o.StopPrice && cmd.Price == o.Price
	switch {
	case cmd.StopPrice == 0, (cmd.Price == 0) != (o.Type == Market):
		return b.reject(out, cmd, ReasonAmendMismatch)
	case samePrices && cmd.Qty == o.Qty:
		return out
	case b.stopReached(o.Side, cmd.StopPrice):
		return b.rejectReached(out, cmd)
	}
	keeps := samePrices && cmd.Qty < o.Qty
	if keeps {
		o.level.totalQty -= o.Qty - cmd.Qty
	} else {
		b.stops.remove(o)
	}
	o.Price, o.StopPrice, o.Qty, o.Remaining = cmd.Price, cmd.StopPrice, cmd.Qty, cmd.Qty
	amended := stopEvent(EventAmended, o)
	amended.MakerID = OrderID(o.Remaining)
	out = b.emit(out, cmd.Timestamp, amended)
	if keeps {
		return out
	}
	return b.park(out, cmd.Timestamp, o)
}

// trigger triggers the parked orders that the trades among out[from:], the
// events of cmd, reach, and those that the trades of these reach: one by one,
// a buy and a sell in turns, a buy first (D135).
func (b *Book) trigger(out []Event, from int, cmd *Command) []Event {
	low, high := MaxPrice+1, Price(0) // of the trades so far
	for side := Buy; ; side = side.Opposite() {
		for ; from < len(out); from++ {
			if e := &out[from]; e.Kind == EventTrade {
				low, high = min(low, e.Price), max(high, e.Price)
			}
		}
		o := b.stops.due(side, low, high)
		if o == nil {
			side = side.Opposite()
			if o = b.stops.due(side, low, high); o == nil {
				return out
			}
		}
		out = b.emit(out, cmd.Timestamp, stopEvent(EventTriggered, o))
		in := Command{
			OrderID: o.ID, Side: o.Side, Type: o.Type, TIF: o.TIF, Owner: o.Owner, AllowSelfTrade: cmd.AllowSelfTrade,
			Price: o.Price, Qty: o.Qty, StopPrice: o.StopPrice, Timestamp: cmd.Timestamp,
		}
		placed := o.Timestamp
		b.stops.remove(o)
		b.release(o)
		out = b.enter(out, &in, 0, placed)
	}
}
