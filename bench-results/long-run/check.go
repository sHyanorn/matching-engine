package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func (h *H) quiesce() {
	h.gate.Store(false)
	h.mu.Lock() // the generator is not in the middle of one
	h.mu.Unlock()
	h.pending.Wait()
	h.codMu.Lock() // no stream is breaking
	h.codMu.Unlock()
}

// each runs f for 0 to n-1, k at a time, and returns the first error.
func each(n, k int, f func(int) error) error {
	errs := make([]error, n)
	sem := make(chan struct{}, k)
	var wg sync.WaitGroup
	for i := range n {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			errs[i] = f(i)
			<-sem
			wg.Done()
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (h *H) wait(what string, d time.Duration, ok func() string) {
	t := time.Now()
	for {
		why := ok()
		if why == "" {
			return
		}
		if time.Since(t) > d {
			h.diff("%s: after %v: %s", what, d, why)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// check compares the engine with the own book. No request is under way.
func (h *H) check(why string) {
	h.hurry.Store(true)
	defer h.hurry.Store(false)
	began := time.Now()
	var books [nSym]bookJSON
	var feed [nSym][]Trade
	must2 := func(err error) {
		if err != nil {
			h.diff("check (%s): %v", why, err)
		}
	}
	must2(each(nSym, 8, func(s int) (err error) {
		if books[s], err = h.book(h.addr(), s); err != nil {
			return err
		}
		for last := uint64(len(h.th[s])); ; {
			l, err := h.trades(h.addr(), s, last)
			if err != nil {
				return err
			}
			for _, t := range l {
				if t.ID != last+1 {
					return fmt.Errorf("trade %d of %s is followed by %d", last, symName(s), t.ID)
				}
				last = t.ID
			}
			feed[s] = append(feed[s], l...)
			if len(l) < 1000 {
				return nil
			}
		}
	}))
	h.plant(&feed)

	// The own book.
	var next [nSym]*Book
	var segs [nSym]*segment
	var bySym [nSym][]*Cmd
	done := map[uint64]bool{}
	for _, c := range h.seg {
		if c.Kind == 'C' && c.Code == 200 {
			done[c.OID] = true
		}
	}
	h.wait("check ("+why+"): ends of the orders of accounts with cancel on disconnect", 60*time.Second, h.endsToldOf)
	h.wait("check ("+why+"): streams of trades", 120*time.Second, func() string {
		for _, p := range h.pubs {
			p.mu.Lock()
			for s := range nSym {
				if w := uint64(len(h.th[s]) + len(feed[s])); p.last[s] < w {
					defer p.mu.Unlock()
					return fmt.Sprintf("the %s client is at trade %d of %s, the list at %d", p.kind, p.last[s], symName(s), w)
				}
			}
			p.mu.Unlock()
		}
		return ""
	})
	time.Sleep(100 * time.Millisecond)
	for t, tries := time.Now(), 1; ; tries++ {
		var told [nSym]map[uint64]uint64
		for s := range nSym {
			told[s] = map[uint64]uint64{}
			for _, p := range h.pubs {
				p.mu.Lock()
				for _, x := range p.sums[s] {
					if y, ok := told[s][x.seq]; ok && y != x.sum {
						h.diff("two streams tell other levels of %s at seq %d", symName(s), x.seq)
					}
					told[s][x.seq] = x.sum
				}
				p.mu.Unlock()
			}
		}
		h.endMu.Lock()
		ends := append([]endEv(nil), h.ends...)
		h.endMu.Unlock()
		ended := map[uint64]bool{}
		bySym = [nSym][]*Cmd{}
		for _, e := range ends {
			if e.reason == "user_cancel" && !done[e.id] {
				ended[e.id] = true
				bySym[e.sym] = append(bySym[e.sym], &Cmd{Kind: 'D', Acct: e.acct, Sym: e.sym, OID: e.id, Sent: e.ts, Answered: e.ts})
			}
		}
		for _, c := range h.seg {
			if c.Kind == 'C' && c.Code != 200 && ended[c.OID] {
				continue // that stream's end says when
			}
			bySym[c.Sym] = append(bySym[c.Sym], c)
		}
		err := each(nSym, 4, func(s int) (err error) {
			next[s], segs[s], err = settle(h.st.Books[s], bySym[s], feed[s], books[s].Seq, told[s])
			if err != nil {
				return fmt.Errorf("%s from seq %d to %d: %w", symName(s), h.st.Books[s].Seq, books[s].Seq, err)
			}
			return nil
		})
		if err == nil {
			break
		}
		if tries >= 4 && time.Since(t) > 20*time.Second {
			h.diff("check (%s): %v", why, err)
		}
		time.Sleep(300 * time.Millisecond)
	}

	// The engine's book and every open order.
	var open [nAcct + 1][]OrderJSON
	must2(each(nAcct, 16, func(i int) (err error) {
		open[i+1], err = h.openOrders(h.addr(), i+1)
		return err
	}))
	for s := range nSym {
		if err := sameBook(next[s], &books[s]); err != nil {
			h.diff("check (%s): %s: %v", why, symName(s), err)
		}
	}
	if err := sameOrders(next[:], &open); err != nil {
		h.diff("check (%s): %v", why, err)
	}
	for _, a := range h.st.CodDead {
		for _, o := range open[a] {
			if o.TS < h.st.CodBound {
				h.diff("account %d asked for cancel on disconnect, and order %d from before the end of the engine is open", a, o.OrderID)
			}
		}
	}
	h.st.CodDead = nil

	// What the streams told.
	h.wait("check ("+why+"): streams of the accounts", 40*time.Second, func() string {
		for a := 1; a <= nAcct; a++ {
			o := h.own[a]
			o.mu.Lock()
			for s := range nSym {
				w, g := next[s].Acc[a], &o.rec[s]
				if w == nil {
					w = &AccSum{}
				}
				if g.N != w.N || g.Pos != w.Pos || g.Sum != w.Sum && !o.reset[s] {
					defer o.mu.Unlock()
					return fmt.Sprintf("account %d on %s was told of %d events, position %d, sum %x; the own book has %d, %d, %x", a, symName(s), g.N, g.Pos, g.Sum, w.N, w.Pos, w.Sum)
				}
				g.Sum, o.reset[s] = w.Sum, false
			}
			o.mu.Unlock()
		}
		return ""
	})
	h.wait("check ("+why+"): streams of trades", 120*time.Second, func() string {
		for _, p := range h.pubs {
			p.mu.Lock()
			for s := range nSym {
				if p.last[s] != next[s].Trades {
					defer p.mu.Unlock()
					return fmt.Sprintf("the %s client is at trade %d of %s, the own book at %d", p.kind, p.last[s], symName(s), next[s].Trades)
				}
			}
			p.mu.Unlock()
		}
		for s, o := range h.opers {
			o.mu.Lock()
			l := o.last
			o.mu.Unlock()
			if l != next[s].Trades {
				return fmt.Sprintf("the operator is at trade %d of %s, the own book at %d", l, symName(s), next[s].Trades)
			}
		}
		return ""
	})
	untold, levelsSeen := 0, 0
	for s := range nSym {
		base := uint64(len(h.th[s]))
		tr := segs[s].trades
		for _, p := range h.pubs {
			p.mu.Lock()
			if len(p.got[s]) != len(tr) {
				h.diff("the %s client got %d trades of %s since %d, the own book has %d", p.kind, len(p.got[s]), symName(s), base, len(tr))
			}
			for i, x := range p.got[s] {
				if x != tr[i].hash() {
					h.diff("the %s client was told of another trade %d of %s than the list has: %+v", p.kind, tr[i].ID, symName(s), tr[i])
				}
			}
			for _, x := range p.sums[s] {
				want, ok := segs[s].sum(x.seq)
				if x.seq == segs[s].base {
					want, ok = h.st.Books[s].LevelSum, true
				}
				if !ok {
					want, ok = h.old(s, x.seq)
				}
				if !ok && x.seq > segs[s].base {
					h.diff("the %s client was told of seq %d of %s, the engine is at %d", p.kind, x.seq, symName(s), books[s].Seq)
				}
				if ok && want != x.sum {
					h.diff("the %s client has other levels of %s at seq %d than the own book", p.kind, symName(s), x.seq)
				}
				levelsSeen++
			}
			p.got[s], p.sums[s] = nil, nil
			p.mu.Unlock()
		}
		o := h.opers[s]
		o.mu.Lock()
		for i, t := range o.got {
			if i >= len(tr) || t != tr[i] {
				h.diff("the operator was told of another trade of %s than the own book has: %+v", symName(s), t)
			}
		}
		o.got = nil
		o.mu.Unlock()
		for _, st := range segs[s].steps {
			if k, _ := st.c.class(); k != "known" {
				untold++
			}
		}
	}
	if h.backup != nil {
		h.checkBackup(segs)
		h.backup = nil
	}

	// Take it over.
	h.mu.Lock()
	for s := range nSym {
		buf := make([]byte, 0, len(segs[s].trades)*8)
		for i := range segs[s].trades {
			x := segs[s].trades[i].hash()
			h.th[s] = append(h.th[s], x)
			for j := range 8 {
				buf = append(buf, byte(x>>(8*j)))
			}
		}
		f, err := os.OpenFile(h.tradeFile(s), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		must(err)
		_, err = f.Write(buf)
		must(err)
		f.Close()
		h.st.Trades += uint64(len(segs[s].trades))
		h.prev[s] = append(h.prev[s], segs[s])
		if len(h.prev[s]) > 3 {
			h.prev[s] = h.prev[s][1:]
		}
		h.st.Books[s] = next[s]
		h.view[s] = nil
	}
	n := len(h.seg)
	for _, c := range h.seg {
		switch c.Kind {
		case 'N':
			h.st.Orders++
			if c.Stop != 0 {
				h.st.Stops++
			}
			if c.OID&0xffff != uint64(c.Sym) {
				h.diff("the ID does not hold the symbol: %s", c)
			}
			w, bit := c.OID>>16/64, uint64(1)<<(c.OID>>16%64)
			for uint64(len(h.st.IDs)) <= w {
				h.st.IDs = append(h.st.IDs, make([]uint64, 1024)...)
			}
			if h.st.IDs[w]&bit != 0 {
				h.diff("the order ID was given before: %s", c)
			}
			h.st.IDs[w] |= bit
			h.st.MaxID = max(h.st.MaxID, c.OID)
			if rand.IntN(20) == 0 {
				x := sample{c.Acct, c.Sym, c.body(), c.OID, c.Answered}
				if len(h.st.Samples) < 30000 {
					h.st.Samples = append(h.st.Samples, x)
				} else {
					h.st.Samples[rand.IntN(len(h.st.Samples))] = x
				}
			}
		case 'A':
			h.st.Amends++
		case 'C':
			h.st.Cancels++
		}
	}
	h.seg = nil
	h.byID = map[uint64]*vo{}
	nOpen := 0
	for s, b := range h.st.Books {
		for _, o := range b.Open {
			v := &vo{id: o.ID, acct: o.Acct, sym: s, side: o.Side, typ: o.Typ, tif: o.TIF, price: o.Price, stop: o.Stop, qty: o.Qty, amends: o.Amends}
			if o.Trig {
				v.stop = 0
			}
			h.view[s] = append(h.view[s], v)
			h.byID[o.ID] = v
			nOpen++
		}
	}
	h.endMu.Lock()
	h.ends = nil
	h.endMu.Unlock()
	for a := 1; a <= nAcct; a++ {
		h.own[a].mu.Lock()
		h.st.Own[a] = h.own[a].rec
		h.own[a].mu.Unlock()
	}
	h.st.Floats += uint64(untold)
	h.st.Checks++
	h.rotate()
	h.save()
	h.mu.Unlock()

	// What was answered long ago.
	h.again(h.addr(), 20, 0)
	h.positions()
	if why != "timer" && why != "restart" {
		must2(h.sweep(h.addr(), nil))
	}
	for s := range nSym {
		b, err := h.book(h.addr(), s)
		must2(err)
		if b.Seq != books[s].Seq {
			h.diff("%s moved from seq %d to %d although nobody sent an order", symName(s), books[s].Seq, b.Seq)
		}
	}
	h.stat("check", map[string]any{"why": why, "commands": n, "untold": untold, "open": nOpen, "levels_seen": levelsSeen, "took_s": time.Since(began).Seconds(), "trades": h.st.Trades})
	log.Printf("check (%s) ok: %d commands, %d at a place not told, %d open, %d books of streams, %.1f s", why, n, untold, nOpen, levelsSeen, time.Since(began).Seconds())
}

func (h *H) old(s int, seq uint64) (uint64, bool) {
	for _, g := range h.prev[s] {
		if x, ok := g.sum(seq); ok {
			return x, true
		}
	}
	return 0, false
}

func (h *H) plant(feed *[nSym][]Trade) {
	if h.fault == "" || h.fault == "log" || h.st.Checks == 0 || len(h.seg) < 1000 {
		return
	}
	switch h.fault {
	case "answer":
		for i := len(h.seg) / 2; i < len(h.seg); i++ {
			if c := h.seg[i]; c.Kind == 'N' && len(c.Evs) > 0 {
				log.Printf("planted: this answer is dropped: %s", c)
				h.seg = append(h.seg[:i:i], h.seg[i+1:]...)
				return
			}
		}
	case "trade":
		t := &feed[0][len(feed[0])/2]
		log.Printf("planted: the quantity of trade %d of SYM00 is 1 more", t.ID)
		t.Qty++
	case "stream":
		p := h.pubs[0]
		p.mu.Lock()
		p.got[1][len(p.got[1])/2]++
		p.mu.Unlock()
		log.Printf("planted: another trade on a stream")
	}
}

func sameBook(b *Book, e *bookJSON) error {
	if b.Seq != e.Seq {
		return fmt.Errorf("the engine is at seq %d, the own book at %d", e.Seq, b.Seq)
	}
	for side, got := range [][]levelJSON{e.Bids, e.Asks} {
		want := *b.levels(int8(side))
		if len(got) != min(len(want), 1000) {
			return fmt.Errorf("%d levels to %s, the own book has %d", len(got), sides[side], len(want))
		}
		for i, l := range got {
			if w := want[i]; l.Price != w.P || l.Qty != w.Qty || l.Orders != len(w.Q) {
				return fmt.Errorf("level %d to %s is %+v, the own book has %d: %d in %d", i, sides[side], l, w.P, w.Qty, len(w.Q))
			}
		}
	}
	return nil
}

// sameOrders compares all open orders with the lists of all accounts.
func sameOrders(books []*Book, lists *[nAcct + 1][]OrderJSON) error {
	n, want := 0, 0
	for a := 1; a <= nAcct; a++ {
		var last [nSym]uint64
		for i := range lists[a] {
			o := &lists[a][i]
			s := symIndex(o.Symbol)
			w := books[s].Open[o.OrderID]
			if w == nil {
				return fmt.Errorf("account %d has the open order %+v, the own book has not", a, *o)
			}
			status := "open"
			if w.Stop != 0 && !w.Trig {
				status = "parked"
			}
			if w.Acct != a || o.Side != sides[w.Side] || o.TIF != w.TIF || (o.Type == "market") != (w.Typ == 'M') || o.Price != w.Price || o.Stop != w.Stop || o.Qty != w.Qty ||
				o.Filled != w.Filled || o.Remaining != w.rem() || o.Amends != w.Amends || o.ClientID != w.CID || o.Triggered != w.Trig || o.Status != status || o.Reason != "" {
				return fmt.Errorf("open order %+v differs from the own book's %+v", *o, *w)
			}
			if w.Rest <= last[s] {
				return fmt.Errorf("the list of account %d has order %d at the wrong place", a, o.OrderID)
			}
			last[s] = w.Rest
			n++
		}
	}
	for _, b := range books {
		want += len(b.Open)
	}
	if n != want {
		have := map[uint64]bool{}
		for a := range lists {
			for _, o := range lists[a] {
				have[o.OrderID] = true
			}
		}
		var gone []string
		for _, b := range books {
			for _, o := range b.Open {
				if !have[o.ID] {
					gone = append(gone, fmt.Sprintf("%+v", *o))
				}
			}
		}
		return fmt.Errorf("the lists have %d open orders, the own book %d: %.2000s", n, want, strings.Join(gone, "\n"))
	}
	return nil
}

// again sends orders that were answered before once more: none may be placed.
func (h *H) again(addr string, n int, before int64) {
	if len(h.st.Samples) == 0 {
		return
	}
	oldest := time.Now().UnixNano() - 110*60*1e9
	if h.active() < 10*3600 && before == 0 {
		oldest = time.Now().UnixNano() - 23*hourNs
	}
	for range n {
		x := h.st.Samples[rand.IntN(len(h.st.Samples))]
		if x.At < oldest || before != 0 && x.At > before {
			continue
		}
		c := &Cmd{Kind: 'N'}
		r := c.request(ctx10(), addr, h.keys[x.Acct])
		r.Body, r.ContentLength = body(x.Body)
		r.GetBody = nil
		code, b, err := h.do(r, func() {})
		if err != nil {
			h.diff("sending an old order again: %v", err)
		}
		c.answer(code, b, 0)
		if !(code == 200 && c.OID == x.OID && len(c.Evs) == 0) && !(code == 409 && c.Err == "order_finished" && c.ErrOID == x.OID) {
			h.diff("order %d was sent again and got %d %s: %s", x.OID, code, b, x.Body)
		}
		h.st.Resent++
	}
}

// positions asks for some accounts' positions as one that follows does.
func (h *H) positions() {
	for range 10 {
		a := 1 + rand.IntN(nAcct)
		c, err := h.dial(h.keys[a])
		if err != nil {
			h.diff("positions: %v", err)
		}
		c.Write(ctx10(), 1, []byte(`{"op":"subscribe","channels":["orders"]}`))
		_, data, err := c.Read(ctx10())
		c.CloseNow()
		var m streamMsg
		if err != nil || json.Unmarshal(data, &m) != nil || m.Type != "subscribed" {
			h.diff("positions of account %d: %v %s", a, err, data)
		}
		for s, b := range h.st.Books {
			w := int64(0)
			if x := b.Acc[a]; x != nil {
				w = x.Pos
			}
			if m.Positions[symName(s)] != w {
				h.diff("account %d is told position %d on %s, the own book has %d", a, m.Positions[symName(s)], symName(s), w)
			}
		}
	}
}

// sweep reads every trade that the engine at addr holds and compares it. last
// has the last trade of each symbol there, nil for the own book's.
func (h *H) sweep(addr string, last []uint64) error {
	return each(nSym, 6, func(s int) error {
		end := uint64(len(h.th[s]))
		if last != nil {
			end = last[s]
		}
		at := uint64(0)
		if end > 100000 {
			at = end - 100000
		}
		for at < end {
			l, err := h.trades(addr, s, at)
			if err != nil {
				return err
			}
			if len(l) == 0 {
				return fmt.Errorf("no trade after %d of %s, the last is %d", at, symName(s), end)
			}
			for _, t := range l {
				if t.ID != at+1 || at >= uint64(len(h.th[s])) || t.hash() != h.th[s][at] {
					return fmt.Errorf("trade %+v of %s is not the one that was listed before", t, symName(s))
				}
				at = t.ID
			}
		}
		return nil
	})
}

// dump is what an engine started from a backup shows.
type dump struct {
	t0    int64
	cod   []int
	books [nSym]bookJSON
	last  [nSym]uint64
	open  [nAcct + 1][]OrderJSON
	trs   [nSym]map[uint64]uint64
}

// doBackup makes a backup under load, starts an engine from a copy of it and
// keeps what it shows for the next check.
func (h *H) doBackup() {
	began := time.Now()
	b, r := filepath.Join(h.dir, "backup"), filepath.Join(h.dir, "restored")
	for _, d := range []string{b, b + ".partial", r} { // the soak's own, of the last hour
		must(os.RemoveAll(d))
	}
	d := &dump{}
	h.codMu.Lock()
	for a := 1; a <= nCod; a++ {
		if h.codLive[a].Load() {
			d.cod = append(d.cod, a)
		}
	}
	d.t0 = time.Now().UnixNano()
	out, err := exec.Command(h.bin, "backup", "-data="+filepath.Join(h.dir, "data"), b).CombinedOutput()
	h.codMu.Unlock()
	if err != nil {
		h.diff("backup: %v: %s", err, out)
	}
	took := time.Since(began).Seconds()
	must(os.Mkdir(r, 0o755))
	if o, err := exec.Command("cp", "-a", b+"/.", r).CombinedOutput(); err != nil {
		log.Fatalf("cp: %v %s", err, o)
	}
	port := h.port + 2
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	p := h.command(r, port, h.flags(h.active()), "restored.log")
	t := time.Now()
	must(p.Start())
	for !healthy(addr) {
		time.Sleep(5 * time.Millisecond)
		if time.Since(t) > 3*time.Minute {
			p.Process.Kill()
			h.diff("the engine on the restored backup is not ready after three minutes")
		}
	}
	ready := time.Since(t).Seconds()
	fail := func(f string, a ...any) { p.Process.Kill(); h.diff("restored backup: "+f, a...) }
	err = each(nSym, 4, func(s int) (err error) {
		if d.books[s], err = h.book(addr, s); err != nil {
			return err
		}
		code, body, err := h.get(fmt.Sprintf("http://%s/v1/trades/%s?limit=1", addr, symName(s)), "", 10*time.Second)
		var x struct {
			Last uint64 `json:"last_trade_id"`
		}
		if err != nil || code != 200 || json.Unmarshal(body, &x) != nil {
			return fmt.Errorf("trades: %d %s %v", code, body, err)
		}
		d.last[s] = x.Last
		d.trs[s] = map[uint64]uint64{}
		for at := uint64(max(0, int64(x.Last)-100000)); at < x.Last; {
			l, err := h.trades(addr, s, at)
			if err != nil || len(l) == 0 {
				return fmt.Errorf("trades after %d: %v", at, err)
			}
			for _, t := range l {
				d.trs[s][t.ID] = t.hash()
				at = t.ID
			}
		}
		return nil
	})
	if err == nil {
		err = each(nAcct, 8, func(i int) (err error) { d.open[i+1], err = h.openOrders(addr, i+1); return err })
	}
	if err != nil {
		fail("%v", err)
	}
	h.again(addr, 30, d.t0)
	c := &Cmd{Kind: 'N', Acct: 200, Sym: 3, Typ: 'L', TIF: "post_only", Price: 1, Qty: 1, CID: "after-restore"}
	code, body, err := h.do(c.request(ctx10(), addr, h.keys[200]), func() {})
	if c.answer(code, body, 0); err != nil || code != 200 || c.OID>>16 <= h.st.MaxID>>16+(1<<31) {
		fail("a new order got %d %s %v, the highest ID before was %d", code, body, err, h.st.MaxID)
	}
	p.Process.Signal(syscall.SIGTERM)
	if err := p.Wait(); err != nil {
		h.diff("restored backup: ended with %v", err)
	}
	h.backup = d
	h.st.Backups++
	h.stat("backup", map[string]any{"backup_s": took, "ready_s": ready, "all_s": time.Since(began).Seconds(), "says": strings.TrimSpace(string(out))})
	must(os.RemoveAll(r))
}

// checkBackup finds the moment at which each symbol was saved, and compares
// the restored engine with the own book of that moment.
func (h *H) checkBackup(segs [nSym]*segment) {
	d := h.backup
	var at [nSym]*Book
	for s := range nSym {
		var least uint64
		for _, st := range segs[s].steps {
			if st.c.Answered < d.t0 && st.c.Kind != 'D' {
				least = st.end
			}
		}
		b := h.st.Books[s].clone()
		var last error = fmt.Errorf("no such moment")
		fits := func() bool {
			if b.Seq < least || b.Trades != d.last[s] {
				return false
			}
			w := b.clone()
			for _, a := range d.cod {
				for _, o := range b.Open {
					if o.Acct == a {
						w.apply(&Cmd{Kind: 'D', Acct: a, OID: o.ID})
					}
				}
			}
			if w.Seq != d.books[s].Seq {
				return false
			}
			if last = sameBook(w, &d.books[s]); last != nil {
				return false
			}
			at[s] = w
			return true
		}
		ok := fits()
		for i := 0; !ok && i < len(segs[s].steps); i++ {
			b.apply(segs[s].steps[i].c)
			ok = fits()
		}
		if !ok {
			h.diff("the restored backup of %s, at seq %d and trade %d, is no state of the own book from seq %d on: %v", symName(s), d.books[s].Seq, d.last[s], least, last)
		}
		for id, x := range d.trs[s] {
			base := uint64(len(h.th[s]))
			if id <= base && h.th[s][id-1] != x || id > base && segs[s].trades[id-base-1].hash() != x {
				h.diff("trade %d of %s is another in the restored backup", id, symName(s))
			}
		}
	}
	if err := sameOrders(at[:], &d.open); err != nil {
		h.diff("the restored backup: %v", err)
	}
	log.Printf("the restored backup is right")
}

// endsToldOf says which order of an account with cancel on disconnect is gone
// from the engine's list while the account's stream has not told its end yet.
func (h *H) endsToldOf() string {
	told := map[uint64]bool{}
	h.endMu.Lock()
	for _, e := range h.ends {
		told[e.id] = true
	}
	h.endMu.Unlock()
	for a := 1; a <= nCod; a++ {
		l, err := h.openOrders(h.addr(), a)
		if err != nil {
			return err.Error()
		}
		for i := range l {
			told[l[i].OrderID] = true
		}
	}
	for _, b := range h.st.Books {
		for id, o := range b.Open {
			if o.Acct <= nCod && !told[id] {
				return fmt.Sprintf("order %d of account %d", id, o.Acct)
			}
		}
	}
	for _, c := range h.seg {
		if c.Kind == 'N' && c.Acct <= nCod && !told[c.OID] {
			return c.String()
		}
	}
	return ""
}
