package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/sHyanorn/matching-engine/book"
)

// Each symbol numbers its trades from 1, without gaps. The numbers count the
// trade events of the command log, so a replay gives them again, and a
// snapshot keeps the count (D078). Each symbol also holds its most recent
// trades, for a client that missed some.

// Trade is one execution on a symbol's book.
type Trade struct {
	ID        uint64 // the symbol's trades count from 1
	Seq       uint64 // of the trade's event
	Timestamp int64
	Taker     book.OrderID
	Maker     book.OrderID
	Price     book.Price
	Qty       book.Qty
	TakerSide book.Side
}

// ErrUnknownTrade is returned for the trades after an ID that no trade has
// yet.
var ErrUnknownTrade = errors.New("engine: no such trade yet")

// TradesDroppedError is returned for trades of which the first are no longer
// held.
type TradesDroppedError struct {
	Oldest uint64 // the ID of the oldest trade still held
}

func (e *TradesDroppedError) Error() string {
	return fmt.Sprintf("engine: the trades before %d are no longer held", e.Oldest)
}

// tradeTape holds the most recent trades of one market, up to limit. It is
// owned by the market's goroutine and rebuilt by replay.
type tradeTape struct {
	last  uint64  // the ID of the last trade, 0 before the first
	ring  []Trade // oldest overwritten first once full
	next  int     // ring index the next trade goes to once full
	limit int
}

// record adds the trades among evs, and returns the ID of the first, 0 if
// there is none.
func (t *tradeTape) record(evs []book.Event) (first uint64) {
	for i := range evs {
		e := &evs[i]
		if e.Kind != book.EventTrade {
			continue
		}
		t.last++
		if first == 0 {
			first = t.last
		}
		tr := Trade{ID: t.last, Seq: e.Seq, Timestamp: e.Timestamp, Taker: e.OrderID, Maker: e.MakerID, Price: e.Price, Qty: e.Qty, TakerSide: e.Side}
		if len(t.ring) < t.limit {
			t.ring = append(grown(t.ring, t.limit), tr)
			continue
		}
		t.ring[t.next] = tr
		t.next = (t.next + 1) % t.limit
	}
	return first
}

// after appends to dst, up to its capacity, the trades that follow the one
// with ID id. It refuses an ID above the last trade's, and one that leaves a
// gap before the oldest trade held.
func (t *tradeTape) after(dst []Trade, id uint64) ([]Trade, error) {
	held := uint64(len(t.ring))
	switch {
	case id > t.last:
		return nil, fmt.Errorf("%w: %d asked for, the last trade is %d", ErrUnknownTrade, id, t.last)
	case t.last-id > held:
		return nil, &TradesDroppedError{Oldest: t.last - held + 1}
	}
	n := min(int(t.last-id), cap(dst)-len(dst))
	for i := range n {
		dst = append(dst, t.ring[(t.next+int(held-(t.last-id))+i)%len(t.ring)])
	}
	return dst, nil
}

// Trades returns up to limit trades of symbol that follow the one with ID
// after, oldest first, and the ID of its last trade. If some of those trades
// are no longer held it returns a *TradesDroppedError and no trades.
func (e *Engine) Trades(ctx context.Context, symbol string, after uint64, limit int) (trades []Trade, last uint64, err error) {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return nil, 0, ErrUnknownSymbol
	}
	trades = make([]Trade, 0, limit) // here, so that the symbol does not wait for the memory
	var errAfter error
	if err := e.read(ctx, m, func() {
		trades, errAfter = m.tape.after(trades, after)
		last = m.tape.last
	}); err != nil {
		return nil, 0, err
	}
	return trades, last, errAfter
}

// LastTrades is Trades for the newest limit trades held.
func (e *Engine) LastTrades(ctx context.Context, symbol string, limit int) (trades []Trade, last uint64, err error) {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return nil, 0, ErrUnknownSymbol
	}
	trades = make([]Trade, 0, limit)
	if err := e.read(ctx, m, func() {
		last = m.tape.last
		trades, _ = m.tape.after(trades, last-uint64(min(limit, len(m.tape.ring)))) // all held
	}); err != nil {
		return nil, 0, err
	}
	return trades, last, nil
}
