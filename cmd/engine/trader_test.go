package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// The traders of the kill tests send crossing orders, amends and cancels while
// the engine is killed and restarted, and keep what its answers told them.
// check then compares all of it with the restarted engine: every trade,
// every order and every level.

// sentOrder is a limit order a trader sent, and what is known of it.
type sentOrder struct {
	account            uint32
	symbol, side, name string
	price, qty         int64 // as its last amend left them

	id       uint64
	known    time.Time // when the trader learned the ID
	thrown   uint64    // the order's ID in an answer the trader threw away
	canceled bool
	reason   string // why, if it is not its owner's cancel
	amends   uint32
	lost     *lostAmend // its last amend, while the trader has no answer to it

	filled  int64 // in the trades so far, as maker or taker
	taken   int64 // as taker
	lastOne bool  // whether it was the taker of its last trade

	stop *stopOrder // nil for an order without a stop price

	// untold: an answer that can have told of trades was lost since the last
	// check.
	untold bool
	events uint64 // that it made, apart from trades
	open   bool   // and one more, unless it filled at once: it rested or was canceled
}

// lostAmend is an amend whose answer the trader threw away or did not get.
type lostAmend struct {
	price, qty int64
	stop       int64 // of a parked order
	number     uint32
	thrown     bool
}

func (o *sentOrder) body() string {
	if s := o.stop; s != nil {
		typ := "limit"
		if s.market {
			typ = "market"
		}
		return fmt.Sprintf(`{"symbol":%q,"side":%q,"type":%q,"price":%d,"stop_price":%d,"qty":%d,"client_id":%q}`, o.symbol, o.side, typ, o.price, s.price, o.qty, o.name)
	}
	return fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":%d,"qty":%d,"client_id":%q}`, o.symbol, o.side, o.price, o.qty, o.name)
}

func (o *sentOrder) status() string {
	switch {
	case o.reason == "stop_reached":
		return "rejected"
	case o.canceled:
		return "canceled"
	case o.filled == o.qty:
		return "filled"
	case o.isParked():
		return "parked"
	}
	return "open"
}

// fill is one trade, as GET /v1/trades and an answer's events give it.
type fill struct {
	TradeID uint64 `json:"trade_id"`
	Price   int64  `json:"price"`
	Qty     int64  `json:"qty"`
	Side    string `json:"taker_side"`
	Taker   uint64 `json:"taker_order_id"`
	Maker   uint64 `json:"maker_order_id"`
	Seq     uint64 `json:"book_seq"`
}

type trader struct {
	name    string
	account uint32
	client  *http.Client
	symbols []string
	rng     *rand.Rand
	sent    int
	orders  []*sentOrder // those with an ID, in the order the trader learned it

	fills      map[string][]fill         // told by answers since the last check, by symbol
	unanswered []*sentOrder              // to send again after the restart
	amended    []*sentOrder              // with an amend to send again
	halts      func(symbol string) int64 // the operator's count of the symbol's halts
	cancel     *sentOrder                // its cancel got no answer
	stops      bool                      // sends stop orders too
	failed     string                    // the first answer that was not as it should be
}

// placed notes the ID of o and whether it was canceled at once, from the
// answer to its order: the first one, or one that came later, without events.
func (w *trader) placed(o *sentOrder, r orderReply) {
	o.id, o.known, o.reason = r.Order.OrderID, time.Now(), r.Order.Reason
	o.canceled = o.reason != ""
	w.orders = append(w.orders, o)
	if o.stop != nil {
		o.placedStop(r)
		return
	}
	if !w.tell(o, r) {
		o.events, o.open = 1, true // accepted
		o.sweptSince()
	}
}

// sweptSince counts the cancel of o by a sweeper, which came after the events
// of an answer that was lost.
func (o *sentOrder) sweptSince() {
	if o.reason == "operator_cancel" || o.reason == "user_cancel" {
		o.events++
	}
}

// tell notes what the events of r, which o made, say, and reports whether
// there are any. If not, the answer that had them was lost.
func (w *trader) tell(o *sentOrder, r orderReply) bool {
	for _, e := range r.Events {
		if e.OrderID != o.id { // of an order that it triggered
			w.failed = fmt.Sprintf("the answer to order %d tells of %+v", o.id, e)
		}
		if e.Type == "trade" {
			w.fills[o.symbol] = append(w.fills[o.symbol], fill{e.TradeID, e.Price, e.Qty, e.Side, e.OrderID, e.MakerID, e.Seq})
		} else {
			o.events++
		}
	}
	o.untold = len(r.Events) == 0
	return !o.untold
}

// changed notes what amend a of o did, from the answer to it: the first one,
// or one that came later, without events.
func (w *trader) changed(o *sentOrder, a lostAmend, r orderReply) {
	o.amends++
	if a.stop != 0 {
		o.changedStop(a, r)
		return
	}
	if o.stop != nil {
		o.stop.after++
	}
	told := w.tell(o, r)
	kept := a.price == o.price && a.qty < o.qty
	if o.reason = r.Order.Reason; o.reason != "amended" {
		o.price, o.qty = a.price, a.qty
	}
	o.canceled = o.reason != ""
	switch {
	case told:
		return
	case kept, o.reason == "amended":
		o.events++
	default:
		o.events, o.open = o.events+2, true // amended and dequeued
	}
	o.sweptSince()
}

// canceledNow notes that its owner's cancel, answered with body, ended o.
func (o *sentOrder) canceledNow(body []byte) {
	o.canceled = true
	o.events++
	var r orderReply
	if o.stop != nil && json.Unmarshal(body, &r) == nil && len(r.Events) == 1 {
		o.stop.canceled = r.Events[0].Seq
	}
}

func sendAmend(c *http.Client, base string, o *sentOrder) outcome {
	a := o.lost
	stop := ""
	if a.stop != 0 {
		stop = fmt.Sprintf(`"stop_price":%d,`, a.stop)
	}
	return change(c, http.MethodPatch, orderURL(base, o.id), fmt.Sprintf(`{"price":%d,%s"qty":%d,"amend":%d}`, a.price, stop, a.qty, a.number))
}

// amend amends o, half the time at its price, and reports whether the trader
// can go on. It throws one answer in twenty away.
func (w *trader) amend(base string, o *sentOrder) bool {
	a := lostAmend{price: o.price, qty: 1 + w.rng.Int64N(12), number: o.amends + 1}
	if w.rng.IntN(2) == 0 {
		a.price = 95 + w.rng.Int64N(11)
	}
	if o.isParked() {
		a.stop = o.stop.price
		if w.rng.IntN(3) > 0 {
			a.stop = w.stopPrice(o.side)
		}
		if o.stop.market {
			a.price = 0
		}
	} else if o.stop != nil && o.stop.market {
		return true // triggered, so it has ended
	}
	o.lost = &a
	from := w.halts(o.symbol)
	res := sendAmend(w.client, base, o)
	if res.err != nil {
		w.amended = append(w.amended, o)
		return false
	}
	code := errorCode(res.body)
	same := a.price == o.price && a.qty == o.qty && (a.stop == 0 || a.stop == o.stop.price)
	if halted, open := judge(from, w.halts(o.symbol)); (halted && !same && code != "halted") || (open && code == "halted") {
		w.failed = fmt.Sprintf("PATCH %d %+v: %d %s; the symbol was halted: %v", o.id, a, res.status, res.body, halted)
		return false
	}
	var r orderReply
	switch {
	case code == "halted", code == "order_finished": // not done
	case o.refusedAmend(code):
	case res.status != http.StatusOK || json.Unmarshal(res.body, &r) != nil || (len(r.Events) == 0) != same:
		w.failed = fmt.Sprintf("PATCH %d %+v: %d %s", o.id, a, res.status, res.body)
		return false
	case same:
	case w.rng.IntN(20) == 0:
		a.thrown = true
		w.amended = append(w.amended, o)
		return true
	default:
		w.changed(o, a, r)
	}
	o.lost = nil
	return true
}

// run sends orders around one price, each named by a client_id, and amends
// and cancels of its last ones, until a request gets no answer. It throws one
// answer in fifty to an order away, as if it had been lost on its way.
func (w *trader) run(base string, acks *atomic.Int64) {
	for {
		if k := w.rng.IntN(10); k < 4 && len(w.orders) > 0 {
			o := w.orders[len(w.orders)-1-w.rng.IntN(min(20, len(w.orders)))]
			if o.lost != nil {
				continue // the trader does not know what it has
			}
			if k < 2 {
				if !o.canceled && !w.amend(base, o) {
					return
				}
				continue
			}
			res := deleteOrder(w.client, base, o.id)
			switch {
			case res.err != nil:
				w.cancel = o
				return
			case res.status == http.StatusOK:
				o.canceledNow(res.body)
			case errorCode(res.body) != "order_finished": // filled or canceled before
				w.failed = fmt.Sprintf("DELETE %d: %d %s", o.id, res.status, res.body)
				return
			}
			continue
		}
		w.sent++
		o := &sentOrder{
			account: w.account, symbol: w.symbols[w.rng.IntN(len(w.symbols))], side: []string{"buy", "sell"}[w.rng.IntN(2)],
			name: fmt.Sprintf("%s-%d", w.name, w.sent), price: 95 + w.rng.Int64N(11), qty: 1 + w.rng.Int64N(10),
		}
		if w.stops && w.rng.IntN(3) == 0 {
			w.newStop(o)
		}
		from := w.halts(o.symbol)
		res := post(w.client, base, o.body())
		if res.err != nil {
			w.unanswered = append(w.unanswered, o)
			return
		}
		refused := errorCode(res.body) == "halted"
		if halted, open := judge(from, w.halts(o.symbol)); (halted && !refused) || (open && refused) {
			w.failed = fmt.Sprintf("POST %s: %d %s; the symbol was halted: %v", o.body(), res.status, res.body, halted)
			return
		}
		if refused {
			continue // it was not placed, and its client_id is free
		}
		var r orderReply
		if res.status != http.StatusOK || json.Unmarshal(res.body, &r) != nil || len(r.Events) == 0 {
			w.failed = fmt.Sprintf("POST %s: %d %s", o.body(), res.status, res.body)
			return
		}
		acks.Add(1)
		if w.rng.IntN(50) == 0 {
			o.thrown = r.Order.OrderID
			w.unanswered = append(w.unanswered, o)
			continue
		}
		w.placed(o, r)
	}
}

// settle sends again what got no answer before the kill. An order that was
// placed must be found by its client_id and not placed twice, and an amend
// that was done by its number and not done twice.
func (w *trader) settle(t *testing.T, base string) {
	t.Helper()
	for _, o := range w.unanswered {
		r := place(t, w.client, base, o.body())
		if o.thrown != 0 && (len(r.Events) > 0 || r.Order.OrderID != o.thrown) {
			t.Errorf("%s is order %d; sent again after the restart it is order %d, with %d events", o.name, o.thrown, r.Order.OrderID, len(r.Events))
		}
		w.placed(o, r)
	}
	for _, o := range w.amended {
		var r orderReply
		res := sendAmend(w.client, base, o)
		a := *o.lost
		o.lost = nil
		switch {
		case errorCode(res.body) == "order_finished" && !a.thrown:
			continue // before the amend arrived
		case !a.thrown && o.refusedAmend(errorCode(res.body)):
			continue // now or before
		case res.status == http.StatusOK && a.price == o.price && a.qty == o.qty && (a.stop == 0 || a.stop == o.stop.price):
			continue // it asks for nothing
		}
		decode(t, res, &r)
		if r.Order.Amends != a.number || (a.thrown && len(r.Events) > 0) {
			t.Errorf("amend %+v of order %d, sent again after the restart, made %+v and left %+v", a, o.id, r.Events, r.Order)
		}
		w.changed(o, a, r)
	}
	if o := w.cancel; o != nil {
		switch res := deleteOrder(w.client, base, o.id); res.status {
		case http.StatusOK:
			o.canceledNow(res.body)
		case http.StatusConflict: // filled, or canceled by the first request
			var got orderStatus
			decode(t, getOrder(t, w.client, base, o.id), &got)
			if o.stop != nil && got.Reason != "user_cancel" {
				break // it ended when it was triggered
			}
			if got.Status == "canceled" && !o.canceled {
				o.canceled, o.reason = true, got.Reason
				o.events++
				if o.stop != nil {
					o.stop.doubt = true
				}
			}
		default:
			t.Errorf("DELETE %d again: %d %s %v", o.id, res.status, res.body, res.err)
		}
	}
	w.unanswered, w.amended, w.cancel = nil, nil, nil
}

// floor is a set of traders of three accounts on one engine, whose orders
// also meet those of their own account.
type floor struct {
	symbols  []string
	traders  []*trader
	accounts []*http.Client
	tape     map[string][]fill // every trade of each symbol
	byID     map[uint64]*sentOrder
	operator *collector
	sweepers []*sweeper
	halted   int // symbols found halted after a restart
	stopped  int // orders in byID that stopped at one of their own account
	partly   int // those of them that had traded before
	amends   int // of the orders in byID
	stops    stops
	// doubts are the orders of each symbol that can have two more events since
	// the last check than anybody was told of, and extra the events of those
	// that had them.
	doubts, extra map[string]uint64
}

// newFloor returns n traders, by turns of account 1 to 3, of which those of the
// last also send stop orders, with an operator
// that collects their trades, and the flags that have an engine serve them.
func newFloor(t *testing.T, n int, idle []string, symbols ...string) (f *floor, flags []string) {
	t.Helper()
	accounts, ops := []auth.Key{testKey, auth.NewKey(), auth.NewKey()}, auth.NewKey()
	lines := auth.Line(auth.Operator, ops) + "\n"
	for i, key := range accounts {
		lines += auth.Line(engine.Account(1+i), key) + "\n"
	}
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keys, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	client := func(key auth.Key) *http.Client {
		tr := &http.Transport{}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: asKey{tr, key}, Timeout: 3 * waitFor}
	}
	f = &floor{
		symbols: symbols, tape: map[string][]fill{}, byID: map[uint64]*sentOrder{}, doubts: map[string]uint64{}, extra: map[string]uint64{},
		operator: &collector{client: client(ops), trades: make([][]settled, len(symbols)), halts: make([]halts, len(symbols))},
	}
	for _, key := range accounts {
		f.accounts = append(f.accounts, client(key))
	}
	for i := range n {
		a := i % len(accounts)
		f.traders = append(f.traders, &trader{
			name: fmt.Sprintf("t%d", i), account: uint32(1 + a), client: client(accounts[a]), symbols: symbols,
			halts: func(symbol string) int64 { return f.operator.halts[slices.Index(symbols, symbol)].n.Load() },
			rng:   rand.New(rand.NewPCG(uint64(i), 0x7ade)), fills: map[string][]fill{}, stops: a == 2,
		})
	}
	return f, []string{"-symbols", strings.Join(slices.Concat(symbols, idle), ","), "-keys", keys, "-operator-addr", "127.0.0.1:0"}
}

// eachWay runs test for each way the engine fsyncs its logs (D110): with few
// symbols and with 100 idle ones more, which come after the test's own.
func eachWay(t *testing.T, test func(t *testing.T, idle []string)) {
	t.Run("few symbols", func(t *testing.T) { test(t, nil) })
	t.Run("many symbols", func(t *testing.T) {
		var idle []string
		for i := range 100 {
			idle = append(idle, fmt.Sprintf("IDLE-%d", i))
		}
		test(t, idle)
	})
}

// run has every trader send, and the operator collect the trades and halt and
// resume the symbols, until the engine is gone. wait returns once all have stopped.
func (f *floor) run(t *testing.T, p *process) (acks *atomic.Int64, wait func()) {
	acks = new(atomic.Int64)
	var wg sync.WaitGroup
	for _, w := range f.traders {
		wg.Go(func() { w.run(p.base, acks) })
	}
	for i := range f.symbols {
		wg.Go(func() {
			for f.operator.next(p.ops, f.symbols, i, 5) {
			}
		})
		wg.Go(func() { f.operator.haltOnAndOff(p.ops, f.symbols, i) })
	}
	for _, s := range f.sweepers {
		wg.Go(func() { s.run(p) })
	}
	return acks, func() {
		t.Helper()
		waitGroup(t, &wg, "traders")
		for _, w := range f.traders {
			if w.failed != "" {
				t.Fatalf("trader %s: %s", w.name, w.failed)
			}
		}
	}
}

func (f *floor) settle(t *testing.T, p *process) {
	t.Helper()
	f.checkHalts(t, p)
	for _, w := range f.traders {
		w.settle(t, p.base)
	}
}

// check compares the engine p with what its answers told the traders,
// once they have settled:
//
//   - each symbol's trades are numbered without a gap, every trade an answer
//     told of is among them as it was told, and any other was made by an
//     order or an amend whose answer was lost;
//   - each account's open orders are exactly those that its answers and the
//     trades leave open, each with the price and quantity of its last amend,
//     the number of its amends and the fills its trades add up to;
//   - a stop order is parked exactly if no trade has reached its stop price
//     since it was parked (checkStops);
//   - the book is the sum of the open orders, and its seq the number of
//     events that all of this makes;
//   - the operator, who followed the trades across the kills, has each once,
//     with the accounts whose traders sent the two orders.
func (f *floor) check(t *testing.T, p *process) {
	t.Helper()
	base := p.base
	orders := 0
	for _, w := range f.traders {
		orders += len(w.orders)
		for _, o := range slices.Backward(w.orders) {
			if f.byID[o.id] == o {
				break // the rest are known since the last check
			}
			if f.byID[o.id] != nil {
				t.Fatalf("order %d answers to %s and to %s", o.id, f.byID[o.id].name, o.name)
			}
			f.byID[o.id] = o
		}
	}
	for _, symbol := range f.symbols {
		f.checkTrades(t, base, symbol)
	}
	f.checkOperator(t, p)
	for _, w := range f.traders {
		f.checkStops(t, base, w)
	}
	for _, s := range f.sweepers {
		f.checkSweeper(t, base, s)
	}
	if len(f.byID) != orders {
		t.Fatalf("%d orders have %d IDs", orders, len(f.byID))
	}

	want := make([]map[uint64]*sentOrder, len(f.accounts))
	for i := range want {
		want[i] = map[uint64]*sentOrder{}
	}
	seq := map[string]uint64{}
	f.stopped, f.partly, f.amends = 0, 0, 0
	for _, w := range f.traders {
		for _, o := range w.orders {
			if s := o.status(); s == "open" || s == "parked" {
				want[w.account-1][o.id] = o
			}
			if o.reason == "self_trade" {
				f.stopped++
				if o.taken > 0 {
					f.partly++
				}
			}
			f.amends += int(o.amends)
			if o.open && (o.filled < o.qty || !o.lastOne) {
				o.events++
			}
			o.untold, o.open = false, false
			seq[o.symbol] += o.events
		}
	}
	rest := map[string]map[string]level{}
	for i, c := range f.accounts {
		for _, got := range listOrders(t, c, base) {
			o := want[i][got.OrderID]
			if o == nil {
				t.Errorf("account %d lists %+v, which should not be open", i+1, got)
				continue
			}
			delete(want[i], got.OrderID)
			f.checkOrder(t, o, got)
			if o.isParked() {
				continue // in no depth
			}
			if rest[o.symbol] == nil {
				rest[o.symbol] = map[string]level{}
			}
			k := fmt.Sprint(o.side, o.price)
			l := rest[o.symbol][k]
			rest[o.symbol][k] = level{Price: o.price, Qty: l.Qty + got.RemainingQty, Orders: l.Orders + 1}
		}
		for id, o := range want[i] {
			t.Errorf("account %d does not list order %d (%s), %d of %d filled", i+1, id, o.name, o.filled, o.qty)
		}
	}
	for _, symbol := range f.symbols {
		var bk bookReply
		decode(t, get(t, f.accounts[0], base+"/v1/books/"+symbol+"?depth=1000"), &bk)
		levels := 0
		for side, ls := range map[string][]level{"buy": bk.Bids, "sell": bk.Asks} {
			levels += len(ls)
			for _, l := range ls {
				if sum := rest[symbol][fmt.Sprint(side, l.Price)]; sum != l {
					t.Errorf("%s %s: the book has %+v, the open orders add up to %+v", symbol, side, l, sum)
				}
			}
		}
		if levels != len(rest[symbol]) {
			t.Errorf("%s: the book has %d levels, the open orders %d", symbol, levels, len(rest[symbol]))
		}
		n := seq[symbol] + uint64(len(f.tape[symbol])) + f.extra[symbol]
		if more := bk.Seq - n; bk.Seq > n && more%2 == 0 && more <= 2*f.doubts[symbol] {
			f.extra[symbol] += more
			n = bk.Seq
		}
		f.doubts[symbol] = 0
		if bk.Seq != n {
			t.Errorf("%s: seq %d, the orders, cancels and trades make %d", symbol, bk.Seq, n)
		}
	}
}

// checkTrades fetches the trades since the last check and compares them
// with the answers.
func (f *floor) checkTrades(t *testing.T, base, symbol string) {
	t.Helper()
	told := map[uint64]fill{}
	for _, w := range f.traders {
		for _, tr := range w.fills[symbol] {
			told[tr.TradeID] = tr
		}
		w.fills[symbol] = nil
	}
	for {
		var page struct {
			Trades []fill `json:"trades"`
			Last   uint64 `json:"last_trade_id"`
		}
		after := uint64(len(f.tape[symbol]))
		decode(t, get(t, f.accounts[0], fmt.Sprintf("%s/v1/trades/%s?after=%d&limit=1000", base, symbol, after)), &page)
		for _, tr := range page.Trades {
			if after++; tr.TradeID != after {
				t.Fatalf("%s: trade %d follows %d", symbol, tr.TradeID, after-1)
			}
			f.tape[symbol] = append(f.tape[symbol], tr)
			taker, maker := f.byID[tr.Taker], f.byID[tr.Maker]
			if taker == nil || maker == nil {
				t.Errorf("%s: trade %+v is between orders of which one is unknown to the traders", symbol, tr)
				continue
			}
			// Nobody is answered with what a triggered order trades.
			if was, ok := told[tr.TradeID]; (!ok && !taker.untold && taker.stop == nil) || (ok && was != tr) {
				t.Errorf("%s: trade %+v; an answer told of it: %v, as %+v", symbol, tr, ok, was)
			}
			delete(told, tr.TradeID)
			taker.filled, taker.taken, maker.filled = taker.filled+tr.Qty, taker.taken+tr.Qty, maker.filled+tr.Qty
			taker.lastOne, maker.lastOne = true, false
		}
		if after == page.Last {
			break
		}
		if len(page.Trades) == 0 {
			t.Fatalf("%s: no trades after %d, the last is %d", symbol, after, page.Last)
		}
	}
	for _, tr := range told {
		t.Errorf("%s: an answer told of trade %+v, which is gone", symbol, tr)
	}
}

func (f *floor) checkOrder(t *testing.T, o *sentOrder, got orderStatus) {
	t.Helper()
	want := orderStatus{
		OrderID: o.id, Symbol: o.symbol, ClientID: o.name, Side: o.side, Type: "limit", TIF: "gtc",
		Price: o.price, Qty: o.qty, FilledQty: o.filled, Amends: o.amends, Status: o.status(), TS: got.TS,
	}
	if s := o.stop; s != nil {
		if want.StopPrice = s.price; s.market {
			want.Type, want.TIF = "market", "ioc"
		}
		want.Triggered = s.triggered || s.doubt && got.Triggered
	}
	switch want.Status {
	case "rejected":
		want.Reason = o.reason
	case "open", "parked":
		want.RemainingQty = o.qty - o.filled
	case "canceled":
		if want.Reason = o.reason; o.reason == "" {
			want.Reason = "user_cancel"
		}
	}
	if got != want {
		t.Errorf("order after the restart\n got %+v\nwant %+v", got, want)
	}
}

// checkEveryOrder looks each order up, finished ones too.
func (f *floor) checkEveryOrder(t *testing.T, base string) {
	t.Helper()
	got := make([][]outcome, len(f.traders))
	var wg sync.WaitGroup
	for i, w := range f.traders {
		wg.Go(func() {
			for _, o := range w.orders {
				got[i] = append(got[i], fetch(w.client, orderURL(base, o.id)))
			}
		})
	}
	wg.Wait()
	for i, w := range f.traders {
		for j, o := range w.orders {
			var st orderStatus
			if got[i][j].err != nil {
				t.Fatal(got[i][j].err)
			}
			decode(t, got[i][j], &st)
			f.checkOrder(t, o, st)
		}
	}
}

// listOrders reads the whole list of open orders of c's account.
func listOrders(t *testing.T, c *http.Client, base string) []orderStatus {
	t.Helper()
	var all []orderStatus
	for next := ""; ; {
		var page struct {
			Orders []orderStatus `json:"orders"`
			Next   string        `json:"next"`
		}
		decode(t, get(t, c, base+"/v1/orders?limit=100&after="+url.QueryEscape(next)), &page)
		all = append(all, page.Orders...)
		if next = page.Next; next == "" {
			return all
		}
	}
}
