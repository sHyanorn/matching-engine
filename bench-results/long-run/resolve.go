package main

// Puts the commands of one symbol between two checks in the order that their
// event numbers give and carries each out on the own book.

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"time"
)

// Trade is one public trade, with the accounts of the own book.
type Trade struct {
	ID    uint64 `json:"trade_id"`
	Seq   uint64 `json:"book_seq"`
	Price int64  `json:"price"`
	Qty   int64  `json:"qty"`
	Side  string `json:"taker_side"`
	Taker uint64 `json:"taker_order_id"`
	Maker uint64 `json:"maker_order_id"`
	TS    int64  `json:"ts"`
	TA    int    `json:"taker_account"`
	MA    int    `json:"maker_account"`
}

func (t *Trade) hash() uint64 {
	return h64("%d %d %d %d %s %d %d %d", t.ID, t.Seq, t.Price, t.Qty, t.Side, t.Taker, t.Maker, t.TS)
}

type step struct {
	c   *Cmd
	end uint64 // the seq after it
}

type segment struct {
	base   uint64
	steps  []step
	sums   []uint64 // level sum after event base+1+i
	trades []Trade  // as the own book makes them, TS of the public list
}

func (s *segment) sum(seq uint64) (uint64, bool) {
	if seq <= s.base || seq-s.base > uint64(len(s.sums)) {
		return 0, false
	}
	return s.sums[seq-s.base-1], true
}

func isRefusal(e string) bool {
	return e == "would_trade" || e == "stop_reached" || e == "amend_mismatch"
}

// class says what is known of an answered command: "known" with its events,
// "must" if it was done at a place not told, "may" if it may have been, "none".
func (c *Cmd) class() (string, error) {
	switch {
	case c.Kind == 'D':
		return "must", nil
	case c.Code == 200 && len(c.Evs) > 0:
		return "known", nil
	case c.Code == 200 && c.Tries > 1 && c.Kind != 'C':
		return "must", nil
	case c.Kind == 'A' && c.Code == 409 && isRefusal(c.Err):
		return "must", nil
	case c.Kind != 'N' && c.Code == 409 && c.Err == "order_finished":
		if c.Tries > 1 {
			return "may", nil
		}
		return "none", nil
	}
	return "", fmt.Errorf("unexpected answer: %s", c)
}

func (c *Cmd) String() string {
	return fmt.Sprintf("%c n=%d acct=%d sym=%d %s %c %s price=%d stop=%d qty=%d cid=%s oid=%d amend=%d sent=%d answered=%d tries=%d -> %d %s %q order=%+v events=%d",
		c.Kind, c.N, c.Acct, c.Sym, sides[c.Side], c.Typ, c.TIF, c.Price, c.Stop, c.Qty, c.CID, c.OID, c.Amend, c.Sent, c.Answered, c.Tries, c.Code, c.Err, c.Msg, c.Order, len(c.Evs))
}

func try(b *Book, c *Cmd) (res result, err error) {
	defer func() {
		if p := recover(); p != nil {
			d, ok := p.(diffErr)
			if !ok {
				panic(p)
			}
			err = d
		}
	}()
	return b.apply(c), nil
}

// verify compares what the own book says of c with the answer and the trades.
func verify(c *Cmd, res *result, feed map[uint64]*Trade) error {
	for i := range res.evs {
		e := &res.evs[i]
		t := feed[e.Seq]
		if e.Type != "trade" {
			if t != nil {
				return fmt.Errorf("seq %d is trade %+v, the own book has %s of %d there", e.Seq, *t, e.Type, e.OrderID)
			}
			continue
		}
		if t == nil {
			return fmt.Errorf("the own book has a trade at seq %d that the engine does not list: %+v", e.Seq, *e)
		}
		if t.ID != e.TradeID || t.Price != e.Price || t.Qty != e.Qty || t.Side != e.Side || t.Taker != e.OrderID || t.Maker != e.MakerID {
			return fmt.Errorf("trade differs: engine %+v, own book %+v", *t, *e)
		}
		if t.TA != 0 && (t.TA != e.takerAcct || t.MA != e.makerAcct) {
			return fmt.Errorf("accounts of trade differ: engine %+v, own book %d %d", *t, e.takerAcct, e.makerAcct)
		}
	}
	if len(c.Evs) > 0 {
		if len(c.Evs) != res.main {
			return fmt.Errorf("the answer has %d events, the own book %d: %+v / %+v", len(c.Evs), res.main, c.Evs, res.evs)
		}
		for i := range c.Evs {
			g, w := &c.Evs[i], &res.evs[i]
			if g.Seq != w.Seq || g.Type != w.Type || g.OrderID != w.OrderID || g.MakerID != w.MakerID || g.TradeID != w.TradeID || g.Reason != w.Reason ||
				w.Type == "trade" && (g.Price != w.Price || g.Qty != w.Qty || g.Side != w.Side) ||
				(w.Type == "canceled" || w.Type == "rested") && g.Qty != w.Qty ||
				g.LevelSide != w.LevelSide || g.LevelQty != w.LevelQty || g.LevelN != w.LevelN {
				return fmt.Errorf("event differs: engine %+v, own book %+v", *g, *w)
			}
		}
	}
	if c.Kind == 'A' {
		want := ""
		if c.Code == 409 && isRefusal(c.Err) {
			want = c.Err
		}
		if c.Err != "order_finished" && res.refused != want || c.Err == "order_finished" && res.refused == "" {
			return fmt.Errorf("the amend is refused with %q, the own book says %q", want, res.refused)
		}
	}
	if o := c.Order; o != nil && len(c.Evs) > 0 {
		w := &res.order
		rem := int64(0)
		if res.status == "open" || res.status == "parked" {
			rem = w.rem()
		}
		if o.Status != res.status || o.Reason != res.reason || o.Filled != w.Filled || o.Remaining != rem || o.Amends != w.Amends || o.Qty != w.Qty || o.Price != w.Price || o.Stop != w.Stop || o.Triggered != w.Trig || o.ClientID != w.CID {
			return fmt.Errorf("status differs: engine %+v, own book %s %s %+v", *o, res.status, res.reason, *w)
		}
	} else if o != nil && c.Kind == 'N' { // the status now of an order placed before
		if (o.Status == "rejected") != (res.status == "rejected") || o.Status == "rejected" && o.Reason != res.reason {
			return fmt.Errorf("the order placed before is %s %s, the own book says %s %s", o.Status, o.Reason, res.status, res.reason)
		}
	}
	return nil
}

// resolve brings b to seq final. b is changed; on an error use a clone again.
func resolve(b *Book, cmds []*Cmd, trades []Trade, final uint64, told map[uint64]uint64, rng *rand.Rand) (*Book, *segment, error) {
	seg := &segment{base: b.Seq, sums: make([]uint64, 0, final-b.Seq)}
	feed := make(map[uint64]*Trade, len(trades))
	for i := range trades {
		feed[trades[i].Seq] = &trades[i]
	}
	known := map[uint64]*Cmd{}
	var starts []uint64
	type float struct {
		c      *Cmd
		must   bool
		lo, hi int64
		used   bool
	}
	var floats []*float
	for _, c := range cmds {
		k, err := c.class()
		if err != nil {
			return b, seg, err
		}
		switch k {
		case "known":
			s := c.Evs[0].Seq
			if o := known[s]; o != nil {
				return b, seg, fmt.Errorf("two answers with seq %d: %s and %s", s, o, c)
			}
			if s <= b.Seq {
				return b, seg, fmt.Errorf("seq %d given again: %s", s, c)
			}
			known[s] = c
			starts = append(starts, s)
		case "must", "may":
			f := &float{c: c, must: k == "must", lo: c.Sent, hi: c.Answered}
			if c.Kind == 'N' && c.Order != nil {
				f.lo, f.hi = c.Order.TS, c.Order.TS
			}
			floats = append(floats, f)
		}
	}
	slices.Sort(starts)
	if rng == nil {
		sort.SliceStable(floats, func(i, j int) bool { return floats[i].lo+floats[i].hi < floats[j].lo+floats[j].hi })
	} else {
		rng.Shuffle(len(floats), func(i, j int) { floats[i], floats[j] = floats[j], floats[i] })
	}
	keep := func(c *Cmd, res *result) {
		seg.steps = append(seg.steps, step{c, b.Seq})
		seg.sums = append(seg.sums, res.sums...)
		for i := range res.evs {
			if e := &res.evs[i]; e.Type == "trade" {
				t := *feed[e.Seq]
				t.TA, t.MA = e.takerAcct, e.makerAcct
				seg.trades = append(seg.trades, t)
			}
		}
	}
	const slack = 1e6
	var last int64 // the time of the last known command
	for b.Seq < final {
		if c := known[b.Seq+1]; c != nil {
			res, err := try(b, c)
			if err == nil {
				err = verify(c, &res, feed)
			}
			if err != nil {
				return b, seg, fmt.Errorf("seq %d: %w\n  %s", b.Seq, err, c)
			}
			last = c.Evs[0].TS
			keep(c, &res)
			continue
		}
		from := b.Seq
		i := sort.Search(len(starts), func(i int) bool { return starts[i] > from })
		to, next := final, int64(1<<62)
		if i < len(starts) {
			to, next = starts[i]-1, known[starts[i]].Evs[0].TS
		}
		if to > final {
			return b, seg, fmt.Errorf("an answer has seq %d, the book is at %d", to+1, final)
		}
		var cand []*float
		for _, f := range floats {
			if !f.used && f.hi >= last-slack && f.lo <= next+slack {
				cand = append(cand, f)
			}
		}
		var why error
		tries := 0
		type done struct {
			c   *Cmd
			res result
		}
		var fill func(b *Book, path []done) (*Book, []done)
		fill = func(b *Book, path []done) (*Book, []done) {
			if b.Seq == to {
				return b, path
			}
			if b.Seq > to {
				return nil, nil
			}
			for _, f := range cand {
				if tries++; f.used || tries > 3000 {
					continue
				}
				n := b.clone()
				res, err := try(n, f.c)
				if err == nil {
					err = verify(f.c, &res, feed)
				}
				for i := range res.evs { // the streams of the books tell what stood after an event
					if x, ok := told[res.evs[i].Seq]; ok && err == nil && x != res.sums[i] {
						err = fmt.Errorf("a stream told other levels at seq %d", res.evs[i].Seq)
					}
				}
				if err != nil {
					why = fmt.Errorf("%w\n  %s", err, f.c)
					continue
				}
				f.used = true
				if g, p := fill(n, append(path, done{f.c, res})); g != nil {
					return g, p
				}
				f.used = false
			}
			return nil, nil
		}
		g, path := fill(b, nil)
		if g == nil {
			return b, seg, fmt.Errorf("seq %d to %d belong to no answer (%d candidates, the last tried: %v)", from+1, to, len(cand), why)
		}
		b = g
		for i := range path {
			b2 := b.Seq
			b.Seq = path[i].res.evs[len(path[i].res.evs)-1].Seq
			keep(path[i].c, &path[i].res)
			b.Seq = b2
		}
	}
	for _, s := range starts {
		if s > final {
			return b, seg, fmt.Errorf("an answer has seq %d, the book ends at %d", s, final)
		}
	}
	if b.Seq != final {
		return b, seg, fmt.Errorf("the own book ends at seq %d, the engine at %d", b.Seq, final)
	}
	for _, f := range floats {
		if f.must && !f.used {
			return b, seg, fmt.Errorf("answered as done, and no event of it is there: %s", f.c)
		}
	}
	if len(seg.trades) != len(trades) {
		return b, seg, fmt.Errorf("the engine lists %d trades, the own book %d", len(trades), len(seg.trades))
	}
	return b, seg, nil
}

// settle resolves from base, and with other orders of the commands whose place
// is not told if the first does not fit.
func settle(base *Book, cmds []*Cmd, trades []Trade, final uint64, told map[uint64]uint64) (*Book, *segment, error) {
	b, seg, first := resolve(base.clone(), cmds, trades, final, told, nil)
	if first == nil {
		return b, seg, nil
	}
	began := time.Now()
	for i := range 60 {
		if time.Since(began) > 10*time.Second {
			break
		}
		b, seg, err := resolve(base.clone(), cmds, trades, final, told, rand.New(rand.NewPCG(uint64(i), 1)))
		if err == nil {
			return b, seg, nil
		}
	}
	return nil, seg, first
}
