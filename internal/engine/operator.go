package engine

import (
	"context"
	"time"
)

// What only the operator of the engine may ask for (D090): the API serves it
// on a port of its own, to the operator's keys.

// SettledTrades are trades of one symbol with both accounts, all of them on
// disk.
type SettledTrades struct {
	Trades []Trade
	Last   uint64 // the ID of the symbol's last trade, 0 if there is none
	Oldest uint64 // the ID of the oldest trade that can be asked for, Last+1 if none is held
}

// SettledTrades returns up to limit trades of symbol that follow the one
// with ID after, oldest first, with both accounts. If there is none yet it
// waits for one, for up to wait. It returns only once every trade so far is
// on disk, so that no crash of the machine can undo a trade it returned and
// give its ID to another (D091). If some of the trades are no longer held,
// or held without their accounts, it returns a *TradesDroppedError. Once the
// symbol's log has failed it returns ErrLogFailed.
func (e *Engine) SettledTrades(ctx context.Context, symbol string, after uint64, limit int, wait time.Duration) (SettledTrades, error) {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return SettledTrades{}, ErrUnknownSymbol
	}
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	type result struct {
		SettledTrades
		records uint64          // the log's when the trades were read
		traded  <-chan struct{} // closed at the symbol's next trade
		err     error
	}
	room := make([]Trade, 0, limit) // here, so that the symbol does not wait for the memory
	for {
		r, err := read(ctx, e, m, func() (r result) {
			t := &m.tape
			r.records, r.Last, r.Oldest = m.log.records, t.last, max(t.oldest(), t.bare+1)
			if after < r.Oldest-1 {
				r.err = &TradesDroppedError{Oldest: r.Oldest}
				return r
			}
			if r.Trades, r.err = t.after(room, after); len(r.Trades) == 0 && r.err == nil {
				if m.traded == nil {
					m.traded = make(chan struct{})
				}
				r.traded = m.traded
			}
			return r
		})
		if err != nil {
			return SettledTrades{}, err
		}
		if r.err != nil {
			return SettledTrades{}, r.err
		}
		if err := m.log.waitSynced(ctx, r.records); err != nil {
			return SettledTrades{}, err
		}
		if len(r.Trades) > 0 {
			return r.SettledTrades, nil
		}
		select {
		case <-r.traded:
		case <-timeout.C:
			return r.SettledTrades, nil
		case <-ctx.Done():
			return SettledTrades{}, ctx.Err()
		}
	}
}
