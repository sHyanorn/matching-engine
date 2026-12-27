package engine

import (
	"fmt"

	"github.com/sHyanorn/matching-engine/book"
)

// Limits bound the new orders and the amends of one symbol: the price of a
// limit order and the quantity of any (D094). They are checked before a
// command is logged, so a replay takes every logged one, whatever the limits
// are by then, and an order that rests stays when they change.
type Limits struct {
	MinPrice, MaxPrice book.Price
	MinQty, MaxQty     book.Qty
}

// NoLimits are the bounds of the book itself, for a symbol without others.
var NoLimits = Limits{MinPrice: 1, MaxPrice: book.MaxPrice, MinQty: 1, MaxQty: book.MaxQty}

// Validate returns an error unless each range is within the book's bounds
// and not empty.
func (l Limits) Validate() error {
	if l.MinPrice < 1 || l.MaxPrice > book.MaxPrice || l.MinPrice > l.MaxPrice {
		return fmt.Errorf("price from %d to %d: want 1 or more, up to %d at most, and the lower first", l.MinPrice, l.MaxPrice, book.MaxPrice)
	}
	if l.MinQty < 1 || l.MaxQty > book.MaxQty || l.MinQty > l.MaxQty {
		return fmt.Errorf("qty from %d to %d: want 1 or more, up to %d at most, and the lower first", l.MinQty, l.MaxQty, book.MaxQty)
	}
	return nil
}

// admit returns reqCommand if the symbol takes new order or amend c, and
// otherwise the kind of request that is refused for the reason it is not
// taken.
func (m *market) admit(c book.Command, halted bool) reqKind {
	l := &m.limits
	switch {
	case halted:
		return reqHalted
	case c.Type != book.Market && (c.Price < l.MinPrice || c.Price > l.MaxPrice):
		return reqBadPrice
	case c.Qty < l.MinQty || c.Qty > l.MaxQty:
		return reqBadQty
	}
	return reqCommand
}

// refusal is the error for a request of a kind admit returned.
func (m *market) refusal(k reqKind) error {
	switch {
	case m.log.err() != nil:
		return m.log.err()
	case k == reqBadPrice:
		return &InvalidError{Reason: book.ReasonInvalidPrice, Limits: m.limits}
	case k == reqBadQty:
		return &InvalidError{Reason: book.ReasonInvalidQty, Limits: m.limits}
	}
	return ErrHalted
}
