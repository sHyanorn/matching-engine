package main

// The soak's own book: price before time, written from docs/API.md.

import (
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
)

type Ord struct {
	ID          uint64
	Acct        int
	Side        int8 // 0 buy, 1 sell
	Typ         byte // 'L' or 'M'
	TIF         string
	Price, Stop int64
	Qty, Filled int64
	Amends      int
	CID         string
	Trig        bool
	Rest        uint64 // the seq that put it in its place
}

func (o *Ord) rem() int64 { return o.Qty - o.Filled }

type Level struct {
	P   int64
	Qty int64
	Q   []*Ord
}

// Book is one symbol.
type Book struct {
	Seq, Trades uint64
	LastPrice   int64
	Bids, Asks  []*Level // best first
	Parked      []*Ord   // in the order parked
	Open        map[uint64]*Ord
	LevelSum    uint64
	// Per account: events told on its stream, the sum of their hashes, and the position.
	Acc map[int]*AccSum
}

type AccSum struct {
	N   uint64
	Sum uint64
	Pos int64
}

func newBook() *Book { return &Book{Open: map[uint64]*Ord{}, Acc: map[int]*AccSum{}} }

func (b *Book) clone() *Book {
	c := *b
	c.Open = make(map[uint64]*Ord, len(b.Open))
	c.Acc = make(map[int]*AccSum, len(b.Acc))
	for k, v := range b.Acc {
		x := *v
		c.Acc[k] = &x
	}
	cp := func(o *Ord) *Ord { x := *o; c.Open[o.ID] = &x; return &x }
	side := func(ls []*Level) []*Level {
		out := make([]*Level, len(ls))
		for i, l := range ls {
			n := &Level{P: l.P, Qty: l.Qty, Q: make([]*Ord, len(l.Q))}
			for j, o := range l.Q {
				n.Q[j] = cp(o)
			}
			out[i] = n
		}
		return out
	}
	c.Bids, c.Asks = side(b.Bids), side(b.Asks)
	c.Parked = make([]*Ord, len(b.Parked))
	for i, o := range b.Parked {
		c.Parked[i] = cp(o)
	}
	return &c
}

type Ev struct {
	Seq       uint64 `json:"seq"`
	TS        int64  `json:"ts"`
	Type      string `json:"type"`
	OrderID   uint64 `json:"order_id"`
	MakerID   uint64 `json:"maker_id"`
	TradeID   uint64 `json:"trade_id"`
	Side      string `json:"side"`
	Price     int64  `json:"price"`
	Stop      int64  `json:"stop_price"`
	Qty       int64  `json:"qty"`
	Reason    string `json:"reason"`
	Remaining *int64 `json:"remaining_qty,omitempty"`
	Requeued  *bool  `json:"requeued,omitempty"`
	LevelSide string `json:"level_side"`
	LevelQty  int64  `json:"level_qty"`
	LevelN    int    `json:"level_orders"`

	takerAcct, makerAcct int
}

var sides = [2]string{"buy", "sell"}

func h64(format string, a ...any) uint64 {
	h := fnv.New64a()
	fmt.Fprintf(h, format, a...)
	return h.Sum64()
}

func levelHash(side int8, p, q int64, n int) uint64 {
	if n == 0 && q == 0 {
		return 0
	}
	x := uint64(p)*0x9E3779B97F4A7C15 ^ uint64(q)*0xC2B2AE3D27D4EB4F ^ uint64(n)*0x165667B19E3779F9 ^ uint64(side+1)*0xD6E8FEB86659FD93
	x ^= x >> 31
	x *= 0xBF58476D1CE4E5B9
	return x ^ x>>29
}

func (b *Book) levels(s int8) *[]*Level {
	if s == 0 {
		return &b.Bids
	}
	return &b.Asks
}

func (b *Book) find(s int8, p int64) (int, bool) {
	ls := *b.levels(s)
	i := sort.Search(len(ls), func(i int) bool {
		if s == 0 {
			return ls[i].P <= p
		}
		return ls[i].P >= p
	})
	return i, i < len(ls) && ls[i].P == p
}

// touch changes the level at p by dq and, if o is given, adds or removes it.
func (b *Book) touch(o *Ord, dq int64, add, remove bool, e *Ev) {
	ls := b.levels(o.Side)
	i, ok := b.find(o.Side, o.Price)
	if !ok {
		if !add {
			panic(diffErr("own book: no level"))
		}
		*ls = slices.Insert(*ls, i, &Level{P: o.Price})
	}
	l := (*ls)[i]
	b.LevelSum -= levelHash(o.Side, l.P, l.Qty, len(l.Q))
	l.Qty += dq
	if add {
		l.Q = append(l.Q, o)
	}
	if remove {
		j := slices.Index(l.Q, o)
		l.Q = slices.Delete(l.Q, j, j+1)
	}
	b.LevelSum += levelHash(o.Side, l.P, l.Qty, len(l.Q))
	if e != nil {
		e.LevelSide, e.LevelQty, e.LevelN = sides[o.Side], l.Qty, len(l.Q)
	}
	if len(l.Q) == 0 {
		*ls = slices.Delete(*ls, i, i+1)
	}
}

type diffErr string

func (d diffErr) Error() string { return string(d) }

type run struct {
	b    *Book
	evs  []Ev
	sums []uint64 // the level sum after each event
}

func (r *run) emit(e Ev) {
	r.b.Seq++
	e.Seq = r.b.Seq
	r.evs = append(r.evs, e)
	r.sums = append(r.sums, r.b.LevelSum)
}

func (b *Book) acc(a int) *AccSum {
	s := b.Acc[a]
	if s == nil {
		s = &AccSum{}
		b.Acc[a] = s
	}
	return s
}

func fillHash(trade, id uint64, side string, price, qty, filled int64, maker bool) uint64 {
	return h64("f%d,%d,%s,%d,%d,%d,%t", trade, id, side, price, qty, filled, maker)
}
func endHash(id uint64, status, reason string, filled, qty, price int64) uint64 {
	return h64("e%d,%s,%s,%d,%d,%d", id, status, reason, filled, qty, price)
}
func trigHash(id uint64) uint64 { return h64("t%d", id) }

func (b *Book) told(a int, h uint64) {
	s := b.acc(a)
	s.N++
	s.Sum += h
}

func (b *Book) end(o *Ord, status, reason string) {
	b.told(o.Acct, endHash(o.ID, status, reason, o.Filled, o.Qty, o.Price))
}

func crosses(o *Ord, p int64) bool {
	if o.Typ == 'M' {
		return true
	}
	if o.Side == 0 {
		return p <= o.Price
	}
	return p >= o.Price
}

// Cmd is one request of the soak and, once it is there, its answer.
type Cmd struct {
	N     uint64
	Kind  byte // N new, A amend, C cancel, D cancel on disconnect
	Acct  int
	Sym   int
	Side  int8
	Typ   byte
	TIF   string
	Price int64
	Stop  int64
	Qty   int64
	CID   string
	OID   uint64
	Amend int

	Sent, Answered int64 // unix ns
	Tries          int
	Code           int
	Err, Msg       string
	ErrOID         uint64
	Order          *OrderJSON
	Evs            []Ev
}

type OrderJSON struct {
	OrderID   uint64 `json:"order_id"`
	Symbol    string `json:"symbol"`
	ClientID  string `json:"client_id"`
	Side      string `json:"side"`
	Type      string `json:"type"`
	TIF       string `json:"tif"`
	Price     int64  `json:"price"`
	Stop      int64  `json:"stop_price"`
	Triggered bool   `json:"triggered"`
	Qty       int64  `json:"qty"`
	Filled    int64  `json:"filled_qty"`
	Remaining int64  `json:"remaining_qty"`
	Amends    int    `json:"amends"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	TS        int64  `json:"ts"`
}

// result is what the own book says of a command.
type result struct {
	evs     []Ev
	sums    []uint64
	main    int // how many of evs are in the answer
	refused string
	status  string // of the order after the command, "" if not in question
	reason  string
	order   Ord
}

// apply carries out c on b as the API describes.
func (b *Book) apply(c *Cmd) (res result) {
	r := &run{b: b}
	var o *Ord
	status, reason := "", ""
	switch c.Kind {
	case 'N':
		o = &Ord{ID: c.OID, Acct: c.Acct, Side: c.Side, Typ: c.Typ, TIF: c.TIF, Price: c.Price, Stop: c.Stop, Qty: c.Qty, CID: c.CID}
		if c.Stop != 0 {
			if b.reached(c.Side, c.Stop) {
				status, reason = "rejected", "stop_reached"
				b.reject(r, o, reason)
				break
			}
			b.Open[o.ID] = o
			b.Parked = append(b.Parked, o)
			r.emit(Ev{Type: "accepted", OrderID: o.ID})
			r.emit(Ev{Type: "parked", OrderID: o.ID})
			o.Rest = b.Seq
			status = "parked"
			break
		}
		if o.TIF == "post_only" && b.wouldTrade(o) {
			status, reason = "rejected", "would_trade"
			b.reject(r, o, reason)
			break
		}
		if o.TIF == "fok" {
			if reason = b.fok(o); reason != "" {
				status = "rejected"
				b.reject(r, o, reason)
				break
			}
		}
		r.emit(Ev{Type: "accepted", OrderID: o.ID})
		status, reason = b.enter(r, o)
	case 'A':
		o = b.Open[c.OID]
		if o == nil {
			panic(diffErr("amend of an order that is not open"))
		}
		if o.Acct != c.Acct || c.Amend != o.Amends+1 {
			panic(diffErr(fmt.Sprintf("amend %d of order %d that has %d", c.Amend, o.ID, o.Amends)))
		}
		refuse := func(why string) {
			res.refused = why
			o.Amends++
			r.emit(Ev{Type: "rejected", OrderID: o.ID, Reason: why})
		}
		parked := o.Stop != 0 && !o.Trig
		if parked {
			same := c.Stop == o.Stop && c.Price == o.Price
			switch {
			case c.Stop == 0 || (c.Price == 0) != (o.Typ == 'M'):
				refuse("amend_mismatch")
			case same && c.Qty == o.Qty:
				panic(diffErr("amend to what the order has"))
			case b.reached(o.Side, c.Stop):
				refuse("stop_reached")
			default:
				o.Amends++
				keeps := same && c.Qty < o.Qty
				o.Price, o.Stop, o.Qty = c.Price, c.Stop, c.Qty
				r.emit(Ev{Type: "amended", OrderID: o.ID})
				if !keeps {
					i := slices.Index(b.Parked, o)
					b.Parked = append(slices.Delete(b.Parked, i, i+1), o)
					o.Rest = b.Seq
				}
				status = "parked"
			}
			break
		}
		if c.Stop != 0 {
			refuse("amend_mismatch")
			break
		}
		if c.Qty <= o.Filled {
			o.Amends++
			status, reason = "canceled", "amended"
			b.remove(r, o, "amended")
			break
		}
		if c.Price == o.Price && c.Qty == o.Qty {
			panic(diffErr("amend to what the order has"))
		}
		if c.Price == o.Price && c.Qty < o.Qty {
			o.Amends++
			e := Ev{Type: "amended", OrderID: o.ID}
			d := o.Qty - c.Qty
			o.Qty = c.Qty
			b.touch(o, -d, false, false, &e)
			r.emit(e)
			status = "open"
			break
		}
		if o.TIF == "post_only" {
			t := *o
			t.Price = c.Price
			if b.wouldTrade(&t) {
				refuse("would_trade")
				break
			}
		}
		o.Amends++
		r.emit(Ev{Type: "amended", OrderID: o.ID})
		e := Ev{Type: "dequeued", OrderID: o.ID}
		b.touch(o, -o.rem(), false, true, &e)
		r.emit(e)
		delete(b.Open, o.ID)
		o.Price, o.Qty = c.Price, c.Qty
		status, reason = b.enter(r, o)
	case 'C', 'D':
		o = b.Open[c.OID]
		if o == nil {
			panic(diffErr(fmt.Sprintf("cancel of order %d, which is not open", c.OID)))
		}
		if o.Acct != c.Acct {
			panic(diffErr("cancel of another account's order"))
		}
		status, reason = "canceled", "user_cancel"
		b.remove(r, o, reason)
	}
	res.main = len(r.evs)
	b.cascade(r)
	if status == "open" { // a stop order that it triggered can have traded with it
		if x := b.Open[o.ID]; x == nil {
			if o.rem() == 0 {
				status = "filled"
			}
		}
	}
	res.evs, res.sums, res.status, res.reason, res.order = r.evs, r.sums, status, reason, *o
	return res
}

func (b *Book) reject(r *run, o *Ord, reason string) {
	r.emit(Ev{Type: "rejected", OrderID: o.ID, Reason: reason})
	b.end(o, "rejected", reason)
}

func (b *Book) reached(side int8, stop int64) bool {
	if b.Trades == 0 {
		return false
	}
	if side == 0 {
		return b.LastPrice >= stop
	}
	return b.LastPrice <= stop
}

func (b *Book) wouldTrade(o *Ord) bool {
	other := *b.levels(1 - o.Side)
	return len(other) > 0 && crosses(o, other[0].P)
}

func (b *Book) fok(o *Ord) string {
	var all, own int64
	own = -1
	for _, l := range *b.levels(1 - o.Side) {
		if !crosses(o, l.P) {
			break
		}
		for _, m := range l.Q {
			if m.Acct == o.Acct && own < 0 {
				own = all
			}
			all += m.rem()
		}
	}
	if all < o.Qty {
		return "fok_unfillable"
	}
	if own >= 0 && own < o.Qty {
		return "self_trade"
	}
	return ""
}

// remove takes an open or parked order out.
func (b *Book) remove(r *run, o *Ord, reason string) {
	e := Ev{Type: "canceled", OrderID: o.ID, Qty: o.rem(), Reason: reason}
	if o.Stop != 0 && !o.Trig {
		i := slices.Index(b.Parked, o)
		b.Parked = slices.Delete(b.Parked, i, i+1)
	} else {
		b.touch(o, -o.rem(), false, true, &e)
	}
	delete(b.Open, o.ID)
	r.emit(e)
	b.end(o, "canceled", reason)
}

// enter matches o and rests or cancels what is left.
func (b *Book) enter(r *run, o *Ord) (status, reason string) {
	for o.rem() > 0 {
		other := *b.levels(1 - o.Side)
		if len(other) == 0 || !crosses(o, other[0].P) {
			break
		}
		m := other[0].Q[0]
		if m.Acct == o.Acct {
			r.emit(Ev{Type: "canceled", OrderID: o.ID, Qty: o.rem(), Reason: "self_trade"})
			b.end(o, "canceled", "self_trade")
			return "canceled", "self_trade"
		}
		q := min(o.rem(), m.rem())
		b.Trades++
		e := Ev{Type: "trade", OrderID: o.ID, MakerID: m.ID, TradeID: b.Trades, Side: sides[o.Side], Price: m.Price, Qty: q, takerAcct: o.Acct, makerAcct: m.Acct}
		b.touch(m, -q, false, m.rem() == q, &e)
		o.Filled += q
		m.Filled += q
		b.LastPrice = m.Price
		r.emit(e)
		b.told(o.Acct, fillHash(e.TradeID, o.ID, sides[o.Side], m.Price, q, o.Filled, false))
		b.told(m.Acct, fillHash(e.TradeID, m.ID, sides[m.Side], m.Price, q, m.Filled, true))
		sgn := int64(1 - 2*int64(o.Side))
		b.acc(o.Acct).Pos += sgn * q
		b.acc(m.Acct).Pos -= sgn * q
		if m.rem() == 0 {
			delete(b.Open, m.ID)
			b.end(m, "filled", "")
		}
	}
	if o.rem() == 0 {
		b.end(o, "filled", "")
		return "filled", ""
	}
	if o.Typ == 'M' || o.TIF == "ioc" {
		r.emit(Ev{Type: "canceled", OrderID: o.ID, Qty: o.rem(), Reason: "ioc_remainder"})
		b.end(o, "canceled", "ioc_remainder")
		return "canceled", "ioc_remainder"
	}
	e := Ev{Type: "rested", OrderID: o.ID, Qty: o.rem(), Price: o.Price}
	b.Open[o.ID] = o
	b.touch(o, o.rem(), true, false, &e)
	r.emit(e)
	o.Rest = b.Seq
	return "open", ""
}

// cascade triggers the stop orders that the trades of r reach.
func (b *Book) cascade(r *run) {
	if len(b.Parked) == 0 {
		return
	}
	var low, high int64 = 1 << 62, 0
	from := 0
	for side := int8(0); ; side = 1 - side {
		for ; from < len(r.evs); from++ {
			if e := &r.evs[from]; e.Type == "trade" {
				low, high = min(low, e.Price), max(high, e.Price)
			}
		}
		o := b.due(side, low, high)
		if o == nil {
			side = 1 - side
			if o = b.due(side, low, high); o == nil {
				return
			}
		}
		i := slices.Index(b.Parked, o)
		b.Parked = slices.Delete(b.Parked, i, i+1)
		delete(b.Open, o.ID)
		o.Trig = true
		r.emit(Ev{Type: "triggered", OrderID: o.ID})
		b.told(o.Acct, trigHash(o.ID))
		b.enter(r, o)
	}
}

func (b *Book) due(side int8, low, high int64) *Ord {
	var best *Ord
	for _, o := range b.Parked {
		if o.Side != side {
			continue
		}
		if side == 0 && o.Stop <= high && (best == nil || o.Stop < best.Stop) ||
			side == 1 && o.Stop >= low && (best == nil || o.Stop > best.Stop) {
			best = o
		}
	}
	return best
}
