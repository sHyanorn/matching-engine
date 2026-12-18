package book

import "fmt"

// Orders appends the book's resting orders to dst and returns it: the bids
// from the best price outward, then the asks, each level's orders in time
// priority. With [Book.LastSeq] they are a snapshot of the book: [Restore]
// rebuilds from them a book that emits the same events as this one for
// every later command. It costs O(N + P) for N resting orders and P levels.
func (b *Book) Orders(dst []Order) []Order {
	for _, s := range [...]Side{Buy, Sell} {
		for l := b.side(s).best; l != nil; l = l.next() {
			for o := l.head; o != nil; o = o.next {
				dst = append(dst, o.Order)
			}
		}
	}
	return dst
}

// Restore returns a book holding orders, whose last event had Seq lastSeq:
// the book that [Book.Orders] and [Book.LastSeq] were taken from, as far as
// any later command can tell. Each level's orders must come in time
// priority, as Orders lists them.
//
// It refuses, with an error that names the order at fault and no book, a
// list no book could have given at lastSeq: an order that is not a valid
// new order ([Command.Validate]) or not Limit GTC, two orders with one ID,
// and every state [Book.CheckInvariants] rejects, such as quantities that
// do not add up, a broken time priority, a RestedSeq above lastSeq or a
// crossed book. It refuses a lastSeq at or above 2^63, and so any RestedSeq
// there: a book takes about 29,000 years at ten million events a second to
// get there, and from near 2^64 a later event's Seq would wrap to 0.
func Restore(orders []Order, lastSeq uint64) (*Book, error) {
	if lastSeq >= 1<<63 {
		return nil, fmt.Errorf("book: restore: LastSeq %d is at or above 2^63", lastSeq)
	}
	b := New()
	b.seq = lastSeq
	for _, ord := range orders {
		c := Command{Kind: CommandNewOrder, OrderID: ord.ID, Side: ord.Side, Type: ord.Type, TIF: ord.TIF, Price: ord.Price, Qty: ord.Qty}
		switch r := c.Validate(); {
		case r != ReasonNone:
			return nil, fmt.Errorf("book: restore: order %d: %v", ord.ID, r)
		case ord.Type != Limit || ord.TIF != GTC:
			return nil, fmt.Errorf("book: restore: order %d: a %v %v order cannot rest", ord.ID, ord.Type, ord.TIF)
		case b.orders.get(ord.ID) != nil:
			return nil, fmt.Errorf("book: restore: order %d appears twice", ord.ID)
		}
		side := b.side(ord.Side)
		level := side.find(ord.Price)
		if level == nil {
			level = side.insert(ord.Price)
		}
		o := b.node(ord)
		level.pushBack(o)
		b.orders.put(o.ID, o)
	}
	if err := b.CheckInvariants(); err != nil {
		return nil, fmt.Errorf("book: restore: %w", err)
	}
	return b, nil
}
