package oe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/api"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/flow"
)

// parityCommand is one command in the forms of both protocols. A cancel or
// an amend names the order of an earlier command by its index, or an ID
// outright.
type parityCommand struct {
	cancel bool
	amend  bool
	number uint32       // of an amend, whose price and qty are below
	target int          // index of the command whose order to change, or -1
	id     book.OrderID // the ID when target is -1

	// A new order, as REST names its fields and as OE1 numbers them.
	symbol            string
	symIdx            uint8
	side, typ, tif    string
	sideN, typN, tifN uint8
	price, qty        int64
}

func order(symIdx uint8, side book.Side, typ book.OrderType, tif book.TIF, price, qty int64) parityCommand {
	return parityCommand{
		target: -1, symbol: testSymbols[symIdx], symIdx: symIdx,
		side: side.String(), typ: typ.String(), tif: tif.String(), sideN: uint8(side), typN: uint8(typ), tifN: uint8(tif),
		price: price, qty: qty,
	}
}

func cancelOf(target int) parityCommand { return parityCommand{cancel: true, target: target} }

func cancelID(id book.OrderID) parityCommand { return parityCommand{cancel: true, target: -1, id: id} }

func amendOf(target int, price, qty int64, number uint32) parityCommand {
	return parityCommand{amend: true, target: target, price: price, qty: qty, number: number}
}

// parityCommands is a stretch of the SPEC §9 flow on each symbol, with a
// case of every kind of answer between them.
func parityCommands(n int) []parityCommand {
	var cmds []parityCommand
	edge := func(c ...parityCommand) { cmds = append(cmds, c...) }
	buy, sell, limit, market := book.Buy, book.Sell, book.Limit, book.Market
	bad := func(c parityCommand, f func(*parityCommand)) parityCommand { f(&c); return c }
	base := order(0, buy, limit, book.GTC, 100, 5)

	edge(
		order(0, sell, limit, book.GTC, 105, 10), order(0, sell, limit, book.GTC, 106, 10), order(1, buy, limit, book.GTC, 50, 3),
		order(0, buy, limit, book.IOC, 105, 4),   // trades, then the order is filled
		order(0, buy, limit, book.IOC, 104, 4),   // nothing to trade: the whole order is the remainder
		order(0, buy, limit, book.FOK, 105, 100), // cannot fill: rejected
		order(0, buy, limit, book.FOK, 106, 12),  // fills across two levels
		order(0, sell, market, book.IOC, 0, 7),   // takes the bid side, and the rest is canceled
		order(1, buy, market, book.FOK, 0, 1),    // market FOK on a side with nothing to trade
		bad(base, func(c *parityCommand) { c.side, c.sideN = "bogus", 9 }),
		bad(base, func(c *parityCommand) { c.typ, c.typN = "bogus", 9 }),
		bad(base, func(c *parityCommand) { c.tif, c.tifN = "bogus", 9 }),
		bad(base, func(c *parityCommand) { c.price = 0 }),
		bad(base, func(c *parityCommand) { c.price = int64(book.MaxPrice) + 1 }),
		bad(base, func(c *parityCommand) { c.qty = 0 }),
		bad(base, func(c *parityCommand) { c.qty = int64(book.MaxQty) + 1 }),
		order(0, buy, market, book.GTC, 0, 1), // market_gtc
		order(0, buy, market, book.IOC, 5, 1), // a market order with a price
		bad(base, func(c *parityCommand) { c.symbol, c.symIdx = "NOPE", 9 }),
		cancelOf(0), cancelOf(0), // the second finds it canceled
		cancelOf(3), // the order that was filled
		// The first order's counter with the other symbol's index: that
		// book rejects it.
		cancelID(1<<16|1),
		cancelID(book.OrderID(1<<40)<<16),
		cancelID(book.OrderID(1<<20)<<16|5), // a symbol index that is not configured
		cancelID(0),
		order(1, buy, limit, book.PostOnly, 60, 5), order(1, sell, limit, book.PostOnly, 70, 5),
		order(1, buy, limit, book.PostOnly, 70, 5),   // would trade
		order(1, buy, market, book.PostOnly, 0, 5),   // market_gtc
		amendOf(26, 60, 4, 1), amendOf(26, 60, 4, 1), // the second finds it done
		amendOf(26, 60, 4, 7), amendOf(26, 60, 9, 0), // neither is the next
		amendOf(26, 61, 9, 2),                        // queues again
		amendOf(26, 70, 9, 3), amendOf(26, 70, 9, 3), // would trade, and is refused again
		amendOf(26, 60, 9, 3), // the number is used up
		amendOf(26, 0, 9, 4), amendOf(26, int64(book.MaxPrice)+1, 9, 4), amendOf(26, 61, 0, 4), amendOf(26, 61, int64(book.MaxQty)+1, 4),
		amendOf(26, 62, 9, 4),
		amendOf(0, 105, 9, 1), // canceled before
		parityCommand{amend: true, target: -1, id: book.OrderID(1<<20)<<16 | 5, price: 1, qty: 1, number: 1},
	)
	for i, seed := range []uint64{1, 2} {
		g := flow.New(seed, 3)
		ids := []int{-1} // by the flow's order number: the index of the command
		amends := map[int]uint32{}
		for range n / 2 {
			op := g.Next()
			if op.Cancel {
				cmds = append(cmds, cancelOf(ids[op.Order]))
				continue
			}
			side := sell
			if op.Buy {
				side = buy
			}
			if j := len(ids) - 5; op.Order%4 == 0 && j > 0 {
				// The price and quantity of the order are those of another
				// one, for a late one, and every third amend is sent again.
				amends[ids[j]]++
				a := amendOf(ids[j], op.Price, op.Qty, amends[ids[j]])
				cmds = append(cmds, a)
				if op.Order%3 == 0 {
					cmds = append(cmds, a)
				}
			}
			ids = append(ids, len(cmds))
			cmds = append(cmds, order(uint8(i), side, limit, book.GTC, op.Price, op.Qty))
		}
	}
	return cmds
}

// restReply is what a REST command answered.
type restReply struct {
	code   int
	errMsg string // the error code, if any
	order  struct {
		ID     book.OrderID `json:"order_id"`
		Status string       `json:"status"`
		Reason string       `json:"reason"`
	}
	events []restEvent
}

type restEvent struct {
	Seq         uint64       `json:"seq"`
	TS          int64        `json:"ts"`
	Type        string       `json:"type"`
	OrderID     book.OrderID `json:"order_id"`
	MakerID     book.OrderID `json:"maker_id"`
	Side        string       `json:"side"`
	Price       int64        `json:"price"`
	Qty         int64        `json:"qty"`
	Reason      string       `json:"reason"`
	LevelSide   string       `json:"level_side"`
	LevelQty    int64        `json:"level_qty"`
	LevelOrders uint32       `json:"level_orders"`
	Remaining   int64        `json:"remaining_qty"`
	Requeued    bool         `json:"requeued"`
}

func restDo(t *testing.T, h http.Handler, method, path string, body any) restReply {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Authorization", "Bearer "+testKey.String()) // the account of the OE1 session's key
	h.ServeHTTP(w, req)
	r := restReply{code: w.Code}
	if w.Code != http.StatusOK {
		var e struct{ Error struct{ Code string } }
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		r.errMsg = e.Error.Code
		return r
	}
	var b struct {
		Order *struct {
			ID     book.OrderID `json:"order_id"`
			Status string       `json:"status"`
			Reason string       `json:"reason"`
		} `json:"order"`
		Events []restEvent `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Order == nil {
		t.Fatalf("%s %s: %v: %s", method, path, err, w.Body)
	}
	r.order.ID, r.order.Status, r.order.Reason, r.events = b.Order.ID, b.Order.Status, b.Order.Reason, b.Events
	return r
}

// counters returns the samples of the orders, amends, cancels and trades counters
// that h serves on /metrics: each value as it is written, by its series.
func counters(t *testing.T, h http.Handler) map[string]string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /metrics: status %d", w.Code)
	}
	samples := map[string]string{}
	for line := range strings.SplitSeq(w.Body.String(), "\n") {
		series, value, _ := strings.Cut(line, " ")
		for _, name := range []string{"matching_engine_orders_total", "matching_engine_amends_total", "matching_engine_cancels_total", "matching_engine_trades_total"} {
			if strings.HasPrefix(series, name+"{") {
				samples[series] = value
			}
		}
	}
	return samples
}

// TestMatchesREST sends the same commands to two engines, one over REST
// and one over OE1, and checks that every reply says the same, event for
// event, that the two command logs are the same bytes, and that the orders,
// cancels and trades counters of the two end the same. The commands are all
// of one account: once with trades between its orders, and once with the
// engine canceling those that would trade so. Another account's orders, given
// to both engines directly, trade with them either way.
func TestMatchesREST(t *testing.T) {
	for _, allow := range []bool{true, false} {
		t.Run(fmt.Sprintf("AllowSelfTrade=%v", allow), func(t *testing.T) { matchesREST(t, allow) })
	}
}

func matchesREST(t *testing.T, allow bool) {
	n := 4_000
	if testing.Short() {
		n = 400
	}
	clock := func() func() int64 {
		var now atomic.Int64
		return func() int64 { return now.Add(1) }
	}
	dirA, dirB := t.TempDir(), t.TempDir()
	a, err := engine.New(engine.Config{Symbols: testSymbols, DataDir: dirA, Clock: clock(), AllowSelfTrade: allow})
	if err != nil {
		t.Fatal(err)
	}
	b, err := engine.New(engine.Config{Symbols: testSymbols, DataDir: dirB, Clock: clock(), AllowSelfTrade: allow})
	if err != nil {
		t.Fatal(err)
	}
	h := api.New(a, api.Options{Keys: testKeys}).Handler()
	counts := api.New(b, api.Options{})
	srv, addr := startServer(t, ServerOptions{Engine: b, Counts: counts, Symbols: b.Symbols()})
	c := dial(t, addr)
	c.login()

	var ids []book.OrderID // the order each command made, 0 for none
	stoppedAfterTrade := 0
	for i, cmd := range parityCommands(n) {
		if i > 60 && i%3 == 0 && cmd.symbol != "" {
			o := engine.NewOrder{Account: 2, Symbol: cmd.symbol, Side: book.Side(cmd.sideN).Opposite(), Type: book.Limit, TIF: book.GTC, Price: book.Price(cmd.price), Qty: 2}
			for _, e := range []*engine.Engine{a, b} {
				if _, err := e.PlaceOrder(t.Context(), o); err != nil {
					t.Fatal(err)
				}
			}
		}
		id := cmd.id
		if cmd.target >= 0 {
			id = ids[cmd.target]
		}
		var rest restReply
		switch {
		case cmd.amend:
			rest = restDo(t, h, http.MethodPatch, fmt.Sprintf("/v1/orders/%d", id), map[string]any{"price": cmd.price, "qty": cmd.qty, "amend": cmd.number})
		case cmd.cancel:
			rest = restDo(t, h, http.MethodDelete, fmt.Sprintf("/v1/orders/%d", id), nil)
			if id == 0 && rest.errMsg != "invalid_order_id" {
				t.Fatalf("command %d: REST answered a cancel of ID 0 with %+v", i, rest)
			}
		default:
			rest = restDo(t, h, http.MethodPost, "/v1/orders", map[string]any{
				"symbol": cmd.symbol, "side": cmd.side, "type": cmd.typ, "tif": cmd.tif, "price": cmd.price, "qty": cmd.qty,
			})
		}

		seq := uint64(i + 1)
		var f frame = Cancel{ClientSeq: seq, OrderID: id}
		switch {
		case cmd.amend:
			f = Amend{ClientSeq: seq, OrderID: id, Price: book.Price(cmd.price), Qty: book.Qty(cmd.qty), Number: cmd.number}
		case !cmd.cancel:
			f = NewOrder{ClientSeq: seq, Symbol: cmd.symIdx, Side: book.Side(cmd.sideN), Type: book.OrderType(cmd.typN), TIF: book.TIF(cmd.tifN), Price: book.Price(cmd.price), Qty: book.Qty(cmd.qty)}
		}
		c.send(f)
		var evs []Event
		var done Done
		for {
			fr, err := c.next()
			if err != nil {
				t.Fatalf("command %d: %v", i, err)
			}
			if e, ok := fr.(Event); ok {
				evs = append(evs, e)
				continue
			}
			done = fr.(Done)
			break
		}
		compareReplies(t, i, cmd, rest, evs, done)
		if done.Reason == book.ReasonSelfTrade && len(evs) > 2 {
			stoppedAfterTrade++
		}
		if !cmd.cancel && !cmd.amend {
			ids = append(ids, done.OrderID)
			if rest.code == http.StatusOK && done.OrderID != rest.order.ID {
				t.Fatalf("command %d: order %d over OE1, %d over REST", i, done.OrderID, rest.order.ID)
			}
		} else {
			ids = append(ids, 0)
		}
	}
	if (stoppedAfterTrade > 0) == allow {
		t.Errorf("%d orders traded and then stopped at one of their account", stoppedAfterTrade)
	}
	rest, oe1 := counters(t, h), counters(t, counts.Handler())
	if !maps.Equal(rest, oe1) {
		t.Errorf("the counters differ:\nREST %v\nOE1  %v", rest, oe1)
	}
	for _, series := range []string{
		`matching_engine_orders_total{result="accepted",symbol="BTC-USD"}`,
		`matching_engine_orders_total{result="rejected",symbol="BTC-USD"}`,
		`matching_engine_orders_total{result="invalid",symbol="BTC-USD"}`,
		`matching_engine_amends_total{result="amended",symbol="BTC-USD"}`,
		`matching_engine_amends_total{result="retried",symbol="BTC-USD"}`,
		`matching_engine_amends_total{result="finished",symbol="BTC-USD"}`,
		`matching_engine_amends_total{result="rejected",symbol="ETH-USD"}`,
		`matching_engine_amends_total{result="stale",symbol="ETH-USD"}`,
		`matching_engine_amends_total{result="invalid",symbol="ETH-USD"}`,
		`matching_engine_cancels_total{result="canceled",symbol="BTC-USD"}`,
		`matching_engine_cancels_total{result="finished",symbol="BTC-USD"}`,
		`matching_engine_cancels_total{result="unknown",symbol="ETH-USD"}`,
		`matching_engine_trades_total{symbol="BTC-USD"}`,
	} {
		if v := rest[series]; v == "" || v == "0" {
			t.Errorf("%s is %q over REST: the commands do not reach it", series, v)
		}
	}
	srv.BeginShutdown()
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for _, s := range testSymbols {
		la, errA := os.ReadFile(filepath.Join(dirA, s+".0000000000000001.seg"))
		lb, errB := os.ReadFile(filepath.Join(dirB, s+".0000000000000001.seg"))
		if errA != nil || errB != nil {
			t.Fatal(errA, errB)
		}
		if !bytes.Equal(la, lb) {
			t.Errorf("%s: the command logs differ (%d and %d bytes)", s, len(la), len(lb))
		}
	}
}

// TestHeldAmend: an amend to a price that trades is held up in one session, and
// another session of the account sends one with the same number for what the
// order has. That one is answered, so the first is stale when it arrives (D126).
func TestHeldAmend(t *testing.T) {
	eng, err := engine.New(engine.Config{Symbols: testSymbols, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := eng.Close(); err != nil {
			t.Error(err)
		}
	})
	_, addr := startServer(t, ServerOptions{Engine: eng})
	if _, err := eng.PlaceOrder(t.Context(), engine.NewOrder{Account: 2, Symbol: testSymbols[0], Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 85, Qty: 10}); err != nil {
		t.Fatal(err)
	}
	res, err := eng.PlaceOrder(t.Context(), engine.NewOrder{Account: 1, Symbol: testSymbols[0], Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 80, Qty: 10})
	if err != nil {
		t.Fatal(err)
	}
	id := res.OrderID

	first, second := dial(t, addr), dial(t, addr)
	first.login()
	second.login()
	held := Amend{ClientSeq: 1, OrderID: id, Price: 85, Qty: 10, Number: 1}.Append(nil)
	first.send(rawFrame(held[:len(held)-1]))
	second.send(Amend{ClientSeq: 1, OrderID: id, Price: 80, Qty: 10, Number: 1})
	second.expect(Done{ServerSeq: 1, ClientSeq: 1, Status: StatusOK, OrderID: id, State: engine.StateOpen})
	first.send(rawFrame(held[len(held)-1:]))
	first.expect(Done{ServerSeq: 1, ClientSeq: 1, Status: StatusAmendStale, OrderID: id})
	want := res.Status
	want.Amends = 1
	if st, _, err := eng.Order(t.Context(), id); err != nil || st != want {
		t.Errorf("the order is %+v, %v; want %+v", st, err, want)
	}
}

func compareReplies(t *testing.T, i int, cmd parityCommand, rest restReply, evs []Event, done Done) {
	t.Helper()
	fail := func(format string, args ...any) {
		t.Fatalf("command %d (%+v): %s\nREST %+v\nOE1  %+v %+v", i, cmd, fmt.Sprintf(format, args...), rest, evs, done)
	}
	var want Status
	switch {
	case rest.code == http.StatusOK:
		want = StatusOK
	case rest.code == http.StatusBadRequest:
		want = StatusInvalid
		if done.Reason.String() != rest.errMsg {
			fail("reason %v, REST %q", done.Reason, rest.errMsg)
		}
	case rest.errMsg == "unknown_symbol":
		want = StatusUnknownSymbol
	case rest.errMsg == "unknown_order":
		want = StatusUnknownOrder
	case rest.errMsg == "amend_stale":
		want = StatusAmendStale
	case rest.errMsg == "would_trade":
		want = StatusWouldTrade
	case rest.code == http.StatusConflict:
		want = StatusOrderFinished
	default:
		fail("REST answered %d %s", rest.code, rest.errMsg)
	}
	if done.Status != want {
		fail("status %v, want %v", done.Status, want)
	}
	if len(evs) != len(rest.events) {
		fail("%d events, REST %d", len(evs), len(rest.events))
	}
	name := func(s book.Side) string {
		if s == 0 {
			return ""
		}
		return s.String()
	}
	reason := func(r book.Reason) string {
		if r == 0 {
			return ""
		}
		return r.String()
	}
	for k, e := range evs {
		w := rest.events[k]
		got := restEvent{Seq: e.Seq, TS: e.Timestamp, Type: e.Kind.String(), OrderID: e.OrderID, MakerID: e.MakerID,
			Side: name(e.Side), Price: int64(e.Price), Qty: int64(e.Qty), Reason: reason(e.Reason),
			LevelSide: name(e.LevelSide), LevelQty: int64(e.LevelQty), LevelOrders: e.LevelOrders}
		if e.Kind == book.EventAmended {
			got.MakerID, got.Remaining, got.Requeued = 0, int64(e.MakerID), e.LevelSide == 0
		}
		if got != w {
			fail("event %d: %+v, REST %+v", k, got, w)
		}
		if e.ClientSeq != uint64(i+1) {
			fail("event %d has client_seq %d", k, e.ClientSeq)
		}
	}
	if want == StatusOK {
		if done.State.String() != rest.order.Status || reason(done.Reason) != rest.order.Reason {
			fail("order %v %q, REST %q %q", done.State, done.Reason, rest.order.Status, rest.order.Reason)
		}
	}
	if want == StatusInvalid && cmd.symbol != "" && done.OrderID == 0 {
		fail("an invalid new order has the ID it took, not 0")
	}
}

// TestSessionSeesOnlyItsOwnEvents: a client whose order is filled by
// another client's gets no frame for it.
func TestSessionSeesOnlyItsOwnEvents(t *testing.T) {
	e, err := engine.New(engine.Config{Symbols: testSymbols, DataDir: t.TempDir(), AllowSelfTrade: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() }) // after the server closes
	_, addr := startServer(t, ServerOptions{Engine: e, Symbols: e.Symbols()})
	a, b := dial(t, addr), dial(t, addr)
	a.login()
	b.login()

	a.send(NewOrder{ClientSeq: 1, Symbol: 0, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 5})
	var rested uint64
	for {
		f, err := a.next()
		if err != nil {
			t.Fatal(err)
		}
		if d, ok := f.(Done); ok {
			rested = uint64(d.OrderID)
			break
		}
	}
	b.send(NewOrder{ClientSeq: 1, Symbol: 0, Side: book.Buy, Type: book.Limit, TIF: book.IOC, Price: 100, Qty: 5})
	trades := 0
	for {
		f, err := b.next()
		if err != nil {
			t.Fatal(err)
		}
		if ev, ok := f.(Event); ok && ev.Kind == book.EventTrade {
			trades++
			if uint64(ev.MakerID) != rested {
				t.Errorf("B traded against order %d, want A's %d", ev.MakerID, rested)
			}
		}
		if _, ok := f.(Done); ok {
			break
		}
	}
	if trades != 1 {
		t.Fatalf("B saw %d trades, want 1", trades)
	}
	a.send(Ping{ClientSeq: 2}) // anything for A would come before this Pong
	a.expect(Pong{ClientSeq: 2})
}

// TestStopOrdersOverOE1: OE1 cannot place a stop order. Of one that REST
// placed a session of its account can only cancel it: an amend is answered
// amend_mismatch without events, until the order has been triggered. An order
// of a session that triggers those of other accounts is answered with its own
// events alone.
func TestStopOrdersOverOE1(t *testing.T) {
	e, err := engine.New(engine.Config{Symbols: testSymbols, DataDir: t.TempDir(), Clock: func() int64 { return 7 }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }()
	_, addr := startServer(t, ServerOptions{Engine: e, Symbols: e.Symbols()})
	c := dial(t, addr)
	c.login()
	place := func(o engine.NewOrder) book.OrderID {
		t.Helper()
		o.Symbol, o.TIF = testSymbols[0], book.GTC
		if o.Type == book.Market {
			o.TIF = book.IOC
		}
		res, err := e.PlaceOrder(t.Context(), o)
		if err != nil {
			t.Fatal(err)
		}
		return res.OrderID
	}
	first := place(engine.NewOrder{Account: 1, Side: book.Buy, Type: book.Limit, Price: 106, StopPrice: 105, Qty: 5})
	second := place(engine.NewOrder{Account: 1, Side: book.Buy, Type: book.Limit, Price: 100, StopPrice: 105, Qty: 5})
	other := place(engine.NewOrder{Account: 2, Side: book.Sell, Type: book.Market, StopPrice: 104, Qty: 1})
	c.send(Amend{ClientSeq: 1, OrderID: first, Price: 106, Qty: 4, Number: 1})
	c.expect(Done{ServerSeq: 1, ClientSeq: 1, Status: StatusAmendMismatch, OrderID: first})
	c.send(Cancel{ClientSeq: 2, OrderID: first})
	c.expect(
		Event{ServerSeq: 2, ClientSeq: 2, Event: book.Event{Seq: 8, Timestamp: 7, Kind: book.EventCanceled, Side: book.Buy, Reason: book.ReasonUserCancel, OrderID: first, Price: 106, Qty: 5}},
		Done{ServerSeq: 3, ClientSeq: 2, Status: StatusOK, Reason: book.ReasonUserCancel, OrderID: first, State: engine.StateCanceled},
	)
	c.send(Cancel{ClientSeq: 3, OrderID: other})
	c.expect(Done{ServerSeq: 4, ClientSeq: 3, Status: StatusUnknownOrder, OrderID: other})

	// The session's order trades at 104, which triggers the sell of account 2.
	// That one takes what rests of it.
	place(engine.NewOrder{Account: 2, Side: book.Sell, Type: book.Limit, Price: 104, Qty: 1})
	c.send(NewOrder{ClientSeq: 4, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 104, Qty: 2})
	id := other + 2<<16
	ev := func(server, seq uint64, e book.Event) Event {
		e.Seq, e.Timestamp, e.Side, e.OrderID, e.Price = seq, 7, book.Buy, id, 104
		return Event{ServerSeq: server, ClientSeq: 4, Event: e}
	}
	c.expect(
		ev(5, 11, book.Event{Kind: book.EventAccepted, Qty: 2}),
		ev(6, 12, book.Event{Kind: book.EventTrade, MakerID: other + 1<<16, Qty: 1, LevelSide: book.Sell}),
		ev(7, 13, book.Event{Kind: book.EventRested, Qty: 1, LevelSide: book.Buy, LevelQty: 1, LevelOrders: 1}),
		Done{ServerSeq: 8, ClientSeq: 4, Status: StatusOK, OrderID: id, State: engine.StateFilled},
	)

	// Once triggered, an order takes an amend as any other.
	place(engine.NewOrder{Account: 2, Side: book.Sell, Type: book.Limit, Price: 105, Qty: 1})
	place(engine.NewOrder{Account: 3, Side: book.Buy, Type: book.Limit, Price: 105, Qty: 1})
	c.send(Amend{ClientSeq: 5, OrderID: second, Price: 100, Qty: 4, Number: 1})
	c.expect(
		Event{ServerSeq: 9, ClientSeq: 5, Event: book.Event{Seq: 22, Timestamp: 7, Kind: book.EventAmended, Side: book.Buy, OrderID: second, MakerID: 4, Price: 100, Qty: 4, LevelSide: book.Buy, LevelQty: 4, LevelOrders: 1}},
		Done{ServerSeq: 10, ClientSeq: 5, Status: StatusOK, OrderID: second, State: engine.StateOpen},
	)
}
