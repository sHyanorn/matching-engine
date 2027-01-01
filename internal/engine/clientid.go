package engine

import (
	"sync"

	"github.com/sHyanorn/matching-engine/book"
)

// Within an account, a client_id names one order, across restarts, while the
// order is open and for Config.ClientIDRetention after it has ended (D063,
// D079). One table for every symbol finds a name. A new order whose name is
// held is not logged; it is answered with the order that holds it.
//
// Which names a symbol's orders hold follows from that symbol's log alone,
// so the running engine, a replay and a snapshot agree. The time is the
// log's: the latest timestamp among its records. A name ends at that time
// when its order does, and each later record drops up to maxExpired of the
// symbol's names that ended the retention or longer ago, oldest first. A
// symbol that takes no commands drops none, so a name in the table can have
// run out: a new order's own timestamp, and no other time, decides whether
// it is still held. After the clock has gone back a name is held longer.

// maxExpired bounds the names one record drops, so that the first command
// after a long pause does not hold its symbol up. A record adds one name at
// most, so the symbol still catches up.
const maxExpired = 16

type clientKey struct {
	account  Account
	clientID string
}

// name is a client_id and the new order that took it, with what a retry must
// repeat. An engine can hold tens of millions, so the small fields stand
// together: it takes 80 bytes.
type name struct {
	account Account
	side    book.Side
	typ     book.OrderType
	tif     book.TIF
	open    bool // the order has not ended

	clientID string
	order    book.OrderID
	price    book.Price
	stop     book.Price
	qty      book.Qty
	ended    int64 // the log's time when the order ended

	other *name // the same client_id taken by another order
	later *name // the next of the symbol's names to end
}

func (n *name) key() clientKey { return clientKey{n.account, n.clientID} }

// asks reports whether c asks for the same as the order that took n: the
// same symbol, side, type, tif, prices and quantity.
func (n *name) asks(l idLayout, c book.Command) bool {
	return l.symbol(n.order) == l.symbol(c.OrderID) &&
		n.side == c.Side && n.typ == c.Type && n.tif == c.TIF && n.price == c.Price && n.stop == c.StopPrice && n.qty == c.Qty
}

// clientIDs finds the names of every symbol's orders.
type clientIDs struct {
	retention int64 // nanoseconds, 0 for ever

	mu    sync.Mutex
	names map[clientKey]*name
}

func newClientIDs(retention int64) *clientIDs {
	return &clientIDs{retention: retention, names: make(map[clientKey]*name)}
}

// claim gives client_id id of account to c, a new order that carries its
// timestamp, and returns the name, unless c is refused (placed is false). If
// an order holds the name at that time it returns that order's name instead,
// and true.
func (t *clientIDs) claim(account Account, id string, c book.Command, placed bool) (n *name, held bool) {
	k := clientKey{account, id}
	t.mu.Lock()
	defer t.mu.Unlock()
	// Several orders can have the same name: one whose name has run out in a
	// symbol that has not dropped it yet, or orders logged before D063. The
	// latest one that still holds it answers.
	for o := t.names[k]; o != nil; o = o.other {
		if (o.open || t.retention == 0 || c.Timestamp-o.ended < t.retention) && (n == nil || o.order > n.order) {
			n = o
		}
	}
	if n != nil {
		return n, true
	}
	if !placed {
		return nil, false
	}
	return t.add(k, c), false
}

// take gives client_id id of account to c, which a log holds, whichever
// other orders have it.
func (t *clientIDs) take(account Account, id string, c book.Command) *name {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.add(clientKey{account, id}, c)
}

func (t *clientIDs) add(k clientKey, c book.Command) *name {
	n := &name{account: k.account, clientID: k.clientID, order: c.OrderID, price: c.Price, stop: c.StopPrice, qty: c.Qty, side: c.Side, typ: c.Type, tif: c.TIF, open: true, other: t.names[k]}
	t.names[k] = n
	return n
}

// symbolNames are the names of one symbol's ended orders, in the order they
// ended. They belong to the symbol's goroutine; the table's lock guards what
// claim reads of them.
type symbolNames struct {
	table  *clientIDs
	now    int64 // the log's time
	oldest *name
	newest *name
	// undated are names whose orders ended before a snapshot that does not
	// say when. The next record's time stands for it, which is no earlier.
	undated []*name
}

// advance moves the log's time to that of a record, and drops names that
// have run out.
func (s *symbolNames) advance(timestamp int64) {
	s.now = max(s.now, timestamp)
	if s.undated != nil {
		s.end(s.undated)
		s.undated = nil
	}
	if s.table.retention == 0 || s.oldest == nil || s.now-s.oldest.ended < s.table.retention {
		return
	}
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	for range maxExpired {
		n := s.oldest
		if n == nil || s.now-n.ended < s.table.retention {
			break
		}
		s.table.drop(n)
		if s.oldest = n.later; s.oldest == nil {
			s.newest = nil
		}
	}
}

// end records that the orders of names have ended now.
func (s *symbolNames) end(names []*name) {
	s.table.mu.Lock()
	defer s.table.mu.Unlock()
	for _, n := range names {
		n.open, n.ended = false, s.now
		s.append(n)
	}
}

func (s *symbolNames) append(n *name) {
	if s.newest == nil {
		s.oldest = n
	} else {
		s.newest.later = n
	}
	s.newest = n
}

// release frees the client_id of n, whose order was not placed after all.
func (t *clientIDs) release(n *name) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.drop(n)
}

// drop removes n, and no other order's name, from the table.
func (t *clientIDs) drop(n *name) {
	k := n.key()
	first := t.names[k]
	if first == n {
		if n.other == nil {
			delete(t.names, k)
		} else {
			t.names[k] = n.other
		}
		return
	}
	for o := first; o != nil; o = o.other {
		if o.other == n {
			o.other = n.other
			return
		}
	}
}
