package book

import "fmt"

// Orders appends the book's resting orders to dst and returns it: the bids
// from the best price outward, then the asks, each level's orders in time
// priority. With [Book.Stops], [Book.LastPrice] and [Book.LastSeq] they are a
// snapshot of the book: [Restore] rebuilds from them a book that emits the
// same events as this one for every later command. It costs O(N + P) for N
// resting orders and P levels.
func (b *Book) Orders(dst []Order) []Order {
	return b.asks.orders(b.bids.orders(dst))
}

// Stops appends the parked orders to dst and returns it: the buys and then
// the sells, each side's in the order in which they would be triggered.
func (b *Book) Stops(dst []Order) []Order {
	return b.stops.sells.orders(b.stops.buys.orders(dst))
}

// orders appends the orders of t's levels to dst, best level first.
func (t *levelTree) orders(dst []Order) []Order {
	for l := t.best; l != nil; l = l.next() {
		for o := l.head; o != nil; o = o.next {
			dst = append(dst, o.Order)
		}
	}
	return dst
}

// Restore returns a book holding orders and the parked stops, whose last trade
// was at lastPrice and whose last event had Seq lastSeq: the book that
// [Book.Orders], [Book.Stops], [Book.LastPrice] and [Book.LastSeq] were taken
// from, as far as any later command can tell. Each level's orders must come in
// time priority, as Orders and Stops list them. A lastPrice of 0 stands for no
// trade, or for one that nobody knows any more: then a stop order is parked
// whatever its stop price.
//
// It refuses, with an error that names the order at fault and no book, an
// order that is not a valid new order ([Command.Validate]), one among orders
// that cannot rest or among stops without a stop price, two orders with one
// ID, and every state [Book.CheckInvariants] rejects: quantities that do not
// add up, a broken time priority within a level, a RestedSeq above lastSeq, a
// crossed book or a stop price that lastPrice has reached. It refuses a lastSeq
// at or above 2^63, and so any RestedSeq there: a book takes about 29,000
// years at ten million events a second to get there, and from near 2^64 a
// later event's Seq would wrap to 0.
func Restore(orders, stops []Order, lastPrice Price, lastSeq uint64) (*Book, error) {
	if lastSeq >= 1<<63 {
		return nil, fmt.Errorf("book: restore: LastSeq %d is at or above 2^63", lastSeq)
	}
	if lastPrice < 0 || lastPrice > MaxPrice {
		return nil, fmt.Errorf("book: restore: LastPrice %d is not a price", lastPrice)
	}
	b := New()
	b.seq, b.last = lastSeq, lastPrice
	check := func(ord Order) error {
		c := Command{
			Kind: CommandNewOrder, OrderID: ord.ID, Side: ord.Side, Type: ord.Type, TIF: ord.TIF, Price: ord.Price, Qty: ord.Qty, StopPrice: ord.StopPrice,
		}
		if r := c.Validate(); r != ReasonNone {
			return fmt.Errorf("book: restore: order %d: %v", ord.ID, r)
		}
		if b.orders.get(ord.ID) != nil || b.stops.get(ord.ID) != nil {
			return fmt.Errorf("book: restore: order %d appears twice", ord.ID)
		}
		return nil
	}
	for _, ord := range orders {
		if err := check(ord); err != nil {
			return nil, err
		}
		if !ord.TIF.rests() {
			return nil, fmt.Errorf("book: restore: order %d: a %v %v order cannot rest", ord.ID, ord.Type, ord.TIF)
		}
		side := b.side(ord.Side)
		level := side.find(ord.Price)
		if level == nil {
			level = side.insert(ord.Price)
		}
		o := b.node()
		o.Order = ord
		level.pushBack(o)
		b.orders.put(o.ID, o)
	}
	for _, ord := range stops {
		if err := check(ord); err != nil {
			return nil, err
		}
		if ord.StopPrice == 0 {
			return nil, fmt.Errorf("book: restore: order %d is parked without a stop price", ord.ID)
		}
		o := b.node()
		o.Order = ord
		b.stops.add(o)
	}
	if err := b.CheckInvariants(); err != nil {
		return nil, fmt.Errorf("book: restore: %w", err)
	}
	return b, nil
}
