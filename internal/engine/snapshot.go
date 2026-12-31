package engine

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"slices"

	"github.com/sHyanorn/matching-engine/book"
)

// A snapshot holds one symbol's state after the first records of its
// command log: everything a later command reads (D073). Starting from it and
// replaying the records after it gives the state that replaying the whole
// log gives.
//
// File layout, all integers little-endian:
//
//	header:   magic "MESNAPSH" | version u16 | symbol index u16 |
//	          ID symbol bits u8 | symbol length u8 | symbol |
//	          records covered u64 | highest order-ID counter u64 |
//	          history u32 | last Seq u64 | trades so far u64 |
//	          the log's time i64 | 1 if the symbol is halted, u8
//	resting:  count u32, then each resting order in queue order
//	          (book.Book.Orders): order | account u32 |
//	          client_id length u8 | client_id | amends u32, then if that
//	          is not 0 and it has a client_id the price i64 | qty i64 it was
//	          placed with, which a retry repeats | 1 if the last amend was
//	          refused, u8, then the price i64 | qty i64 that one asked for
//	finished: count u32 | next u32, then the ring of finished orders as it
//	          lies in memory: order | state u8 | reason u8 | account u32 |
//	          client_id length u8 | client_id | amends u32 | 1 if the last
//	          amend was refused, u8
//	names:    count u32, then the client_id names that finished orders
//	          still hold, in the order they ended: account u32 |
//	          client_id length u8 | client_id | order ID u64 | side u8 |
//	          type u8 | tif u8 | price i64 | qty i64 | ended i64
//	trades:   count u32, then the most recent trades, oldest first, the last
//	          of them numbered as many as the trades so far: Seq u64 |
//	          timestamp i64 | taker's side u8 | taker's order ID u64 |
//	          maker's order ID u64 | price i64 | qty i64 |
//	          taker's account u32 | maker's account u32
//	own:      what the accounts' own events need (D131): Seq of the newest
//	          trade or end that is no longer held u64 | count u32, then each
//	          account that has had one: account u32 | how many u64 | the sum
//	          of their timestamps u64 | the account's position i64; then for
//	          each of the finished orders, oldest first, the Seq u64 and
//	          timestamp i64 of its end, and for each of the trades how much
//	          of the taker's order u64 and of the maker's u64 was filled
//	          with it
//	order:    side u8 | type u8 | tif u8 | order ID u64 | price i64 |
//	          qty i64 | filled i64 | timestamp i64 | rested Seq u64
//	CRC-32C of everything before it, u32
//
// A resting order's remaining quantity is its quantity less its fills, and
// a finished order's is 0. Its owner in the book is its account. history is
// the limit the ring was kept under.
//
// A resting order with a client_id holds its name, so no section lists it.
//
// Version 3, of v0.3.0 to v0.4.0, is read too. It has no amends, as there
// were none, and no section own, so the accounts' events are those after it.
//
// Version 2, of v0.2.0 and v0.2.1, is read too. It does not say whether the
// symbol is halted, as it never was. Its trades have no accounts:
// they are those of the trades' orders, or 0 if one of the two is no longer
// among the resting and finished orders (D091).
//
// Version 1, which no release wrote, is read too. It has no trades, neither
// their number so far nor the section, and the trades after it are numbered
// from 1 (D078). It has no time, and its names are those of open and
// finished orders alike, by account and client_id, without the time at which
// an order ended; the first record after it stands for that (D079).

const (
	snapMagic   = "MESNAPSH"
	snapVersion = 4

	snapOrderSize = 3 + 6*8
	snapNameMin   = 4 + 1 + 1 + 8 + 3 + 8 + 8 // of version 1, with a client_id of one byte
	snapTradeSize = 6*8 + 1                   // of version 2, without the accounts
)

// appendSnapshot appends to dst the snapshot of m after the first covered
// records of its log. No goroutine may run m meanwhile. It refuses an order
// status that disagrees with the book, which would be an engine bug.
func (m *market) appendSnapshot(dst []byte, covered uint64) ([]byte, error) {
	le := binary.LittleEndian
	t := m.orders
	// Room for every entry with a short client_id, so that a large snapshot
	// is not copied as it grows.
	const entry = 64
	names := 0
	for n := m.names.oldest; n != nil; n = n.later {
		names++
	}
	dst = slices.Grow(dst, entry*(len(t.open)+len(t.ring)+names+len(m.tape.ring)))
	start := len(dst)
	dst = append(dst, snapMagic...)
	dst = le.AppendUint16(dst, snapVersion)
	dst = le.AppendUint16(dst, uint16(m.index))
	dst = append(dst, byte(m.layout), byte(len(m.symbol)))
	dst = append(dst, m.symbol...)
	dst = le.AppendUint64(dst, covered)
	dst = le.AppendUint64(dst, m.counter)
	dst = le.AppendUint32(dst, uint32(t.history))
	dst = le.AppendUint64(dst, m.book.LastSeq())
	dst = le.AppendUint64(dst, m.tape.last)
	dst = le.AppendUint64(dst, uint64(m.names.now))
	dst = appendBool(dst, m.halted.Load())

	if m.names.undated != nil {
		return nil, fmt.Errorf("engine: snapshot of %s: no record yet dates the ends of %d client_ids", m.symbol, len(m.names.undated))
	}
	resting := m.book.Orders(make([]book.Order, 0, len(t.open)))
	if len(resting) != len(t.open) {
		return nil, fmt.Errorf("engine: snapshot of %s: %d orders rest in the book and %d are open", m.symbol, len(resting), len(t.open))
	}
	dst = le.AppendUint32(dst, uint32(len(resting)))
	for _, o := range resting {
		s := t.open[o.ID]
		if s == nil || s.Order != o {
			return nil, fmt.Errorf("engine: snapshot of %s: order %d rests in the book as %+v, its status is %+v", m.symbol, o.ID, o, s)
		}
		dst = appendSnapOrder(dst, o)
		dst = appendClient(dst, s.Account, s.ClientID)
		dst = le.AppendUint32(dst, s.Amends)
		if s.Amends > 0 && s.name != nil {
			dst = le.AppendUint64(dst, uint64(s.name.price))
			dst = le.AppendUint64(dst, uint64(s.name.qty))
		}
		dst = appendBool(dst, s.AmendRefused)
		if s.AmendRefused {
			w := t.refused[o.ID]
			dst = le.AppendUint64(dst, uint64(w.price))
			dst = le.AppendUint64(dst, uint64(w.qty))
		}
	}
	dst = le.AppendUint32(dst, uint32(len(t.ring)))
	dst = le.AppendUint32(dst, uint32(t.next))
	for _, s := range t.ring {
		dst = appendSnapOrder(dst, s.Order)
		dst = append(dst, byte(s.State), byte(s.Reason))
		dst = appendClient(dst, s.Account, s.ClientID)
		dst = le.AppendUint32(dst, s.Amends)
		dst = appendBool(dst, s.AmendRefused)
	}
	dst = le.AppendUint32(dst, uint32(names))
	for n := m.names.oldest; n != nil; n = n.later {
		dst = appendClient(dst, n.account, n.clientID)
		dst = le.AppendUint64(dst, uint64(n.order))
		dst = append(dst, byte(n.side), byte(n.typ), byte(n.tif))
		dst = le.AppendUint64(dst, uint64(n.price))
		dst = le.AppendUint64(dst, uint64(n.qty))
		dst = le.AppendUint64(dst, uint64(n.ended))
	}
	dst = le.AppendUint32(dst, uint32(len(m.tape.ring)))
	for i := range m.tape.ring {
		tr := &m.tape.ring[(m.tape.next+i)%len(m.tape.ring)]
		dst = le.AppendUint64(dst, tr.Seq)
		dst = le.AppendUint64(dst, uint64(tr.Timestamp))
		dst = append(dst, byte(tr.TakerSide))
		for _, v := range [...]uint64{uint64(tr.Taker), uint64(tr.Maker), uint64(tr.Price), uint64(tr.Qty)} {
			dst = le.AppendUint64(dst, v)
		}
		dst = le.AppendUint32(dst, uint32(tr.TakerAccount))
		dst = le.AppendUint32(dst, uint32(tr.MakerAccount))
	}
	dst = m.appendOwn(dst)
	return le.AppendUint32(dst, crc32.Checksum(dst[start:], castagnoli)), nil
}

func appendSnapOrder(dst []byte, o book.Order) []byte {
	dst = append(dst, byte(o.Side), byte(o.Type), byte(o.TIF))
	for _, v := range [...]uint64{uint64(o.ID), uint64(o.Price), uint64(o.Qty), uint64(o.Filled), uint64(o.Timestamp), o.RestedSeq} {
		dst = binary.LittleEndian.AppendUint64(dst, v)
	}
	return dst
}

func appendBool(dst []byte, b bool) []byte {
	if b {
		return append(dst, 1)
	}
	return append(dst, 0)
}

func appendClient(dst []byte, a Account, clientID string) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, uint32(a))
	dst = append(dst, byte(len(clientID)))
	return append(dst, clientID...)
}

// snapReader reads a snapshot's fields in order. Past the end it returns
// zeros and sets short.
type snapReader struct {
	b     []byte
	short bool
}

func (r *snapReader) bytes(n int) []byte {
	if n > len(r.b) {
		r.short, r.b = true, nil
		return make([]byte, n)
	}
	p := r.b[:n]
	r.b = r.b[n:]
	return p
}

func (r *snapReader) u8() uint8   { return r.bytes(1)[0] }
func (r *snapReader) u16() uint16 { return binary.LittleEndian.Uint16(r.bytes(2)) }
func (r *snapReader) u32() uint32 { return binary.LittleEndian.Uint32(r.bytes(4)) }
func (r *snapReader) u64() uint64 { return binary.LittleEndian.Uint64(r.bytes(8)) }

// bool reads a byte that is 0 or 1. Any other is damage, as a snapshot that
// ends too early is.
func (r *snapReader) bool() bool {
	b := r.u8()
	r.short = r.short || b > 1
	return b == 1
}

// count reads a count of entries of at least size bytes each, and refuses
// one the bytes left cannot hold, before anything is allocated for it.
func (r *snapReader) count(size int) (int, error) {
	n := int(r.u32())
	if n > len(r.b)/size {
		return 0, fmt.Errorf("%d entries of at least %d bytes in %d bytes", n, size, len(r.b))
	}
	return n, nil
}

func (r *snapReader) order() book.Order {
	o := book.Order{Side: book.Side(r.u8()), Type: book.OrderType(r.u8()), TIF: book.TIF(r.u8())}
	o.ID = book.OrderID(r.u64())
	o.Price = book.Price(r.u64())
	o.Qty = book.Qty(r.u64())
	o.Filled = book.Qty(r.u64())
	o.Timestamp = int64(r.u64())
	o.RestedSeq = r.u64()
	return o
}

func (r *snapReader) client() (Account, string, error) {
	a, n := Account(r.u32()), int(r.u8())
	if n > MaxClientIDLen {
		return 0, "", fmt.Errorf("client_id of %d bytes, at most %d", n, MaxClientIDLen)
	}
	return a, string(r.bytes(n)), nil
}

// restore gives m, a market with an empty book and order history, the state
// of snapshot b and claims its names in m.names. It returns how many
// records of the log the snapshot covers. If the snapshot was written under
// another history limit than m's, m keeps its newest finished orders, as
// many as both limits allow, and so with the trades. Damage is
// ErrCorruptLog.
func (m *market) restore(b []byte) (covered uint64, err error) {
	bad := func(format string, args ...any) (uint64, error) {
		return 0, fmt.Errorf("%w: snapshot: %s", ErrCorruptLog, fmt.Sprintf(format, args...))
	}
	if len(b) < len(snapMagic)+2+4 || string(b[:len(snapMagic)]) != snapMagic {
		return bad("%d bytes beginning %q, want the magic %q", len(b), b[:min(len(b), len(snapMagic))], snapMagic)
	}
	version := binary.LittleEndian.Uint16(b[len(snapMagic):])
	if version < 1 || version > snapVersion {
		return 0, fmt.Errorf("engine: snapshot version %d, this engine reads 1 to %d", version, snapVersion)
	}
	body := b[:len(b)-4]
	if sum, stored := crc32.Checksum(body, castagnoli), binary.LittleEndian.Uint32(b[len(body):]); sum != stored {
		return bad("checksum mismatch: stored %08x, computed %08x", stored, sum)
	}
	r := &snapReader{b: body[len(snapMagic)+2:]}
	index, layout := int(r.u16()), idLayout(r.u8())
	symbol := string(r.bytes(int(r.u8())))
	if r.short {
		return bad("header cut short")
	}
	if symbol != m.symbol || index != m.index || layout != m.layout {
		return 0, fmt.Errorf("engine: snapshot is for symbol %q at index %d with the symbol in %d bits of an order ID, configured %q at index %d with %d",
			symbol, index, layout, m.symbol, m.index, m.layout)
	}
	covered, counter, history, lastSeq := r.u64(), r.u64(), int(r.u32()), r.u64()
	if history < 1 {
		return bad("history limit 0")
	}
	lastTrade, now := uint64(0), int64(0)
	if version > 1 {
		lastTrade, now = r.u64(), int64(r.u64())
	}
	halted := byte(0)
	if version > 2 {
		if halted = r.u8(); halted > 1 {
			return bad("halted is %d, want 0 or 1", halted)
		}
	}
	ours := func(id book.OrderID) bool {
		c := m.layout.counter(id)
		return m.layout.symbol(id) == m.index && c > 0 && c <= counter
	}

	n, err := r.count(snapOrderSize + 5)
	if err != nil {
		return bad("resting orders: %v", err)
	}
	resting := make([]book.Order, n)
	open := make([]*openOrder, n)
	refused := make(map[book.OrderID]wanted)
	for i := range resting {
		o := r.order()
		o.Remaining = o.Qty - o.Filled
		a, id, err := r.client()
		if err != nil {
			return bad("%v", err)
		}
		if !ours(o.ID) {
			return bad("order %d is not one of this symbol's up to counter %d", o.ID, counter)
		}
		o.Owner = uint32(a)
		resting[i] = o
		open[i] = &openOrder{OrderStatus: OrderStatus{Order: o, Account: a, Symbol: m.symbol, ClientID: id, State: StateOpen}}
		if version > 3 {
			open[i].Amends = r.u32()
		}
		if open[i].Amends > 0 && id != "" {
			open[i].name = &name{price: book.Price(r.u64()), qty: book.Qty(r.u64())} // for the claim below
		}
		if version > 3 && r.bool() {
			open[i].AmendRefused = true
			refused[o.ID] = wanted{book.Price(r.u64()), book.Qty(r.u64())}
		}
	}
	bk, err := book.Restore(resting, lastSeq)
	if err != nil {
		return bad("%v", err)
	}

	n, err = r.count(snapOrderSize + 7)
	if err != nil {
		return bad("finished orders: %v", err)
	}
	next := int(r.u32())
	if n > history || (n < history && next != 0) || (n == history && next >= history) {
		return bad("%d finished orders, next %d, under a history limit of %d", n, next, history)
	}
	ring := make([]OrderStatus, n)
	for i := range ring {
		s := &ring[i]
		s.Order = r.order()
		s.State, s.Reason = OrderState(r.u8()), book.Reason(r.u8())
		if s.Account, s.ClientID, err = r.client(); err != nil {
			return bad("%v", err)
		}
		if version > 3 {
			s.Amends, s.AmendRefused = r.u32(), r.bool()
		}
		s.Symbol, s.Owner = m.symbol, uint32(s.Account)
		if s.State < StateFilled || s.State > StateRejected || !ours(s.ID) {
			return bad("finished order %d in state %v is not one of this symbol's up to counter %d", s.ID, s.State, counter)
		}
	}

	n, err = r.count(snapNameMin)
	if err != nil {
		return bad("names: %v", err)
	}
	type endedName struct {
		clientKey
		cmd   book.Command
		ended int64
	}
	names := make([]endedName, n)
	last := int64(0) // when the name before ended
	for i := range names {
		nm := &names[i]
		if nm.account, nm.clientID, err = r.client(); err != nil {
			return bad("%v", err)
		}
		nm.cmd = book.Command{OrderID: book.OrderID(r.u64()), Side: book.Side(r.u8()), Type: book.OrderType(r.u8()), TIF: book.TIF(r.u8())}
		nm.cmd.Price, nm.cmd.Qty = book.Price(r.u64()), book.Qty(r.u64())
		if version > 1 {
			nm.ended = int64(r.u64())
		}
		if nm.clientID == "" || nm.ended < last || nm.ended > now || !ours(nm.cmd.OrderID) {
			return bad("name %d, %q of account %d for order %d ended at %d: empty, out of order or not this symbol's", i, nm.clientID, nm.account, nm.cmd.OrderID, nm.ended)
		}
		last = nm.ended
	}
	var trades []Trade
	if version > 1 {
		if n, err = r.count(snapTradeSize); err != nil {
			return bad("trades: %v", err)
		}
		if uint64(n) > lastTrade || (n == 0) != (lastTrade == 0) {
			return bad("%d recent trades of %d so far", n, lastTrade)
		}
		trades = make([]Trade, n)
		for i := range trades {
			tr := &trades[i]
			*tr = Trade{ID: lastTrade - uint64(n-1-i), Seq: r.u64(), Timestamp: int64(r.u64()), TakerSide: book.Side(r.u8()),
				Taker: book.OrderID(r.u64()), Maker: book.OrderID(r.u64()), Price: book.Price(r.u64()), Qty: book.Qty(r.u64())}
			if version > 2 {
				tr.TakerAccount, tr.MakerAccount = Account(r.u32()), Account(r.u32())
			}
			if tr.Seq > lastSeq || (i > 0 && tr.Seq <= trades[i-1].Seq) || !tr.TakerSide.Valid() || !ours(tr.Taker) || !ours(tr.Maker) {
				return bad("trade %d at Seq %d between orders %d and %d: out of order, without a side or not this symbol's", tr.ID, tr.Seq, tr.Taker, tr.Maker)
			}
		}
	}
	own := ownState{gone: lastSeq, ends: make([]ending, len(ring))}
	if version > 3 {
		if own, err = readOwn(r, len(ring), len(trades), lastSeq); err != nil {
			return bad("%v", err)
		}
	}
	if r.short || len(r.b) > 0 {
		return bad("%d bytes do not hold the sections their counts give", len(b))
	}
	// Each order once, in the book or the history.
	seen := make(map[book.OrderID]bool, len(resting)+len(ring))
	for _, o := range slices.Concat(resting, ringOrders(ring)) {
		if seen[o.ID] {
			return bad("order %d appears twice", o.ID)
		}
		seen[o.ID] = true
	}

	m.book, m.counter = bk, counter
	m.halted.Store(halted == 1)
	t := m.orders
	// They stand in queue order, and rest in the order they came to.
	slices.SortFunc(open, func(a, b *openOrder) int { return cmp.Compare(a.RestedSeq, b.RestedSeq) })
	for _, o := range open {
		if o.ClientID != "" {
			placed := book.Command{OrderID: o.ID, Side: o.Side, Type: o.Type, TIF: o.TIF, Price: o.Price, Qty: o.Qty}
			if o.name != nil {
				placed.Price, placed.Qty = o.name.price, o.name.qty
			}
			o.name = m.names.table.take(o.Account, o.ClientID, placed)
		}
		t.rest(o)
	}
	t.refused = refused
	if history != t.history {
		// Oldest first, then the newest that fit.
		ring = slices.Concat(ring[next:], ring[:next])
		ring, next = ring[len(ring)-min(len(ring), t.history):], 0
	}
	if len(ring) > cap(t.ring) {
		t.ring = make([]OrderStatus, 0, ringCap(len(ring), t.history))
	}
	t.ring = append(t.ring, ring...)
	t.next = next
	for i, s := range t.ring {
		t.index[s.ID] = i
	}
	m.names.now = now
	for _, nm := range names {
		if version == 1 && t.open[nm.cmd.OrderID] != nil {
			continue // its order rests
		}
		n := m.names.table.take(nm.account, nm.clientID, nm.cmd)
		if version == 1 {
			m.names.undated = append(m.names.undated, n)
			continue
		}
		n.open, n.ended = false, nm.ended
		m.names.append(n)
	}
	if version == 2 {
		for i := range trades {
			tr := &trades[i]
			taker, known := t.lookup(tr.Taker)
			maker, both := t.lookup(tr.Maker)
			if known && both {
				tr.TakerAccount, tr.MakerAccount = taker.Account, maker.Account
			}
		}
	}
	for _, tr := range trades {
		if tr.TakerAccount == 0 || tr.MakerAccount == 0 {
			m.tape.bare = tr.ID
		}
	}
	m.restoreOwn(own, trades)
	m.tape.last = lastTrade
	trades = trades[len(trades)-min(len(trades), m.tape.limit):]
	m.tape.ring = append(make([]Trade, 0, ringCap(len(trades), m.tape.limit)), trades...)
	return covered, nil
}

func ringOrders(ring []OrderStatus) []book.Order {
	orders := make([]book.Order, len(ring))
	for i, s := range ring {
		orders[i] = s.Order
	}
	return orders
}

// ringCap is the capacity of a ring of finished orders or trades once it
// holds n under limit h, as grown makes it from nothing.
func ringCap(n, h int) int {
	c := 0
	for c < n {
		c = min(max(2*c, historyBlock), h)
	}
	return c
}
