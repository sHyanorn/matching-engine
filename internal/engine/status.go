package engine

import (
	"fmt"

	"github.com/sHyanorn/matching-engine/book"
)

// OrderState is where an order is in its life.
type OrderState uint8

// The order states.
const (
	StateOpen     OrderState = iota + 1 // resting in the book, possibly partly filled
	StateFilled                         // fully filled
	StateCanceled                       // canceled by its owner, or the unfilled part of an IOC or market order
	StateRejected                       // refused by the book (for example fok_unfillable)
	StateParked                         // waiting for a trade at its stop price (D135)
)

var stateNames = [...]string{StateOpen: "open", StateFilled: "filled", StateCanceled: "canceled", StateRejected: "rejected", StateParked: "parked"}

func (s OrderState) String() string {
	if int(s) < len(stateNames) && stateNames[s] != "" {
		return stateNames[s]
	}
	return "unknown"
}

// OrderStatus is what the engine knows about one order: the book's view
// of it (for a finished order, as it was when it finished, with Remaining
// 0), its symbol and client_id, its state and, for a canceled or rejected
// order, why.
type OrderStatus struct {
	book.Order
	Amends uint32 // the number of the last amend that was done, or that the book refused (D126)
	State  OrderState
	Reason book.Reason
	// AmendRefused says that the book refused amend number Amends.
	AmendRefused bool
	// Triggered says that a trade reached the stop price of the order (D161).
	Triggered bool
	Symbol    string
	ClientID  string
}

// Account returns the account that placed the order, which is its owner in the
// book.
func (s OrderStatus) Account() Account { return Account(s.Owner) }

// Finished reports whether the order can no longer trade.
func (s OrderStatus) Finished() bool { return s.State != StateOpen && s.State != StateParked }

// historyBlock is the least size of a symbol's first block of finished
// orders; each later one doubles it, up to the symbol's limit.
const historyBlock = 1024

// firstHistory is the size of the first block of each of an engine's n
// symbols: the default history of one symbol, divided among them (D067).
// A market of the snapshotter's own, for which n is 0, has the least.
func firstHistory(n int) int {
	if n == 0 {
		return historyBlock
	}
	return max(maxDefaultHistory/n, historyBlock)
}

// orderTracker follows every order of one market from its events: the
// resting and the parked ones, and the most recently finished ones in a ring
// buffer (D022). It is owned by the market's goroutine and rebuilt by replay.
type orderTracker struct {
	symbol   string
	open     map[book.OrderID]*openOrder // the resting and the parked ones
	parked   int                         // how many of open are parked
	accounts map[Account]*openList       // the same orders, by account; a list stays once its orders are gone
	// recent is the list of recentAccount, the last one that list returned.
	recent        *openList
	recentAccount Account
	ring          []OrderStatus // finished orders, oldest overwritten first once full
	history       int           // the most finished orders ring holds
	next          int           // ring index the next finished order goes to
	index         map[book.OrderID]int
	refused       map[book.OrderID]amendRefusal // of the open orders with AmendRefused
	ends          []ending                      // of the orders in ring, slot by slot
	finished      uint64                        // counts the orders that came to ring, those of a snapshot too
	gone          uint64                        // the Seq that ended the newest order no longer in ring, 0 if none
	ended         []*name                       // of the orders the last command finished
	sides         []tradeSides                  // of the last command's trades, in turn
	own           int                           // how many events of the last command come before the first order it triggered
	free          []*openOrder                  // of finished orders, ready for new ones
	triggers      triggerRing
}

// amendRefusal is an amend that the book refused: what it asked for, and why.
type amendRefusal struct {
	price, stop book.Price
	qty         book.Qty
	reason      book.Reason
	last        book.Price // for book.ReasonStopReached, the price of the last trade then
}

// newOrderTracker returns the tracker of symbol, which remembers history
// finished orders. A first block above historyBlock is made at once, so
// that a busy symbol does not grow its history while it serves; one of
// historyBlock is left to the first finished order, so that an idle symbol
// among thousands holds none.
func newOrderTracker(symbol string, history, first int) *orderTracker {
	if first = min(first, history); first <= historyBlock {
		first = 0
	}
	return &orderTracker{
		symbol:   symbol,
		open:     make(map[book.OrderID]*openOrder),
		accounts: make(map[Account]*openList),
		ring:     make([]OrderStatus, 0, first),
		ends:     make([]ending, 0, first),
		history:  history,
		index:    make(map[book.OrderID]int, first),
		refused:  make(map[book.OrderID]amendRefusal),
		triggers: triggerRing{limit: history},
	}
}

// lookup returns the status of order id, if it is open or remembered.
func (t *orderTracker) lookup(id book.OrderID) (OrderStatus, bool) {
	if s, ok := t.open[id]; ok {
		return s.OrderStatus, true
	}
	if i, ok := t.index[id]; ok {
		return t.ring[i], true
	}
	return OrderStatus{}, false
}

// cancelable reports whether cancel c by account may reach the book: only if
// the order is open and account placed it (D061) or the operator asks (D092).
// Otherwise it returns the error the cancel gets: ErrOrderFinished, with the
// status, for account's own finished order that is still in the history, and
// ErrUnknownOrder for any other, whoever placed it.
func (t *orderTracker) cancelable(c book.Command, account Account) (OrderStatus, error) {
	if s, ok := t.open[c.OrderID]; ok && (s.Account() == account || c.Kind == book.CommandOperatorCancel) {
		return OrderStatus{}, nil
	}
	if i, ok := t.index[c.OrderID]; ok && t.ring[i].Account() == account {
		return t.ring[i], ErrOrderFinished
	}
	return OrderStatus{}, ErrUnknownOrder
}

// amendable reports whether amend c with number n by account is to reach the
// book, which it does if it is the next one of account's open order and
// asks for another price, stop price or quantity (D126, D136). If not, it
// returns the order's status and no error for an amend that is done already or
// asks for what the order has; the error it had for one that the book has
// refused already; ErrOrderFinished with the status, or ErrUnknownOrder, as for
// a cancel; and ErrAmendStale for a number that is not the next.
func (t *orderTracker) amendable(c book.Command, account Account, n uint32) (st OrderStatus, todo bool, err error) {
	st, ok := t.lookup(c.OrderID)
	// An order that was triggered since its last amend keeps the stop price
	// that this asked for, but the next one names none.
	same := st.Price == c.Price && st.Qty == c.Qty
	fits := c.StopPrice == 0
	if st.State == StateParked {
		fits = c.StopPrice == st.StopPrice
	}
	r := t.refused[c.OrderID]
	switch {
	case !ok || st.Account() != account:
		return OrderStatus{}, false, ErrUnknownOrder
	case n > 0 && n == st.Amends && !st.AmendRefused && (same && (fits || c.StopPrice == st.StopPrice) || st.Reason == book.ReasonAmended): // the last one, sent again
		return st, false, nil
	case st.Finished():
		return st, false, ErrOrderFinished
	case n == st.Amends && st.AmendRefused && r.price == c.Price && r.stop == c.StopPrice && r.qty == c.Qty: // the same, refused
		return OrderStatus{}, false, t.refusedAmend(st)
	case n != st.Amends+1:
		return OrderStatus{}, false, fmt.Errorf("%w: the last number used for order %d is %d, and the next is %d", ErrAmendStale, st.ID, st.Amends, st.Amends+1)
	}
	return st, !same || !fits, nil
}

// refusedAmend is the answer to the last amend of the order with status st,
// which the book refused.
func (t *orderTracker) refusedAmend(st OrderStatus) error {
	err, detail := ErrWouldTrade, ""
	switch r := t.refused[st.ID]; r.reason {
	case book.ReasonStopReached:
		err, detail = ErrStopReached, fmt.Sprintf(", it was at %d", r.last)
	case book.ReasonAmendMismatch:
		err = ErrAmendMismatch
	default:
	}
	return fmt.Errorf("%w%s: amend %d of order %d is refused, and the next number is %d", err, detail, st.Amends, st.ID, st.Amends+1)
}

// track updates the statuses for one applied command, sent by account, and
// its events; nm is the name of a new order with a client_id. It leaves the
// names of the orders that finished in t.ended and the two sides of each trade
// in t.sides, and returns the status of the order the command concerns: the new
// order, or the open order a cancel removed or an amend is for (D061 lets no
// other through). The orders that the command triggers are takers after it, one
// after the other.
func (t *orderTracker) track(c book.Command, account Account, clientID string, nm *name, evs []book.Event) OrderStatus {
	t.sides, t.own = t.sides[:0], len(evs)
	var taker *openOrder
	if c.Kind == book.CommandNewOrder {
		if n := len(t.free); n > 0 {
			taker, t.free = t.free[n-1], t.free[:n-1]
		} else {
			taker = new(openOrder)
		}
		taker.name = nm
		taker.OrderStatus = OrderStatus{
			Order: book.Order{
				ID: c.OrderID, Side: c.Side, Type: c.Type, TIF: c.TIF, Owner: uint32(account),
				Price: c.Price, Qty: c.Qty, Timestamp: c.Timestamp, StopPrice: c.StopPrice,
			},
			Symbol: t.symbol, ClientID: clientID,
		}
	} else {
		taker = t.open[c.OrderID]
	}
	asked := taker // finish leaves it as it ended, and only a later command uses it again
	for i, e := range evs {
		switch e.Kind {
		case book.EventTrade:
			taker.Filled += e.Qty
			m := t.open[e.MakerID]
			m.Filled += e.Qty
			t.sides = append(t.sides, tradeSides{taker.Account(), m.Account(), taker.Filled, m.Filled})
			net := takerNet(e.Side, e.Qty, taker.Account() == m.Account())
			l := t.list(taker.Account())
			l.place = l.place.next(e.Timestamp, net)
			l = m.block.list
			l.place = l.place.next(e.Timestamp, -net)
			m.Remaining -= e.Qty
			if m.Remaining == 0 {
				m.State = StateFilled
				t.finish(m, ending{e.Seq, e.Timestamp})
			}
		case book.EventRested:
			taker.Remaining, taker.RestedSeq, taker.State = e.Qty, e.Seq, StateOpen
			t.rest(taker)
		case book.EventParked:
			taker.Remaining, taker.RestedSeq, taker.State = e.Qty, e.Seq, StateParked
			t.rest(taker)
		case book.EventTriggered:
			t.own = min(t.own, i)
			t.filled(taker, &evs[i-1])
			taker = t.open[e.OrderID]
			t.leave(taker)
			taker.State, taker.Triggered = 0, true
			l := t.list(taker.Account())
			l.place = l.place.next(e.Timestamp, 0)
			t.triggers.add(trigger{e.Seq, e.Timestamp, e.OrderID, taker.Account()})
		case book.EventAmended:
			taker.Price, taker.Qty, taker.Remaining = e.Price, e.Qty, e.Remaining()
			if taker.State == StateParked {
				taker.StopPrice = e.StopPrice()
				if e.Requeued() { // it waits behind the others
					t.leave(taker)
					taker.RestedSeq = e.Seq
					t.rest(taker)
				}
			}
			t.amended(taker, nil)
		case book.EventDequeued:
			// It goes on as a new order would, with no state until it rests.
			t.leave(taker)
			taker.State = 0
		case book.EventCanceled:
			if taker != nil {
				if e.Reason == book.ReasonAmended {
					t.amended(taker, nil)
				}
				if taker.State == StateParked {
					t.leave(taker) // while it says so
				}
				taker.State, taker.Reason = StateCanceled, e.Reason
				t.finish(taker, ending{e.Seq, e.Timestamp})
			}
		case book.EventRejected:
			// A duplicate shares its ID with a resting order, whose status
			// must stay; the engine never issues one. An order whose amend is
			// refused stays too.
			if c.Kind == book.CommandAmend {
				t.amended(taker, &amendRefusal{price: c.Price, stop: c.StopPrice, qty: c.Qty, reason: e.Reason, last: e.Price})
			} else if c.Kind == book.CommandNewOrder && e.Reason != book.ReasonDuplicateOrderID {
				taker.State, taker.Reason = StateRejected, e.Reason
				t.finish(taker, ending{e.Seq, e.Timestamp})
			}
			st, _ := t.lookup(c.OrderID)
			return st
		case book.EventAccepted:
		}
	}
	if len(evs) > 0 {
		t.filled(taker, &evs[len(evs)-1])
	}
	return asked.OrderStatus
}

// filled finishes taker, whose last event was last, if it has traded in full
// and never rested.
func (t *orderTracker) filled(taker *openOrder, last *book.Event) {
	if taker != nil && taker.State == 0 {
		taker.State = StateFilled
		t.finish(taker, ending{last.Seq, last.Timestamp})
	}
}

// amended uses the next number of s for an amend that is done, or that the
// book refused if refused is not nil.
func (t *orderTracker) amended(s *openOrder, refused *amendRefusal) {
	if s.AmendRefused {
		delete(t.refused, s.ID)
	}
	s.Amends++
	if s.AmendRefused = refused != nil; s.AmendRefused {
		t.refused[s.ID] = *refused
	}
}

// rest adds s, which has come to rest or is parked, to the open orders.
func (t *orderTracker) rest(s *openOrder) {
	t.open[s.ID] = s
	l := t.list(s.Account())
	l.add(s)
	if s.State == StateParked {
		t.parked++
		l.parked++
	}
}

// leave takes s out of the open orders.
func (t *orderTracker) leave(s *openOrder) {
	delete(t.open, s.ID)
	l := s.block.list
	l.remove(s)
	if s.State == StateParked {
		t.parked--
		l.parked--
	}
}

// list returns the list of a's open orders, and makes one if there is none.
func (t *orderTracker) list(a Account) *openList {
	if t.recent == nil || t.recentAccount != a {
		l := t.accounts[a]
		if l == nil {
			l = new(openList)
			t.accounts[a] = l
		}
		t.recent, t.recentAccount = l, a
	}
	return t.recent
}

// finish moves s, which ended as at says, out of the open orders into the
// ring of finished ones, and keeps s for a later order. s is left as it is,
// and is not touched by anyone but the next new order.
func (t *orderTracker) finish(s *openOrder, at ending) {
	var l *openList
	if s.block != nil {
		l = s.block.list
		t.leave(s)
	} else {
		l = t.list(s.Account())
	}
	l.place = l.place.next(at.ts, 0)
	if s.AmendRefused {
		delete(t.refused, s.ID)
	}
	if s.name != nil {
		t.ended = append(t.ended, s.name)
		s.name = nil
	}
	s.Remaining = 0
	if len(t.ring) < t.history {
		t.ring = append(grown(t.ring, t.history), s.OrderStatus)
		t.ends = append(grown(t.ends, t.history), at)
		t.index[s.ID] = len(t.ring) - 1
	} else {
		delete(t.index, t.ring[t.next].ID)
		t.gone = t.ends[t.next].seq
		t.ring[t.next], t.ends[t.next] = s.OrderStatus, at
		t.index[s.ID] = t.next
		t.next = (t.next + 1) % t.history
	}
	t.finished++
	t.free = append(t.free, s)
}

// grown returns ring with room for one more entry. It grows by doubling, so
// that a symbol with few orders holds little memory (D067), and never past
// limit.
func grown[T any](ring []T, limit int) []T {
	if len(ring) < cap(ring) {
		return ring
	}
	g := make([]T, len(ring), min(max(2*cap(ring), historyBlock), limit))
	copy(g, ring)
	return g
}
