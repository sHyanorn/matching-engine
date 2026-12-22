package engine

import (
	"cmp"
	"context"
	"slices"
)

// An account's open orders on a symbol are listed in the order they came to
// rest. RestedSeq gives that order, so a restart does not change it (D077).
// They stand in blocks: adding or removing one takes constant time however
// many the account has, and a binary search over the blocks finds a page.

const openBlockSize = 32

// openOrder is an order the tracker follows: its status, its name and, while
// it rests, its place in its account's list.
type openOrder struct {
	OrderStatus
	name  *name      // its client_id's, nil without one
	block *openBlock // nil unless the order rests
	slot  uint8
}

// openBlock holds orders in the order they came to rest. An order that
// leaves stays in its slot, so that a cancel touches one cache line of the
// block, and holds says that it is gone.
type openBlock struct {
	list   *openList
	first  uint64 // RestedSeq of the first order added
	used   uint8  // slots given out
	live   uint8  // orders that still rest
	orders [openBlockSize]*openOrder
}

// holds reports whether the order in slot i still rests there. The tracker
// uses an openOrder again for a later order, which can come to this block
// too, in another slot.
func (b *openBlock) holds(i int) bool {
	o := b.orders[i]
	return o.block == b && int(o.slot) == i
}

// openList is one account's open orders on one symbol. Orders are added to
// the last block, the only one that stays when it has none left.
type openList struct {
	blocks []blockRef // by first; block is nil where it was emptied
	empty  int        // how many of blocks are nil
	spare  *openBlock // the last block emptied, for the next one needed
}

type blockRef struct {
	first uint64 // block.first, here so that a search reads one array
	block *openBlock
}

// add puts o, which has just come to rest, at the end.
func (l *openList) add(o *openOrder) {
	var b *openBlock
	if n := len(l.blocks); n > 0 {
		b = l.blocks[n-1].block
	}
	if b == nil || b.used == openBlockSize {
		if b = l.spare; b == nil {
			b = &openBlock{list: l}
		}
		l.spare = nil
		b.used = 0
		l.blocks = append(l.blocks, blockRef{block: b})
	}
	if b.used == 0 {
		b.first = o.RestedSeq
		l.blocks[len(l.blocks)-1].first = b.first
	}
	o.block, o.slot = b, b.used
	b.orders[b.used] = o
	b.used++
	b.live++
}

// remove takes o out of the list. The orders after it keep their places.
func (l *openList) remove(o *openOrder) {
	b := o.block
	o.block = nil
	if b.live--; b.live > 0 {
		return
	}
	if b == l.blocks[len(l.blocks)-1].block {
		b.used = 0 // the next order begins it again
		return
	}
	l.blocks[l.search(b.first)].block = nil
	l.spare = b
	// Close the gaps once they are half of the list, so that this costs
	// each block a constant amount.
	if l.empty++; 2*l.empty > len(l.blocks) {
		l.blocks = slices.DeleteFunc(l.blocks, func(r blockRef) bool { return r.block == nil })
		l.empty = 0
	}
}

// search returns the index of the first block that begins at seq or later.
func (l *openList) search(seq uint64) int {
	i, _ := slices.BinarySearchFunc(l.blocks, seq, func(r blockRef, seq uint64) int { return cmp.Compare(r.first, seq) })
	return i
}

// page appends to dst, up to its capacity, the orders that came to rest
// after the event with Seq after, and reports whether the list holds more
// behind them.
func (l *openList) page(dst []OrderStatus, after uint64) (page []OrderStatus, more bool) {
	for _, r := range l.blocks[max(l.search(after)-1, 0):] { // the block before may reach past after
		if r.block == nil {
			continue
		}
		for i, o := range r.block.orders[:r.block.used] {
			if !r.block.holds(i) || o.RestedSeq <= after {
				continue
			}
			if len(dst) == cap(dst) {
				return dst, true
			}
			dst = append(dst, o.OrderStatus)
		}
	}
	return dst, false
}

// OpenOrders returns up to limit open orders of account, symbol by symbol in
// the order of Config.Symbols, and within a symbol in the order they came to
// rest. If symbol is not empty it returns that symbol's only. The list
// begins behind the order of afterSymbol whose RestedSeq is afterSeq, or at
// its start if afterSymbol is empty. more is false once nothing follows.
//
// Each symbol's part is read between two of its commands, and the parts one
// after the other, so they are not from one moment. A reader that goes on
// from the last order of each page gets every order that stays open
// meanwhile exactly once, whatever else is placed or finishes, and across a
// restart.
func (e *Engine) OpenOrders(ctx context.Context, account Account, symbol, afterSymbol string, afterSeq uint64, limit int) (orders []OrderStatus, more bool, err error) {
	lo, hi := 0, len(e.markets)
	if symbol != "" {
		m, ok := e.bySymbol[symbol]
		if !ok {
			return nil, false, ErrUnknownSymbol
		}
		lo, hi = m.index, m.index+1
	}
	if afterSymbol != "" {
		m, ok := e.bySymbol[afterSymbol]
		if !ok || m.index < lo || m.index >= hi {
			return nil, false, ErrUnknownSymbol
		}
		lo = m.index
	}
	orders = make([]OrderStatus, 0, limit) // here, so that no symbol waits for the memory
	for i, m := range e.markets[lo:hi] {
		after := uint64(0)
		if i == 0 && afterSymbol != "" {
			after = afterSeq
		}
		err := e.read(ctx, m, func() {
			if l := m.orders.accounts[account]; l != nil {
				orders, more = l.page(orders, after)
			}
		})
		if err != nil {
			return nil, false, err
		}
		if more || len(orders) == limit {
			return orders, more || lo+i < hi-1, nil
		}
	}
	return orders, false, nil
}

// read runs f on m's goroutine, between two commands, and waits for it. If
// it returns an error f may still run later, so the caller must leave what
// f writes alone.
func (e *Engine) read(ctx context.Context, m *market, f func()) error {
	_, err := e.send(ctx, m, request{kind: reqRead, read: f}, orWait)
	return err
}
