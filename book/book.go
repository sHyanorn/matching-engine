package book

import "fmt"

// Book is the limit order book of one symbol: two trees of price levels, one
// per side, each level a FIFO queue of resting orders, plus an index from
// order ID to resting order for O(1) cancels. It is a single-threaded state
// machine: the engine owns one Book per symbol and calls Apply from one
// goroutine (D003), so nothing here takes a lock.
//
// The zero value is not usable; call [New]. A Book must not be copied.
type Book struct {
	bids   levelTree // best (highest) bid first
	asks   levelTree // best (lowest) ask first
	orders orderIndex
	seq    uint64 // Seq of the last event emitted
	last   Price  // of the last trade, 0 before the first

	stops stopBook // the parked orders (D135)

	// free holds the nodes of orders that have left the book, linked
	// through next, for rest to reuse (D039). A node joins it only after
	// the last event read from it has been emitted, and is reset then.
	// It never holds more nodes than the book has held resting and parked
	// orders at once.
	free *orderNode
}

// New returns an empty book.
func New() *Book {
	return &Book{
		bids:   newLevelTree(Buy),
		asks:   newLevelTree(Sell),
		orders: newOrderIndex(),
		stops:  newStopBook(),
	}
}

// Apply validates cmd, applies it, and appends the events it produced to out,
// which it returns, in the style of strconv.AppendInt:
//
//	buf = b.Apply(cmd, buf[:0])
//
// The events follow the grammar in the package documentation. A command that
// fails [Command.Validate] produces one Rejected event and changes nothing
// else, so Apply is safe on arbitrary input. Once out has grown large enough,
// Apply allocates only when an order comes to rest: its node, unless one is
// free for reuse, a level's node if the price is new and none of that side
// is free, and now and then a larger order index. The same goes for an order
// that is parked.
//
// The returned slice aliases out: the next call overwrites it, so a caller
// that hands events to another goroutine must copy them first.
//
// The functions below take cmd by pointer, as copying it from each to the
// next cost 2 to 3% (D095). None of them changes or keeps it.
func (b *Book) Apply(cmd Command, out []Event) []Event {
	if r := cmd.validate(); r != ReasonNone {
		return b.reject(out, &cmd, r)
	}
	switch cmd.Kind {
	case CommandCancel, CommandOperatorCancel:
		return b.cancel(out, &cmd)
	case CommandNewOrder, CommandAmend:
		from := len(out)
		if cmd.Kind == CommandNewOrder {
			out = b.newOrder(out, &cmd)
		} else {
			out = b.amend(out, &cmd)
		}
		if b.stops.reached {
			out = b.trigger(out, from, &cmd)
			b.stops.reached = false
		}
		return out
	}
	panic(fmt.Sprintf("book: Validate accepted command kind %d, which Apply does not handle", cmd.Kind)) // see D014
}

// Order returns a copy of the resting or parked order with this ID, and false
// if there is none. Filled and canceled orders are not kept (D013).
// The engine follows orders from the events instead; Order is how tests
// read the book's own view to check against.
func (b *Book) Order(id OrderID) (Order, bool) {
	o := b.orders.get(id)
	if o == nil {
		o = b.stops.get(id)
	}
	if o == nil {
		return Order{}, false
	}
	return o.Order, true
}

// LastSeq returns the Seq of the last event the book emitted, or 0 for a new
// book. A snapshot taken now reflects every event up to and including it.
func (b *Book) LastSeq() uint64 { return b.seq }

// LastPrice returns the price of the book's last trade, or 0 before the first.
func (b *Book) LastPrice() Price { return b.last }

// side returns the tree of resting orders on side s. s must be valid.
func (b *Book) side(s Side) *levelTree {
	if s == Buy {
		return &b.bids
	}
	return &b.asks
}

// emit numbers e, stamps it with the command's timestamp and appends it.
// Every event goes through here, which is what makes Seq gap-free.
func (b *Book) emit(out []Event, ts int64, e Event) []Event {
	b.seq++
	e.Seq = b.seq
	e.Timestamp = ts
	return append(out, e)
}

func (b *Book) reject(out []Event, cmd *Command, r Reason) []Event {
	return b.emit(out, cmd.Timestamp, Event{Kind: EventRejected, OrderID: cmd.OrderID, Reason: r})
}

// newOrder handles a valid new-order command: stateful checks, then matching
// against the opposite side, then the remainder rests or is canceled.
func (b *Book) newOrder(out []Event, cmd *Command) []Event {
	if b.orders.get(cmd.OrderID) != nil || b.stops.get(cmd.OrderID) != nil {
		return b.reject(out, cmd, ReasonDuplicateOrderID)
	}
	if cmd.StopPrice != 0 {
		return b.newStop(out, cmd)
	}
	if cmd.TIF == FOK && b.available(cmd) < cmd.Qty {
		// SPEC §6.4 and D010: all or nothing, decided before any trade.
		return b.reject(out, cmd, ReasonFOKUnfillable)
	}
	if cmd.TIF == FOK && cmd.Owner != 0 && !cmd.AllowSelfTrade && b.meetsOwner(cmd) {
		return b.reject(out, cmd, ReasonSelfTrade)
	}
	if cmd.TIF == PostOnly && b.reaches(cmd) {
		return b.reject(out, cmd, ReasonWouldTrade)
	}
	out = b.emit(out, cmd.Timestamp, Event{
		Kind: EventAccepted, OrderID: cmd.OrderID, Side: cmd.Side, Price: cmd.Price, Qty: cmd.Qty,
	})
	out, remaining, self := b.match(out, cmd)
	switch {
	case remaining == 0:
		// Fully filled: the order's last event was its last Trade.
		return out
	case cmd.TIF.rests() && !self:
		return b.rest(out, cmd, remaining, 0, cmd.Timestamp)
	}
	return b.cancelRest(out, cmd, remaining, self)
}

// enter is the end of newOrder for an order that is not new: it matches the
// order of cmd, whose Qty is what is open of it, and rests or cancels what is
// left. filled is what of the order traded before, and placed is the Timestamp
// of its own command. newOrder does without the call, which costs it time
// (D139).
func (b *Book) enter(out []Event, cmd *Command, filled Qty, placed int64) []Event {
	out, remaining, self := b.match(out, cmd)
	switch {
	case remaining == 0:
		// Fully filled: the order's last event was its last Trade.
		return out
	case cmd.TIF.rests() && !self:
		return b.rest(out, cmd, remaining, filled, placed)
	}
	return b.cancelRest(out, cmd, remaining, self)
}

// cancelRest cancels what is left of an IOC, of a market order (which is always
// IOC or FOK), or of an order that reached its owner's (self): it never rests.
func (b *Book) cancelRest(out []Event, cmd *Command, remaining Qty, self bool) []Event {
	why := ReasonIOCRemainder
	if self {
		why = ReasonSelfTrade
	}
	return b.emit(out, cmd.Timestamp, Event{
		Kind: EventCanceled, OrderID: cmd.OrderID, Side: cmd.Side, Price: cmd.Price, Qty: remaining, Reason: why,
	})
}

// crosses reports whether an incoming order cmd may trade at price p: a
// market order trades at any price, a limit order at its limit or better.
func crosses(cmd *Command, p Price) bool {
	return cmd.Type == Market || cmd.Side.Crosses(cmd.Price, p)
}

// reaches reports whether the best opposite price is one cmd may trade at.
func (b *Book) reaches(cmd *Command) bool {
	best := b.side(cmd.Side.Opposite()).best
	return best != nil && crosses(cmd, best.price)
}

// match trades the incoming order cmd against the opposite side, best price
// first and in time priority within a price, until it is filled, the best
// opposite price no longer crosses, or the next order is its own owner's and
// it may not trade with that (D095). Every trade is at the resting (maker)
// order's price (SPEC §6.1). It returns the quantity left untraded, and
// whether the owner's order stopped it.
func (b *Book) match(out []Event, cmd *Command) (_ []Event, remaining Qty, self bool) {
	opposite := b.side(cmd.Side.Opposite())
	remaining = cmd.Qty
	first := len(out)
levels:
	for remaining > 0 {
		level := opposite.best
		if level == nil || !crosses(cmd, level.price) {
			break
		}
		for remaining > 0 && level.head != nil {
			maker := level.head
			if maker.Owner == cmd.Owner && cmd.Owner != 0 && !cmd.AllowSelfTrade {
				self = true
				break levels
			}
			q := min(remaining, maker.Remaining)
			remaining -= q
			maker.Filled += q
			maker.Remaining -= q
			level.totalQty -= q
			filled := maker.Remaining == 0
			if filled {
				level.unlinkOrder(maker) // subtracts the maker's Remaining, now 0
				b.orders.del(maker.ID)
			}
			out = b.emit(out, cmd.Timestamp, Event{
				Kind: EventTrade, OrderID: cmd.OrderID, MakerID: maker.ID, Side: cmd.Side,
				Price: level.price, Qty: q, LevelSide: cmd.Side.Opposite(), LevelQty: level.totalQty,
				LevelOrders: level.count,
			})
			if filled {
				b.release(maker) // after its last event, which read maker.ID
			}
		}
		if level.head == nil {
			opposite.remove(level)
			opposite.release(level) // after its last event, which read level
		}
	}
	if remaining < cmd.Qty {
		b.last = out[len(out)-1].Price
		b.stops.traded(out[first].Price, b.last)
	}
	return out, remaining, self
}

// available returns the quantity resting on the opposite side at prices cmd
// crosses, adding whole levels from the best price outward until the total
// reaches at least cmd.Qty, so the result may exceed cmd.Qty. It is the FOK
// pre-check, and it walks only the levels a fill would consume.
func (b *Book) available(cmd *Command) Qty {
	var total Qty
	for level := b.side(cmd.Side.Opposite()).best; level != nil && total < cmd.Qty; level = level.next() {
		if !crosses(cmd, level.price) {
			break
		}
		total += level.totalQty
	}
	return total
}

// meetsOwner reports whether cmd, which the levels it crosses can fill, would
// reach a resting order of its own owner before it is filled. It walks the
// orders a fill would consume, one by one.
func (b *Book) meetsOwner(cmd *Command) bool {
	left := cmd.Qty
	for level := b.side(cmd.Side.Opposite()).best; level != nil; level = level.next() {
		for o := level.head; o != nil; o = o.next {
			if o.Owner == cmd.Owner {
				return true
			}
			if left -= o.Remaining; left <= 0 {
				return false
			}
		}
	}
	return false
}

// rest puts the untraded remainder of a limit order at the tail of its
// price level, creating the level if the price is new. match stopped because
// the opposite best no longer crosses, so the book stays uncrossed. filled and
// placed are those of enter.
func (b *Book) rest(out []Event, cmd *Command, remaining, filled Qty, placed int64) []Event {
	own := b.side(cmd.Side)
	level := own.find(cmd.Price)
	if level == nil {
		level = own.insert(cmd.Price)
	}
	o := b.node()
	o.Order = Order{
		ID: cmd.OrderID, Side: cmd.Side, Type: cmd.Type, TIF: cmd.TIF, Owner: cmd.Owner, Price: cmd.Price,
		Qty: filled + cmd.Qty, Filled: filled + cmd.Qty - remaining, Remaining: remaining, Timestamp: placed, StopPrice: cmd.StopPrice,
	}
	level.pushBack(o)
	b.orders.put(o.ID, o)
	out = b.emit(out, cmd.Timestamp, Event{
		Kind: EventRested, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: remaining,
		LevelSide: o.Side, LevelQty: level.totalQty, LevelOrders: level.count,
	})
	o.RestedSeq = b.seq // the Seq of the Rested event just emitted
	return out
}

// cancel removes a resting or parked order: an O(1) index lookup and queue
// unlink, plus O(log P) to remove its level if the order was the last one
// there.
func (b *Book) cancel(out []Event, cmd *Command) []Event {
	reason := ReasonUserCancel
	if cmd.Kind == CommandOperatorCancel {
		reason = ReasonOperatorCancel
	}
	if o := b.orders.get(cmd.OrderID); o != nil {
		return b.remove(out, o, cmd.Timestamp, EventCanceled, reason)
	}
	if o := b.stops.get(cmd.OrderID); o != nil {
		return b.cancelStop(out, o, cmd.Timestamp, reason)
	}
	return b.reject(out, cmd, ReasonUnknownOrder)
}

// amend gives a resting order the price and the total quantity of cmd. With
// less quantity at its price the order keeps its place. Otherwise it leaves
// its level, and what is open of it is matched and rests as a new order
// would, at the time cmd was applied, but with the Timestamp of its own
// command.
func (b *Book) amend(out []Event, cmd *Command) []Event {
	o := b.orders.get(cmd.OrderID)
	if o == nil {
		if s := b.stops.get(cmd.OrderID); s != nil {
			return b.amendStop(out, s, cmd)
		}
		return b.reject(out, cmd, ReasonUnknownOrder)
	}
	switch {
	case cmd.StopPrice != 0:
		return b.reject(out, cmd, ReasonAmendMismatch)
	case cmd.Qty <= o.Filled:
		return b.remove(out, o, cmd.Timestamp, EventCanceled, ReasonAmended)
	case cmd.Price == o.Price && cmd.Qty == o.Qty:
		return out
	}
	amended := Event{
		Kind: EventAmended, OrderID: o.ID, MakerID: OrderID(cmd.Qty - o.Filled), Side: o.Side, Price: cmd.Price, Qty: cmd.Qty,
	}
	if cmd.Price == o.Price && cmd.Qty < o.Qty {
		less := o.Qty - cmd.Qty
		o.Qty -= less
		o.Remaining -= less
		o.level.totalQty -= less
		amended.LevelSide, amended.LevelQty, amended.LevelOrders = o.Side, o.level.totalQty, o.level.count
		return b.emit(out, cmd.Timestamp, amended)
	}
	in := Command{
		OrderID: o.ID, Side: o.Side, Type: o.Type, TIF: o.TIF, Owner: o.Owner, AllowSelfTrade: cmd.AllowSelfTrade,
		Price: cmd.Price, Qty: cmd.Qty - o.Filled, StopPrice: o.StopPrice, Timestamp: cmd.Timestamp,
	}
	if in.TIF == PostOnly && b.reaches(&in) {
		return b.reject(out, cmd, ReasonWouldTrade)
	}
	filled, placed := o.Filled, o.Timestamp
	out = b.emit(out, cmd.Timestamp, amended)
	out = b.remove(out, o, cmd.Timestamp, EventDequeued, ReasonNone)
	return b.enter(out, &in, filled, placed)
}

// remove takes resting order o out of the book, with an event of kind for
// what was left of it.
func (b *Book) remove(out []Event, o *orderNode, ts int64, kind EventKind, reason Reason) []Event {
	level := o.level
	level.unlinkOrder(o)
	b.orders.del(o.ID)
	emptied := level.head == nil
	if emptied {
		b.side(o.Side).remove(level)
	}
	out = b.emit(out, ts, Event{
		Kind: kind, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Remaining,
		Reason: reason, LevelSide: o.Side, LevelQty: level.totalQty, LevelOrders: level.count,
	})
	if emptied {
		b.side(o.Side).release(level) // after its last event, which read level
	}
	b.release(o) // after its last event, which read o
	return out
}

// node returns a node that holds nothing: a free one, which release has reset,
// or a new one if none is free.
func (b *Book) node() *orderNode {
	o := b.free
	if o == nil {
		return new(orderNode)
	}
	b.free, o.next = o.next, nil
	return o
}

// release resets o and puts it on the free list. o must have left its
// queue and the order index, and every event read from it must have been
// emitted: the reset zeroes the order, so a read after release finds ID 0.
func (b *Book) release(o *orderNode) {
	*o = orderNode{next: b.free}
	b.free = o
}
