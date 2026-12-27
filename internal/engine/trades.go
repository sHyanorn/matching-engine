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

// Trade is one execution on a symbol's book. Only the operator is told the
// accounts (D090). Both are 0 on a trade from a snapshot older than version
// 3 if an order of it was no longer remembered.
type Trade struct {
	ID        uint64 // the symbol's trades count from 1
	Seq       uint64 // of the trade's event
	Timestamp int64
	Taker     book.OrderID
	Maker     book.OrderID
	Price     book.Price
	Qty       book.Qty
	TakerSide book.Side

	TakerAccount Account
	MakerAccount Account

	// How much of each order was filled with this trade. Both are 0 on a
	// trade from a snapshot older than version 5.
	TakerFilled, MakerFilled book.Qty
}

// maker is what the statuses of the orders say about one trade.
type maker struct {
	account     Account // of the resting order
	filled      book.Qty
	takerFilled book.Qty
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
	bare  uint64  // the ID of the last trade held without its accounts, 0 if none
	gone  uint64  // the Seq of the newest trade no longer held, 0 if none
	ring  []Trade // oldest overwritten first once full
	next  int     // ring index the next trade goes to once full
	limit int
}

// record adds the trades among evs, of an order of account taker with makers
// in turn, and returns the ID of the first, 0 if
// there is none.
func (t *tradeTape) record(evs []book.Event, taker Account, makers []maker) (first uint64) {
	for i := range evs {
		e := &evs[i]
		if e.Kind != book.EventTrade {
			continue
		}
		t.last++
		if first == 0 {
			first = t.last
		}
		tr := Trade{ID: t.last, Seq: e.Seq, Timestamp: e.Timestamp, Taker: e.OrderID, Maker: e.MakerID, Price: e.Price, Qty: e.Qty, TakerSide: e.Side, TakerAccount: taker, MakerAccount: makers[0].account, TakerFilled: makers[0].takerFilled, MakerFilled: makers[0].filled}
		makers = makers[1:]
		if len(t.ring) < t.limit {
			t.ring = append(grown(t.ring, t.limit), tr)
			continue
		}
		t.gone = t.ring[t.next].Seq
		t.ring[t.next] = tr
		t.next = (t.next + 1) % t.limit
	}
	return first
}

// oldest returns the ID of the oldest trade held, or of the next one if none
// is.
func (t *tradeTape) oldest() uint64 { return t.last - uint64(len(t.ring)) + 1 }

// after appends to dst, up to its capacity, the trades that follow the one
// with ID id. It refuses an ID above the last trade's, and one that leaves a
// gap before the oldest trade held.
func (t *tradeTape) after(dst []Trade, id uint64) ([]Trade, error) {
	held := uint64(len(t.ring))
	switch {
	case id > t.last:
		return nil, fmt.Errorf("%w: %d asked for, the last trade is %d", ErrUnknownTrade, id, t.last)
	case t.last-id > held:
		return nil, &TradesDroppedError{Oldest: t.oldest()}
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
func (e *Engine) Trades(ctx context.Context, symbol string, after uint64, limit int) ([]Trade, uint64, error) {
	return e.readTrades(ctx, symbol, limit, func(t *tradeTape, room []Trade) ([]Trade, error) { return t.after(room, after) })
}

// LastTrades is Trades for the newest limit trades held.
func (e *Engine) LastTrades(ctx context.Context, symbol string, limit int) ([]Trade, uint64, error) {
	return e.readTrades(ctx, symbol, limit, func(t *tradeTape, room []Trade) ([]Trade, error) {
		return t.after(room, t.last-uint64(min(limit, len(t.ring))))
	})
}

// readTrades returns the trades f appends to room, which holds limit, and
// the ID of symbol's last trade.
func (e *Engine) readTrades(ctx context.Context, symbol string, limit int, f func(t *tradeTape, room []Trade) ([]Trade, error)) ([]Trade, uint64, error) {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return nil, 0, ErrUnknownSymbol
	}
	type result struct {
		trades []Trade
		last   uint64
		err    error
	}
	room := make([]Trade, 0, limit) // here, so that the symbol does not wait for the memory
	r, err := read(ctx, e, m, func() result {
		trades, err := f(&m.tape, room)
		return result{trades, m.tape.last, err}
	})
	if err != nil {
		return nil, 0, err
	}
	return r.trades, r.last, r.err
}
