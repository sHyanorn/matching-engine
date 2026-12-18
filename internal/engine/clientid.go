package engine

import (
	"sync"

	"github.com/sHyanorn/matching-engine/book"
)

// Within an account, a client_id names one order, across restarts (D063).
// One table for every symbol holds the names: New fills it from the
// command logs, and each symbol's goroutine adds a new order to it before
// logging the order. A new order whose name is taken is not logged; it is
// answered with the order the name already has.

type clientKey struct {
	account  Account
	clientID string
}

// clientIDs maps each account's client_ids to the new order that took
// them.
type clientIDs struct {
	mu     sync.Mutex
	orders map[clientKey]book.Command
}

func newClientIDs() *clientIDs {
	return &clientIDs{orders: make(map[clientKey]book.Command)}
}

// claim gives client_id id of account to c, a new order, if no order has
// it yet. Otherwise it returns the order that has it, and true.
func (n *clientIDs) claim(account Account, id string, c book.Command) (book.Command, bool) {
	k := clientKey{account, id}
	n.mu.Lock()
	defer n.mu.Unlock()
	if prior, ok := n.orders[k]; ok {
		return prior, true
	}
	n.orders[k] = c
	return c, false
}

// sameOrder reports whether new orders a and b ask for the same thing: the
// same symbol, side, type, tif, price and quantity.
func sameOrder(l idLayout, a, b book.Command) bool {
	return l.symbol(a.OrderID) == l.symbol(b.OrderID) &&
		a.Side == b.Side && a.Type == b.Type && a.TIF == b.TIF && a.Price == b.Price && a.Qty == b.Qty
}
