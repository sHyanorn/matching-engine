package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sHyanorn/matching-engine/book"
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

// AccountsWithOrders returns the accounts that have an open or a parked order.
// It reads each symbol between two of its commands, after those that are in its
// queue by then, and one symbol after the other.
func (e *Engine) AccountsWithOrders(ctx context.Context) (map[Account]bool, error) {
	all := map[Account]bool{}
	for _, m := range e.markets {
		accounts, err := read(ctx, e, m, func() (accounts []Account) {
			for a, l := range m.orders.accounts {
				if l.any() {
					accounts = append(accounts, a)
				}
			}
			return accounts
		})
		if err != nil {
			return nil, err
		}
		for _, a := range accounts {
			all[a] = true
		}
	}
	return all, nil
}

// cancelPage is how many cancels CancelOpen has on their way at once.
const cancelPage = 256

// CancelOpen cancels, for the operator, every order that is open when it is
// called: of account on symbol, of account on every symbol if symbol is
// empty, or of every account on symbol if account is 0. It returns how many
// it canceled, once their cancels are on disk. An order that fills or is
// canceled meanwhile is not counted. An order placed meanwhile stays.
//
// Each order is canceled by a command of its own, which waits its turn in
// the symbol's queue, so other commands go on between them (D092). An error
// can leave some of the orders open, and calling again cancels them.
func (e *Engine) CancelOpen(ctx context.Context, account Account, symbol string) (canceled int, err error) {
	markets := e.markets
	if symbol != "" {
		m, ok := e.bySymbol[symbol]
		if !ok {
			return 0, ErrUnknownSymbol
		}
		markets = []*market{m}
	}
	issued := e.lastIssued.Load() // once, as an order can come to a later symbol meanwhile
	for _, m := range markets {
		n, err := e.cancelOpen(ctx, m, account, issued, book.CommandOperatorCancel)
		canceled += n
		if err != nil {
			return canceled, err
		}
	}
	// After the last cancel, so that all symbols wait for the same round.
	for _, m := range markets {
		if err := e.waitSynced(ctx, m); err != nil {
			return canceled, err
		}
	}
	return canceled, nil
}

// cancelOpen is CancelOpen for one symbol, without the wait for the disk.
// kind is that of its commands: the operator's, or the plain cancel, in the
// name of account. An order that was open when the last ID issued was number
// issued has none that is higher. An amend can queue it again, so that it
// comes behind orders placed later, and the list is read to its end (D128).
func (e *Engine) cancelOpen(ctx context.Context, m *market, account Account, issued uint64, kind book.CommandKind) (canceled int, err error) {
	last := m.layout.orderID(issued, m.index)
	accounts := []Account{account}
	if account == 0 {
		accounts, err = read(ctx, e, m, func() []Account { return slices.Collect(maps.Keys(m.orders.accounts)) })
		if err != nil {
			return 0, err
		}
	}
	replies := make(cancelReplies, cancelPage)
	room := make([]OrderStatus, 0, cancelPage)
	for _, a := range accounts {
		for after := uint64(0); ; {
			page, err := read(ctx, e, m, func() (page []OrderStatus) {
				if l := m.orders.accounts[a]; l != nil {
					page, _ = l.page(room, after, last)
				}
				return page
			})
			if err != nil {
				return canceled, err
			}
			sent := 0
			for _, o := range page {
				after = o.RestedSeq
				r := request{kind: reqCommand, cmd: book.Command{Kind: kind, OrderID: o.ID}, sink: replies}
				if kind == book.CommandCancel {
					r.account = account
				}
				if err = e.enqueueWait(ctx, m, r); err != nil {
					break
				}
				sent++
			}
			for range sent {
				r := <-replies
				if len(r.Events) > 0 {
					canceled++
				}
				gone := errors.Is(r.Err, ErrUnknownOrder) || errors.Is(r.Err, ErrOrderFinished)
				if r.Err != nil && !gone && err == nil {
					err = r.Err
				}
			}
			if err != nil {
				return canceled, err
			}
			if sent < cancelPage {
				break
			}
		}
	}
	return canceled, nil
}

// cancelReplies takes the replies to the cancels of one CancelOpen, with
// room for all those on their way.
type cancelReplies chan Reply

// Reply implements Sink. Of the events only their number is read later.
func (c cancelReplies) Reply(_ uint64, r Reply) { c <- r }

// Flush implements Sink.
func (c cancelReplies) Flush() {}

// The commands that halt a symbol and let it trade again (D093). They are
// logged like the book's, whose own kinds count from 1, and never reach it.
const (
	commandHalt   book.CommandKind = 64
	commandResume book.CommandKind = 65
)

// changesTrading reports whether k is commandHalt or commandResume.
func changesTrading(k book.CommandKind) bool { return k == commandHalt || k == commandResume }

// Halt stops new orders on symbol, which then get ErrHalted, or with halt
// false lets them through again. Cancels go through either way. It takes
// its turn in the symbol's queue, even a full one, and returns once it is on
// disk, so a restart leaves the symbol as Halt did. Halting a halted symbol
// changes nothing.
func (e *Engine) Halt(ctx context.Context, symbol string, halt bool) error {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return ErrUnknownSymbol
	}
	cmd := book.Command{Kind: commandResume}
	if halt {
		cmd.Kind = commandHalt
	}
	if _, err := e.send(ctx, m, request{kind: reqCommand, cmd: cmd}, orWait); err != nil {
		return err
	}
	return e.waitSynced(ctx, m)
}

// Halted reports whether symbol is halted.
func (e *Engine) Halted(symbol string) bool {
	m, ok := e.bySymbol[symbol]
	return ok && m.halted.Load()
}

// waitSynced returns once every record in m's log now is on disk.
func (e *Engine) waitSynced(ctx context.Context, m *market) error {
	records, err := read(ctx, e, m, func() uint64 { return m.log.records })
	if err != nil {
		return err
	}
	return m.log.waitSynced(ctx, records)
}
