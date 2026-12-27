package book

import (
	"cmp"
	"fmt"
	"slices"
)

// This file holds the test oracles that follow a book from its event stream
// alone, so the property and fuzz tests never take an expected value from
// the state of the book under test.

// restingModel is the book as the event stream describes it: every order that
// rested or was parked and has not yet been filled or canceled, with the
// quantities and the time priority (RestedSeq) the events imply, and the price
// of the last trade.
type restingModel struct {
	orders map[OrderID]Order
	parked map[OrderID]Order
	last   Price
}

func newRestingModel() *restingModel {
	return &restingModel{orders: make(map[OrderID]Order), parked: make(map[OrderID]Order)}
}

// step checks evs, the events of c, with what the model holds, and records
// them: first those of c's own order, then those of each order that c
// triggers, which has to be the one whose turn it is, and at the end no
// parked order may be left that a trade of c reached.
func (m *restingModel) step(c Command, evs []Event) error {
	// upTo returns the events before the next Triggered one, from evs[i] on.
	upTo := func(evs []Event, i int) []Event {
		for ; i < len(evs); i++ {
			if evs[i].Kind == EventTriggered {
				break
			}
		}
		return evs[:i]
	}
	var traded []Price
	record := func(c Command, evs []Event) error {
		for _, e := range evs {
			if e.Kind == EventTrade {
				traded = append(traded, e.Price)
			}
		}
		return m.record(c, evs)
	}
	own := upTo(evs, 0)
	if err := checkCommandEvents(c, own, m.orders, m.parked, m.last); err != nil {
		return err
	}
	if err := record(c, own); err != nil {
		return err
	}
	evs = evs[len(own):]
	for side := Buy; ; side = side.Opposite() {
		o, ok := m.next(side, traded)
		if !ok {
			side = side.Opposite()
			o, ok = m.next(side, traded)
		}
		switch {
		case !ok && len(evs) > 0:
			return fmt.Errorf("order %d is triggered, but no trade reached it", evs[0].OrderID)
		case !ok:
			return nil
		case len(evs) == 0:
			return fmt.Errorf("%+v is still parked after trades at %v", o, traded)
		}
		as := Command{
			Kind: CommandNewOrder, OrderID: o.ID, Side: o.Side, Type: o.Type, TIF: o.TIF, Owner: o.Owner,
			AllowSelfTrade: c.AllowSelfTrade, Price: o.Price, Qty: o.Qty,
		}
		first := Event{Kind: EventTriggered, OrderID: o.ID, Side: o.Side, Price: o.Price, Qty: o.Qty, LevelQty: Qty(o.StopPrice)}
		its := upTo(evs, 1)
		if err := newLevels(m.orders).check(as, []Event{first}, its, m.orders); err != nil {
			return fmt.Errorf("order %d after trades at %v: %w", o.ID, traded, err)
		}
		if err := record(as, its); err != nil {
			return err
		}
		evs = evs[len(its):]
	}
}

// next returns the parked order of side that comes first among those that a
// trade at one of the prices reaches: the lowest stop price of a buy, the
// highest of a sell, and then the lowest RestedSeq.
func (m *restingModel) next(side Side, prices []Price) (first Order, ok bool) {
	if len(prices) == 0 {
		return Order{}, false
	}
	for _, o := range m.parked {
		if o.Side != side || !slices.ContainsFunc(prices, func(p Price) bool { return reaches(p, o) }) {
			continue
		}
		before := cmp.Compare(o.StopPrice, first.StopPrice)
		if side == Sell {
			before = -before
		}
		if !ok || cmp.Or(before, cmp.Compare(o.RestedSeq, first.RestedSeq)) < 0 {
			first, ok = o, true
		}
	}
	return first, ok
}

// record applies command c's events. A new order takes its owner, type and
// TIF from c, its quantity from the Accepted event and its RestedSeq from the
// Seq of the Rested or Parked one; trades reduce makers, and a fully filled or
// canceled order leaves. An amended order stays, with what its Amended event
// says, and takes from its trades and its Rested or Parked event as well. A
// triggered one is a new order again, with what it had.
func (m *restingModel) record(c Command, evs []Event) error {
	var taker Order // a new or a triggered one, 0 for an amended one
	for _, e := range evs {
		switch e.Kind {
		case EventAccepted:
			taker = Order{
				ID: e.OrderID, Side: e.Side, Type: c.Type, TIF: c.TIF, Owner: c.Owner, Price: e.Price,
				Qty: e.Qty, Remaining: e.Qty, Timestamp: e.Timestamp, StopPrice: c.StopPrice,
			}
		case EventTriggered:
			taker = m.parked[e.OrderID]
			delete(m.parked, e.OrderID)
		case EventAmended:
			in := m.orders
			o, ok := in[e.OrderID]
			if !ok {
				in = m.parked
				if o, ok = in[e.OrderID]; !ok {
					return fmt.Errorf("order %d amended, which is not there", e.OrderID)
				}
				o.StopPrice = e.StopPrice()
				if e.Requeued() {
					o.RestedSeq = e.Seq
				}
			}
			o.Price, o.Qty, o.Remaining = e.Price, e.Qty, e.Remaining()
			in[e.OrderID] = o
		case EventRested, EventParked:
			in := m.orders
			if e.Kind == EventParked {
				in = m.parked
			}
			o, ok := in[e.OrderID]
			if !ok || c.Kind != CommandAmend {
				if taker.ID != e.OrderID {
					return fmt.Errorf("order %d came to rest without being accepted", e.OrderID)
				}
				o = taker
				o.Filled, o.Remaining = o.Qty-e.Qty, e.Qty
			}
			o.RestedSeq = e.Seq
			in[e.OrderID] = o
		case EventTrade:
			m.last = e.Price
			if _, ok := m.orders[e.MakerID]; !ok {
				return fmt.Errorf("trade with maker %d, which is not resting", e.MakerID)
			}
			for _, id := range []OrderID{e.MakerID, e.OrderID} {
				o, ok := m.orders[id]
				if !ok {
					continue // a new order
				}
				o.Filled += e.Qty
				o.Remaining -= e.Qty
				if o.Remaining == 0 {
					delete(m.orders, id)
				} else {
					m.orders[id] = o
				}
			}
		case EventCanceled:
			// A cancel removes a resting or a parked order; an IOC remainder
			// never rested, so deleting it is a no-op.
			delete(m.orders, e.OrderID)
			delete(m.parked, e.OrderID)
		case EventRejected, EventDequeued:
		}
	}
	return nil
}

// check requires the book's resting and parked orders to equal the model's
// exactly, RestedSeq and Timestamp included, and its last price. It allocates
// nothing.
func (m *restingModel) check(b *Book) error {
	if b.orders.len() != len(m.orders) || b.stops.index.len() != len(m.parked) {
		return fmt.Errorf("the book has %d orders and %d parked, the event stream %d and %d", b.orders.len(), b.stops.index.len(), len(m.orders), len(m.parked))
	}
	for id, o := range b.orders.all() {
		if want, ok := m.orders[id]; !ok || o.Order != want {
			return fmt.Errorf("resting order %d is %+v; from the event stream %+v (found %v)", id, o.Order, want, ok)
		}
	}
	for id, o := range b.stops.index.all() {
		if want, ok := m.parked[id]; !ok || o.Order != want {
			return fmt.Errorf("parked order %d is %+v; from the event stream %+v (found %v)", id, o.Order, want, ok)
		}
	}
	if b.LastPrice() != m.last {
		return fmt.Errorf("the last trade was at %d; from the event stream %d", b.LastPrice(), m.last)
	}
	return nil
}

// ledger accumulates, per order, the quantities the event stream moves, for
// the conservation check of the package documentation.
type ledger map[OrderID]*orderQty

// record applies one command's events. When an ID is accepted again (legal
// once its earlier order has left the book), the earlier order is checked
// first: it is gone, so its Remaining is 0 and Traded + Canceled must equal
// what was accepted.
func (lg ledger) record(evs []Event) error {
	for _, e := range evs {
		switch e.Kind {
		case EventAccepted:
			if q, ok := lg[e.OrderID]; ok && q.Traded+q.Canceled != q.Accepted {
				return fmt.Errorf("order %d (before reuse): accepted %d, traded %d + canceled %d", e.OrderID, q.Accepted, q.Traded, q.Canceled)
			}
			lg[e.OrderID] = &orderQty{Accepted: e.Qty}
		case EventAmended:
			lg[e.OrderID].Accepted = e.Qty
		case EventTrade:
			lg[e.OrderID].Traded += e.Qty
			lg[e.MakerID].Traded += e.Qty
		case EventCanceled:
			lg[e.OrderID].Canceled += e.Qty
		case EventRejected, EventRested, EventDequeued, EventParked, EventTriggered:
		}
	}
	return nil
}

// check verifies Accepted = Traded + Canceled + Remaining for the latest
// order under every ID, with Remaining read from the book.
func (lg ledger) check(b *Book) error {
	for id, q := range lg {
		var resting Qty
		if o, ok := b.Order(id); ok {
			resting = o.Remaining
		}
		if q.Traded+q.Canceled+resting != q.Accepted {
			return fmt.Errorf("order %d: accepted %d, traded %d + canceled %d + resting %d", id, q.Accepted, q.Traded, q.Canceled, resting)
		}
	}
	return nil
}

// sameBook reports the first difference between the states of two books:
// full depth on both sides, every resting and parked order, LastPrice, LastSeq
// and order count.
func sameBook(a, b *Book) error {
	for _, s := range []Side{Buy, Sell} {
		if da, db := a.Depth(s, 1<<30, nil), b.Depth(s, 1<<30, nil); !slices.Equal(da, db) {
			return fmt.Errorf("%v depth differs:\n%v\n%v", s, da, db)
		}
	}
	for id, o := range a.orders.all() {
		if r, ok := b.Order(id); !ok || r != o.Order {
			return fmt.Errorf("order %d is %+v in one book and %+v, %v in the other", id, o.Order, r, ok)
		}
	}
	if sa, sb := a.Stops(nil), b.Stops(nil); !slices.Equal(sa, sb) || a.LastPrice() != b.LastPrice() {
		return fmt.Errorf("the parked orders, or the last trades at %d and %d, differ:\n%+v\n%+v", a.LastPrice(), b.LastPrice(), sa, sb)
	}
	if a.LastSeq() != b.LastSeq() || a.orders.len() != b.orders.len() {
		return fmt.Errorf("books end at Seq %d with %d orders and at Seq %d with %d", a.LastSeq(), a.orders.len(), b.LastSeq(), b.orders.len())
	}
	return nil
}
