package main

// The clients: requests over HTTP, and the streams over WebSocket.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// --- orders

func (h *H) generate() {
	t := time.NewTicker(time.Duration(float64(time.Second) / h.rate))
	lastMid := time.Now()
	for range t.C {
		if !h.gate.Load() {
			continue
		}
		if len(h.ops) > 48 {
			atomic.AddUint64(&h.st.Skipped, 1)
			continue
		}
		h.mu.Lock()
		if !h.gate.Load() { // closed meanwhile
			h.mu.Unlock()
			continue
		}
		if time.Since(lastMid) > time.Second {
			lastMid = time.Now()
			for i := range nSym {
				h.st.Mid[i] = min(40000, max(2000, h.st.Mid[i]+rand.NormFloat64()*3))
			}
		}
		if c := h.pick(); c != nil {
			h.st.N++
			c.N = h.st.N
			if c.Kind == 'N' {
				c.CID = fmt.Sprintf("s%s-%012d", h.ver[1:], c.N)
			}
			c.Sent = time.Now().UnixNano()
			h.seg = append(h.seg, c)
			h.journal(jrec{C: c})
			h.pending.Add(1)
			h.inAcct[c.Acct].Add(1)
			h.ops <- c
		}
		h.mu.Unlock()
	}
}

// pick makes the next request, with h.mu.
func (h *H) pick() *Cmd {
	s := min(nSym-1, int(rand.ExpFloat64()*4)) // the first symbols are busier
	if rand.IntN(4) == 0 {
		s = rand.IntN(nSym)
	}
	mid := int64(h.st.Mid[s])
	v := h.view[s]
	r := rand.Float64()
	if len(v) > 400 {
		r = 0.1
	}
	if r < 0.22 && len(v) > 0 { // 12% cancel, 10% amend
		for range 5 {
			o := v[rand.IntN(len(v))]
			if o.busy || h.paused[o.acct].Load() {
				continue
			}
			o.busy = true
			c := &Cmd{Acct: o.acct, Sym: s, OID: o.id, Side: o.side}
			if r < 0.12 {
				c.Kind = 'C'
				return c
			}
			c.Kind, c.Amend, c.Price, c.Stop, c.Qty = 'A', o.amends+1, o.price, o.stop, o.qty
			switch x := rand.IntN(10); {
			case x < 3 && o.qty > 1:
				c.Qty = 1 + rand.Int64N(o.qty-1)
			case x < 5:
				c.Qty += 1 + rand.Int64N(50)
			case x < 9 && o.price > 0:
				c.Price = max(1, mid+int64(rand.IntN(25)-12))
				if c.Price == o.price {
					c.Price++
				}
			default:
				c.Qty += 1 + rand.Int64N(50)
				if o.stop != 0 {
					c.Stop = max(1, o.stop+int64(rand.IntN(21)-10))
				} else if h.stops && rand.IntN(4) == 0 {
					c.Stop = mid // does not fit an order in the book
				}
			}
			return c
		}
	}
	a := 1 + rand.IntN(nAcct)
	if rand.IntN(5) == 0 {
		a = 1 + rand.IntN(10)
	}
	if h.paused[a].Load() {
		a = 20 + rand.IntN(nAcct-20)
	}
	c := &Cmd{Kind: 'N', Acct: a, Sym: s, Side: int8(rand.IntN(2)), Typ: 'L', TIF: "gtc", Qty: 1 + rand.Int64N(100)}
	if rand.IntN(20) == 0 {
		c.Qty *= 15
	}
	sgn := int64(1 - 2*int64(c.Side))
	d := int64(rand.ExpFloat64()*14) - 2 // ticks behind the middle
	switch x := rand.Float64(); {
	case x < 0.10:
		c.Typ, c.TIF = 'M', "ioc"
	case x < 0.12:
		c.Typ, c.TIF = 'M', "fok"
	case x < 0.18:
		c.TIF, d = "ioc", -int64(rand.IntN(4))
	case x < 0.22:
		c.TIF, d = "fok", -int64(rand.IntN(6))
	case x < 0.34:
		c.TIF = "post_only"
	case x < 0.44 && h.stops:
		c.Stop = max(1, mid+sgn*int64(rand.IntN(16)-1))
		if rand.IntN(2) == 0 {
			c.Typ, c.TIF = 'M', "ioc"
		} else {
			d = -sgn*(c.Stop-mid) - int64(rand.IntN(4))
		}
	}
	if c.Typ == 'L' {
		c.Price = max(1, mid-sgn*d)
	}
	return c
}

func (c *Cmd) body() []byte {
	m := map[string]any{}
	if c.Kind == 'N' {
		m["symbol"], m["side"], m["tif"], m["client_id"] = symName(c.Sym), sides[c.Side], c.TIF, c.CID
		m["type"] = map[byte]string{'L': "limit", 'M': "market"}[c.Typ]
	} else {
		m["amend"] = c.Amend
	}
	m["qty"] = c.Qty
	if c.Price != 0 {
		m["price"] = c.Price
	}
	if c.Stop != 0 {
		m["stop_price"] = c.Stop
	}
	b, _ := json.Marshal(m)
	return b
}

func (c *Cmd) request(ctx context.Context, addr, key string) *http.Request {
	method, path, body := "POST", "/v1/orders", c.body()
	if c.Kind == 'A' {
		method, path = "PATCH", "/v1/orders/"+strconv.FormatUint(c.OID, 10)
	} else if c.Kind == 'C' {
		method, path, body = "DELETE", "/v1/orders/"+strconv.FormatUint(c.OID, 10), nil
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, bytes.NewReader(body))
	must(err)
	r.Header.Set("Authorization", "Bearer "+key)
	return r
}

type reply struct {
	Order  *OrderJSON `json:"order"`
	Events []Ev       `json:"events"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		OrderID uint64 `json:"order_id"`
		Oldest  uint64 `json:"oldest_trade_id"`
	} `json:"error"`
}

// answer takes the answer to c.
func (c *Cmd) answer(code int, body []byte, at int64) {
	var r reply
	if err := json.Unmarshal(body, &r); err != nil {
		c.Code, c.Err, c.Msg = code, "not json", string(body)
		return
	}
	c.Code, c.Order, c.Evs, c.Answered = code, r.Order, r.Events, at
	if r.Error != nil {
		c.Err, c.Msg, c.ErrOID = r.Error.Code, r.Error.Message, r.Error.OrderID
	}
	if c.Kind == 'N' && r.Order != nil {
		c.OID = r.Order.OrderID
	}
}

// do sends one request, and gives up waiting after d.
func (h *H) do(r *http.Request, cancel context.CancelFunc) (int, []byte, error) {
	defer cancel()
	p, err := h.hc.Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer p.Body.Close()
	b, err := io.ReadAll(p.Body)
	return p.StatusCode, b, err
}

func (h *H) worker() {
	for c := range h.ops {
		first := time.Now()
		for {
			d := 10 * time.Second
			if c.Tries == 0 && rand.IntN(150) == 0 { // the client loses patience or its connection
				d = time.Duration(rand.Int64N(int64(1500 * time.Microsecond)))
				atomic.AddUint64(&h.st.Aborts, 1)
			}
			c.Tries++
			ctx, cancel := context.WithTimeout(context.Background(), d)
			t := time.Now()
			code, body, err := h.do(c.request(ctx, h.addr(), h.keys[c.Acct]), cancel)
			if err == nil && code != 503 && !(code == 500 && !h.up.Load()) {
				now := time.Now()
				if c.Tries == 1 {
					h.latency(float64(now.Sub(t).Microseconds()) / 1000)
				}
				c.answer(code, body, now.UnixNano())
				h.took(c, body)
				break
			}
			if time.Since(first) > 6*time.Minute {
				h.diff("no answer in six minutes, the last was %d %s %v: %s", code, body, err, c)
			}
			atomic.AddUint64(&h.st.Retries, 1)
			time.Sleep(time.Duration(5+rand.IntN(30)) * time.Millisecond)
		}
		h.inAcct[c.Acct].Add(-1)
		h.pending.Done()
	}
}

// took brings the client's view up to date with an answer.
func (h *H) took(c *Cmd, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.journal(jrec{N: c.N, T: c.Tries, S: c.Code, A: c.Answered, B: string(body)})
	if c.Kind == 'N' {
		if c.Order == nil || c.Order.Status != "open" && c.Order.Status != "parked" {
			return
		}
		if o := h.byID[c.OID]; o == nil {
			o = &vo{id: c.OID, acct: c.Acct, sym: c.Sym, side: c.Side, typ: c.Typ, tif: c.TIF, price: c.Price, stop: c.Stop, qty: c.Qty}
			h.byID[c.OID] = o
			h.view[c.Sym] = append(h.view[c.Sym], o)
		}
		return
	}
	o := h.byID[c.OID]
	if o == nil {
		return
	}
	o.busy = false
	switch {
	case c.Err == "order_finished" || c.Order != nil && c.Order.Status != "open" && c.Order.Status != "parked":
		h.forget(o)
	case c.Kind == 'A' && c.Code == 200:
		o.amends, o.price, o.qty = c.Amend, c.Price, c.Qty
		if c.Stop != 0 {
			o.stop = c.Stop
		}
	case c.Kind == 'A' && isRefusal(c.Err):
		o.amends = c.Amend
		if c.Err == "amend_mismatch" && o.stop != 0 && c.Stop != 0 {
			o.stop = 0 // triggered
		}
	}
}

func (h *H) forget(o *vo) { // with h.mu
	o.gone = true
	delete(h.byID, o.id)
	if i := slices.Index(h.view[o.sym], o); i >= 0 {
		v := h.view[o.sym]
		v[i] = v[len(v)-1]
		h.view[o.sym] = v[:len(v)-1]
	}
}

// --- streams

func (h *H) dial(key string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	o := &websocket.DialOptions{}
	if key != "" {
		o.HTTPHeader = http.Header{"Authorization": {"Bearer " + key}}
	}
	c, _, err := websocket.Dial(ctx, "ws://"+h.addr()+"/v1/stream", o)
	if err == nil {
		c.SetReadLimit(64 << 20)
	}
	return c, err
}

type streamMsg struct {
	Type      string            `json:"type"`
	Channel   string            `json:"channel"`
	Symbol    string            `json:"symbol"`
	Seq       uint64            `json:"seq"`
	BookSeq   uint64            `json:"book_seq"`
	LastTrade uint64            `json:"last_trade_id"`
	Place     string            `json:"place"`
	Position  *int64            `json:"position"`
	After     map[string]string `json:"after"`
	Positions map[string]int64  `json:"positions"`
	Reason    string            `json:"reason"`
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Cod       bool              `json:"cancel_on_disconnect"`
	Bids      []levelJSON       `json:"bids"`
	Asks      []levelJSON       `json:"asks"`
	Changes   []levelJSON       `json:"changes"`
	Events    []struct {
		Type    string     `json:"type"`
		TradeID uint64     `json:"trade_id"`
		OrderID uint64     `json:"order_id"`
		Order   *OrderJSON `json:"order"`
		TS      int64      `json:"ts"`
		Side    string     `json:"side"`
		Price   int64      `json:"price"`
		Qty     int64      `json:"qty"`
		Filled  int64      `json:"filled_qty"`
		Maker   bool       `json:"maker"`
	} `json:"events"`
	Trade // of a trade
}

type levelJSON struct {
	Side   string `json:"side"`
	Price  int64  `json:"price"`
	Qty    int64  `json:"qty"`
	Orders int    `json:"orders"`
}

func (h *H) startStreams() {
	for a := 1; a <= nAcct; a++ {
		c := &ownClient{h: h, acct: a, rec: h.st.Own[a]}
		h.own[a] = c
		go c.run()
	}
	for a := 1; a <= nCod; a++ {
		go h.codClient(a)
	}
	for _, kind := range []string{"steady", "slow", "flap"} {
		p := &pubClient{h: h, kind: kind}
		for s := range nSym {
			p.last[s] = uint64(len(h.th[s]))
		}
		h.pubs = append(h.pubs, p)
		go p.run()
	}
	for s := range nSym {
		h.opers[s] = &operClient{h: h, sym: s, last: uint64(len(h.th[s]))}
		go h.opers[s].run()
	}
}

// ownClient keeps a record of every event of an account: it comes back with
// its last place.
type ownClient struct {
	h     *H
	acct  int
	mu    sync.Mutex
	rec   [nSym]ownRec
	reset [nSym]bool
}

func (o *ownClient) run() {
	for {
		c, err := o.h.dial(o.h.keys[o.acct])
		if err != nil {
			time.Sleep(time.Duration(50+rand.IntN(200)) * time.Millisecond)
			continue
		}
		o.follow(c)
		c.CloseNow()
		time.Sleep(time.Duration(rand.IntN(100)) * time.Millisecond)
	}
}

func (o *ownClient) follow(c *websocket.Conn) {
	h := o.h
	after := map[string]string{}
	o.mu.Lock()
	for s := range nSym {
		if o.rec[s].Place != "" {
			after[symName(s)] = o.rec[s].Place
		}
	}
	o.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"op": "subscribe", "channels": []string{"orders"}, "after": after})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if o.acct >= flapA {
		t := time.AfterFunc(time.Duration(200+rand.IntN(12000))*time.Millisecond, func() {
			if !h.hurry.Load() {
				atomic.AddUint64(&h.st.Flaps, 1)
				cancel()
			}
		})
		defer t.Stop()
	}
	if c.Write(ctx, websocket.MessageText, b) != nil {
		return
	}
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
				atomic.AddUint64(&h.st.SlowDrops, 1)
			}
			return
		}
		var m streamMsg
		if err := json.Unmarshal(data, &m); err != nil {
			h.diff("stream orders: %v: %s", err, data)
		}
		switch m.Type {
		case "events":
			o.events(&m, data)
		case "reset":
			atomic.AddUint64(&h.st.Resets, 1)
			log.Printf("account %d: reset %s", o.acct, data)
			if o.acct < slowA {
				h.diff("account %d was told of a reset although it kept up: %s", o.acct, data)
			}
			s := symIndex(m.Symbol)
			o.mu.Lock()
			o.reset[s], o.rec[s].Place = true, m.Place
			o.rec[s].N = placeNo(m.Place)
			if m.Position != nil {
				o.rec[s].Pos = *m.Position
			}
			o.mu.Unlock()
		case "subscribed", "subscribing":
		case "error":
			h.diff("stream orders of account %d: %s", o.acct, data)
		}
		if o.acct >= slowA && o.acct < flapA && !h.hurry.Load() {
			d := rand.IntN(300)
			if rand.IntN(200) == 0 {
				d = 14000
			}
			for t := time.Now(); time.Since(t) < time.Duration(d)*time.Millisecond && !h.hurry.Load(); {
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}

func placeNo(p string) uint64 {
	n, _ := strconv.ParseUint(strings.SplitN(p, ":", 2)[0], 10, 64)
	return n
}

func (o *ownClient) events(m *streamMsg, data []byte) {
	s := symIndex(m.Symbol)
	o.mu.Lock()
	defer o.mu.Unlock()
	r := &o.rec[s]
	if n := placeNo(m.Place); n != r.N+uint64(len(m.Events)) {
		o.h.diff("stream orders of account %d on %s: after event %d came %d events that end at %d: %s", o.acct, m.Symbol, r.N, len(m.Events), n, data)
	}
	for _, e := range m.Events {
		r.N++
		id := e.OrderID
		switch e.Type {
		case "fill":
			r.Sum += fillHash(e.TradeID, id, e.Side, e.Price, e.Qty, e.Filled, e.Maker)
			if e.Side == "buy" {
				r.Pos += e.Qty
			} else {
				r.Pos -= e.Qty
			}
		case "triggered":
			r.Sum += trigHash(id)
		case "order":
			id = e.Order.OrderID
			r.Sum += endHash(id, e.Order.Status, e.Order.Reason, e.Order.Filled, e.Order.Qty, e.Order.Price)
			if o.acct <= nCod {
				o.h.endMu.Lock()
				o.h.ends = append(o.h.ends, endEv{o.acct, s, id, e.TS, e.Order.Reason})
				o.h.endMu.Unlock()
			}
			go func() {
				o.h.mu.Lock()
				if v := o.h.byID[id]; v != nil && !v.busy {
					o.h.forget(v)
				}
				o.h.mu.Unlock()
			}()
		default:
			o.h.diff("stream orders: unknown event: %s", data)
		}
	}
	if m.Position == nil || *m.Position != r.Pos {
		o.h.diff("stream orders of account %d on %s: the position is not the sum of the fills %d: %s", o.acct, m.Symbol, r.Pos, data)
	}
	r.Place = m.Place
}

// codClient asks for cancel on disconnect, and breaks the stream now and then.
func (h *H) codClient(a int) {
	for {
		c, err := h.dial(h.keys[a])
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		c.Write(context.Background(), websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"],"cancel_on_disconnect":true}`))
		broke := make(chan struct{})
		go func() {
			defer close(broke)
			for {
				_, data, err := c.Read(context.Background())
				if err != nil {
					h.codLive[a].Store(false)
					return
				}
				var m streamMsg
				json.Unmarshal(data, &m)
				if m.Type == "subscribed" {
					if !m.Cod {
						h.diff("cancel on disconnect is not confirmed: %s", data)
					}
					h.codLive[a].Store(true)
				}
			}
		}()
		select {
		case <-broke:
			c.CloseNow()
			continue
		case <-time.After(time.Duration(float64(60+rand.IntN(400)) * h.codScale * float64(time.Second))):
		}
		free := false
		for !free {
			h.codMu.RLock()
			if h.up.Load() && h.gate.Load() && h.codLive[a].Load() {
				free = true
				break
			}
			h.codMu.RUnlock()
			select {
			case <-broke:
			case <-time.After(50 * time.Millisecond):
				continue
			}
			break
		}
		if !free {
			c.CloseNow()
			continue
		}
		h.mu.Lock()
		h.paused[a].Store(true)
		h.mu.Unlock()
		for h.inAcct[a].Load() > 0 {
			time.Sleep(time.Millisecond)
		}
		h.codLive[a].Store(false)
		c.CloseNow()
		<-broke
		h.codLive[a].Store(false)
		for t := time.Now(); ; time.Sleep(20 * time.Millisecond) {
			l, err := h.openOrders(h.addr(), a)
			if err == nil && len(l) == 0 {
				break
			}
			if time.Since(t) > 20*time.Second {
				h.diff("account %d broke its stream 20 s ago and has %d open orders (%v)", a, len(l), err)
			}
		}
		atomic.AddUint64(&h.st.CodBreaks, 1)
		h.paused[a].Store(false)
		h.codMu.RUnlock()
	}
}

// pubClient follows the trades and books of all symbols.
type pubClient struct {
	h    *H
	kind string
	mu   sync.Mutex
	last [nSym]uint64
	got  [nSym][]uint64 // hashes of the trades up to last, since the last check
	sums [nSym][]seqSum
}

type seqSum struct{ seq, sum uint64 }

func (p *pubClient) run() {
	for {
		c, err := p.h.dial("")
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		p.follow(c)
		c.CloseNow()
		time.Sleep(time.Duration(rand.IntN(200)) * time.Millisecond)
	}
}

func (p *pubClient) follow(c *websocket.Conn) {
	h := p.h
	var ch []string
	for s := range nSym {
		ch = append(ch, "trades:"+symName(s), "book:"+symName(s))
	}
	b, _ := json.Marshal(map[string]any{"op": "subscribe", "channels": ch})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if p.kind == "flap" {
		t := time.AfterFunc(time.Duration(100+rand.IntN(15000))*time.Millisecond, func() {
			if !h.hurry.Load() {
				atomic.AddUint64(&h.st.Flaps, 1)
				cancel()
			}
		})
		defer t.Stop()
	}
	if c.Write(ctx, websocket.MessageText, b) != nil {
		return
	}
	seqs := map[string]uint64{}
	var books [nSym]map[[2]int64]levelJSON
	var sum [nSym]uint64
	set := func(s int, side int8, l levelJSON) {
		k := [2]int64{int64(side), l.Price}
		o := books[s][k]
		sum[s] -= levelHash(side, o.Price, o.Qty, o.Orders)
		if l.Qty == 0 {
			if l.Orders != 0 {
				h.diff("level with orders and no quantity %+v", l)
			}
			delete(books[s], k)
			return
		}
		books[s][k] = l
		sum[s] += levelHash(side, l.Price, l.Qty, l.Orders)
	}
	for n := 0; ; n++ {
		_, data, err := c.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
				atomic.AddUint64(&h.st.SlowDrops, 1)
			}
			return
		}
		var m streamMsg
		if err := json.Unmarshal(data, &m); err != nil {
			h.diff("stream: %v: %s", err, data)
		}
		kind, name, _ := strings.Cut(m.Channel, ":")
		s := symIndex(name)
		if m.Type == "error" {
			h.diff("stream: %s", data)
		}
		if m.Type == "trade" || m.Type == "book_snapshot" || m.Type == "book_delta" {
			seqs[m.Channel]++
			if m.Seq != seqs[m.Channel] {
				h.diff("stream %s: seq %d after %d", m.Channel, m.Seq, seqs[m.Channel]-1)
			}
		}
		switch m.Type {
		case "subscribed":
			if kind == "trades" && !p.catchUp(s, m.LastTrade) {
				return
			}
		case "trade":
			t := m.Trade
			t.Seq = m.BookSeq
			p.take(s, &t)
		case "book_snapshot":
			books[s], sum[s] = map[[2]int64]levelJSON{}, 0
			for _, l := range m.Bids {
				set(s, 0, l)
			}
			for _, l := range m.Asks {
				set(s, 1, l)
			}
			p.note(s, m.BookSeq, sum[s])
		case "book_delta":
			for _, l := range m.Changes {
				side := int8(0)
				if l.Side == "sell" {
					side = 1
				}
				set(s, side, l)
			}
			p.note(s, m.BookSeq, sum[s])
		}
		if p.kind == "slow" && !h.hurry.Load() {
			d := 0
			if n%50 == 0 {
				d = rand.IntN(400)
			}
			if rand.IntN(30000) == 0 {
				d = 90000
			}
			for t := time.Now(); time.Since(t) < time.Duration(d)*time.Millisecond && !h.hurry.Load(); {
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}

func (p *pubClient) note(s int, seq, sum uint64) {
	p.mu.Lock()
	p.sums[s] = append(p.sums[s], seqSum{seq, sum})
	p.mu.Unlock()
}

func (p *pubClient) take(s int, t *Trade) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t.ID <= p.last[s] {
		return
	}
	if t.ID != p.last[s]+1 {
		p.h.diff("%s client: trade %d of %s came after %d", p.kind, t.ID, symName(s), p.last[s])
	}
	p.last[s] = t.ID
	p.got[s] = append(p.got[s], t.hash())
}

// catchUp asks for the trades that a break has missed, as docs/API.md says.
func (p *pubClient) catchUp(s int, upTo uint64) bool {
	for asked := false; ; asked = true {
		p.mu.Lock()
		last := p.last[s]
		p.mu.Unlock()
		if last >= upTo {
			if last > upTo && !asked { // an answer can have newer ones than the moment of subscribed
				p.h.diff("%s client: has trade %d of %s, the engine is at %d", p.kind, last, symName(s), upTo)
			}
			return true
		}
		l, err := p.h.trades(p.h.addr(), s, last)
		if err != nil {
			return false
		}
		for i := range l {
			p.take(s, &l[i])
		}
	}
}

type operTrade struct{ id, hash uint64 }

// operClient is the operator's loop for one symbol.
type operClient struct {
	h    *H
	sym  int
	mu   sync.Mutex
	last uint64
	got  []Trade
}

func (o *operClient) run() {
	for {
		o.mu.Lock()
		last := o.last
		o.mu.Unlock()
		var r struct {
			Trades []Trade `json:"trades"`
		}
		code, body, err := o.h.get(fmt.Sprintf("http://%s/v1/operator/trades/%s?after=%d&wait=30&limit=1000", o.h.opAddr(), symName(o.sym), last), o.h.opKey, 45*time.Second)
		if err != nil || code == 503 {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if code != 200 || json.Unmarshal(body, &r) != nil {
			if !o.h.up.Load() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			o.h.diff("operator's trades of %s after %d: %d %s", symName(o.sym), last, code, body)
		}
		o.mu.Lock()
		for _, t := range r.Trades {
			if t.ID != o.last+1 {
				o.h.diff("operator's trades of %s: %d after %d", symName(o.sym), t.ID, o.last)
			}
			o.last = t.ID
			o.got = append(o.got, t)
		}
		o.mu.Unlock()
	}
}

// --- queries

func (h *H) get(url, key string, d time.Duration) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	r, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	must(err)
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	return h.do(r, cancel)
}

func (h *H) trades(addr string, s int, after uint64) ([]Trade, error) {
	code, body, err := h.get(fmt.Sprintf("http://%s/v1/trades/%s?after=%d&limit=1000", addr, symName(s), after), "", 10*time.Second)
	if err != nil {
		return nil, err
	}
	var r struct {
		Trades []Trade `json:"trades"`
	}
	if code != 200 || json.Unmarshal(body, &r) != nil {
		return nil, fmt.Errorf("trades of %s after %d: %d %s", symName(s), after, code, body)
	}
	return r.Trades, nil
}

func (h *H) openOrders(addr string, a int) (all []OrderJSON, err error) {
	after := ""
	for {
		code, body, err := h.get("http://"+addr+"/v1/orders?limit=100"+after, h.keys[a], 10*time.Second)
		if err != nil {
			return nil, err
		}
		var r struct {
			Orders []OrderJSON `json:"orders"`
			Next   string      `json:"next"`
		}
		if code != 200 || json.Unmarshal(body, &r) != nil {
			return nil, fmt.Errorf("open orders: %d %s", code, body)
		}
		all = append(all, r.Orders...)
		if r.Next == "" {
			return all, nil
		}
		after = "&after=" + r.Next
	}
}

type bookJSON struct {
	Seq  uint64      `json:"seq"`
	Bids []levelJSON `json:"bids"`
	Asks []levelJSON `json:"asks"`
}

func (h *H) book(addr string, s int) (b bookJSON, err error) {
	code, body, err := h.get(fmt.Sprintf("http://%s/v1/books/%s?depth=1000", addr, symName(s)), "", 10*time.Second)
	if err != nil {
		return b, err
	}
	if code != 200 {
		return b, fmt.Errorf("book: %d %s", code, body)
	}
	return b, json.Unmarshal(body, &b)
}
