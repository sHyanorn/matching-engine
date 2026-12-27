package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// ownMsg is a message of the channel orders, or an error.
type ownMsg struct {
	Type    string `json:"type"`
	Channel string `json:"channel"`
	Symbol  string `json:"symbol"`
	Place   string `json:"place"`

	TradeID   uint64 `json:"trade_id"`
	OrderID   uint64 `json:"order_id"`
	Side      string `json:"side"`
	Price     int64  `json:"price"`
	Qty       int64  `json:"qty"`
	FilledQty int64  `json:"filled_qty"`
	Maker     bool   `json:"maker"`
	TS        int64  `json:"ts"`

	Order  orderStatus `json:"order"`
	Reason string      `json:"reason"`

	After              map[string]string `json:"after"`
	HaltedSymbols      []string          `json:"halted_symbols"`
	CancelOnDisconnect bool              `json:"cancel_on_disconnect"`

	Code    string `json:"code"`
	Message string `json:"message"`
}

// dialAs opens a WebSocket connection that presents key.
func (e *testEnv) dialAs(ctx context.Context, key auth.Key) (*websocket.Conn, *http.Response, error) {
	return websocket.Dial(ctx, e.streamURL(), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key.String()}}})
}

// own opens a connection that presents key and subscribes with the fields
// given after the channel.
func (e *testEnv) own(t *testing.T, key auth.Key, fields string) (*websocket.Conn, ownMsg) {
	t.Helper()
	conn, _, err := e.dialAs(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	writeMsg(t, conn, `{"op":"subscribe","channels":["orders"]`+fields+`}`)
	ack, _ := readOwn(t, conn)
	if ack.Type != "subscribed" || ack.Channel != "orders" {
		t.Fatalf("subscribing to orders with %s: %+v", fields, ack)
	}
	return conn, ack
}

func readOwn(t *testing.T, conn *websocket.Conn) (m ownMsg, raw string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	decodeStrict(t, data, &m)
	return m, string(data)
}

func (e *testEnv) postAs(t *testing.T, key auth.Key, o order) orderReply {
	t.Helper()
	res, err := e.sendAs("Bearer "+key.String(), http.MethodPost, "/v1/orders", o.body())
	if err != nil {
		t.Fatal(err)
	}
	return decodeOrderReply(t, res)
}

// openCount returns how many orders of key's account are open.
func (e *testEnv) openCount(t *testing.T, key auth.Key) int {
	t.Helper()
	return len(e.openOrders(t, "Bearer "+key.String(), "?limit=1000"))
}

// TestOrdersChannelMessages: every message of the channel, byte for byte as
// docs/API.md gives them. Both sides of a trade hear of their own order only.
func TestOrdersChannelMessages(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	maker, ack := env.own(t, env.key, `,"after":{}`)
	if ack.After != nil || ack.CancelOnDisconnect || ack.HaltedSymbols != nil {
		t.Errorf("subscribed %+v, want nothing but the channel", ack)
	}
	taker, _ := env.own(t, env.other, "")
	sell := env.place(t, limitOrder("sell", 100, 5).with("client_id", "m-1")).Order
	buy := env.postAs(t, env.other, limitOrder("buy", 100, 2)).Order
	env.cancel(t, sell.OrderID)
	if res := env.operator(t, http.MethodPost, "/v1/operator/halt", `{"symbol":"ETH-USD"}`); res.status != http.StatusOK {
		t.Fatalf("halt: %d %s", res.status, res.body)
	}
	if res := env.operator(t, http.MethodPost, "/v1/operator/resume", `{"symbol":"ETH-USD"}`); res.status != http.StatusOK {
		t.Fatalf("resume: %d %s", res.status, res.body)
	}
	ts := baseTS + 1000 // of the first command, and each later one 1000 more
	place := func(n int, times ...int64) string {
		sum := uint64(0)
		for _, at := range times {
			sum += uint64(at)
		}
		return fmt.Sprintf("%d:%d", n, sum)
	}
	first := sell.TS
	if first != ts {
		ts = first
	}
	for _, c := range []struct {
		who  string
		conn *websocket.Conn
		want []string
	}{
		{"the maker", maker, []string{
			fmt.Sprintf(`{"type":"fill","channel":"orders","symbol":"BTC-USD","place":%q,"trade_id":1,"order_id":%d,"side":"sell","price":100,"qty":2,"filled_qty":2,"maker":true,"ts":%d}`, place(1, ts+1000), sell.OrderID, ts+1000),
			fmt.Sprintf(`{"type":"order","channel":"orders","symbol":"BTC-USD","place":%q,"order":{"order_id":%d,"symbol":"BTC-USD","client_id":"m-1","side":"sell","type":"limit","tif":"gtc","price":100,"qty":5,"filled_qty":2,"remaining_qty":0,"amends":0,"status":"canceled","reason":"user_cancel","ts":%d},"ts":%d}`, place(2, ts+1000, ts+2000), sell.OrderID, ts, ts+2000),
			`{"type":"halted","channel":"orders","symbol":"ETH-USD"}`,
			`{"type":"resumed","channel":"orders","symbol":"ETH-USD"}`,
		}},
		{"the taker", taker, []string{
			fmt.Sprintf(`{"type":"fill","channel":"orders","symbol":"BTC-USD","place":%q,"trade_id":1,"order_id":%d,"side":"buy","price":100,"qty":2,"filled_qty":2,"maker":false,"ts":%d}`, place(1, ts+1000), buy.OrderID, ts+1000),
			fmt.Sprintf(`{"type":"order","channel":"orders","symbol":"BTC-USD","place":%q,"order":{"order_id":%d,"symbol":"BTC-USD","client_id":"","side":"buy","type":"limit","tif":"gtc","price":100,"qty":2,"filled_qty":2,"remaining_qty":0,"amends":0,"status":"filled","reason":"","ts":%d},"ts":%d}`, place(2, ts+1000, ts+1000), buy.OrderID, ts+1000, ts+1000),
			`{"type":"halted","channel":"orders","symbol":"ETH-USD"}`,
			`{"type":"resumed","channel":"orders","symbol":"ETH-USD"}`,
		}},
	} {
		for i, want := range c.want {
			if _, got := readOwn(t, c.conn); got != want {
				t.Errorf("message %d to %s\n got %s\nwant %s", i+1, c.who, got, want)
			}
		}
	}

	// Who begins now is told where that is, and who comes back with a place
	// the engine does not know is told where to go on.
	now, ack := env.own(t, env.key, "")
	if want := place(2, ts+1000, ts+2000); len(ack.After) != 1 || ack.After[btc] != want {
		t.Errorf("subscribed gives the places %v, want %s", ack.After, want)
	}
	writeMsg(t, now, `{"op":"unsubscribe","channels":["orders"]}`)
	if _, got := readOwn(t, now); got != `{"type":"unsubscribed","channel":"orders"}` {
		t.Errorf("after unsubscribe: %s", got)
	}
	back, _ := env.own(t, env.key, `,"after":{"BTC-USD":"2:7"}`)
	if _, got := readOwn(t, back); got != fmt.Sprintf(`{"type":"reset","channel":"orders","symbol":"BTC-USD","place":%q,"reason":"unknown_place"}`, place(2, ts+1000, ts+2000)) {
		t.Errorf("back with another history: %s", got)
	}
	back, _ = env.own(t, env.key, `,"after":{"ETH-USD":"2:7"}`)
	for range 3 { // two events of BTC-USD, and the reset, in either order
		if m, got := readOwn(t, back); m.Type == "reset" && got != `{"type":"reset","channel":"orders","symbol":"ETH-USD","reason":"unknown_place"}` {
			t.Errorf("back with a place on a symbol without events: %s", got)
		}
	}
}

// TestOrdersChannelAmends: what an amended order trades counts from its first
// fill on, also as the taker of its amend, and an amend to no more than that
// ends it with the reason amended. A stream that is there and one that comes
// later tell the same.
func TestOrdersChannelAmends(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	live, _ := env.own(t, env.key, "")
	id := env.place(t, limitOrder("sell", 100, 5)).Order.OrderID
	env.postAs(t, env.other, limitOrder("buy", 100, 2))
	env.postAs(t, env.other, limitOrder("buy", 98, 3))
	for i, a := range []string{`{"price":98,"qty":9,"amend":1}`, `{"price":98,"qty":5,"amend":2}`} {
		if res := env.do(t, "PATCH", orderPath(id), a); res.status != http.StatusOK {
			t.Fatalf("amend %d: %d %s", i+1, res.status, res.body)
		}
	}
	later, _ := env.own(t, env.key, `,"after":{}`)
	for name, conn := range map[string]*websocket.Conn{"live": live, "later": later} {
		for i, want := range []string{
			`"fill" 1: 2 at 100, 2 filled, maker true`,
			`"fill" 2: 3 at 98, 5 filled, maker false`,
			`"order": canceled, "amended", 5 of 9 filled, 0 left, 2 amends`,
		} {
			m, raw := readOwn(t, conn)
			got := fmt.Sprintf("%q %d: %d at %d, %d filled, maker %v", m.Type, m.TradeID, m.Qty, m.Price, m.FilledQty, m.Maker)
			if o := m.Order; m.Type == "order" {
				got = fmt.Sprintf("%q: %s, %q, %d of %d filled, %d left, %d amends", m.Type, o.Status, o.Reason, o.FilledQty, o.Qty, o.RemainingQty, o.Amends)
			}
			if got != want {
				t.Errorf("%s, message %d: %s, want %s; it is %s", name, i+1, got, want, raw)
			}
		}
	}
}

// TestOrdersChannelNeedsAKey: without a key the channel is refused and the
// others work. A handshake with a key that is not a trading one is refused,
// the operator's too.
func TestOrdersChannelNeedsAKey(t *testing.T) {
	env := newEnv(t, envConfig{})
	ws := env.stream(t)
	ws.send(t, `{"op":"subscribe","channels":["orders","trades:BTC-USD"]}`)
	if m := ws.errorMsg(t); m.Code != "unauthorized" {
		t.Errorf("orders without a key: %s", m.raw)
	}
	ws.control(t, "subscribed", tradesBTC)
	for _, key := range []auth.Key{auth.NewKey(), env.opsKey} {
		if _, res, err := env.dialAs(t.Context(), key); err == nil || res == nil || res.StatusCode != http.StatusUnauthorized {
			t.Errorf("a handshake with a key that trades for nobody: %v, %v", res, err)
		}
	}
}

// TestOrdersChannelErrors: what a client can get wrong is answered with an
// error and changes nothing.
func TestOrdersChannelErrors(t *testing.T) {
	env := newEnv(t, envConfig{})
	conn, _ := env.own(t, env.key, "")
	for _, c := range []struct{ msg, code string }{
		{`{"op":"subscribe","channels":["orders"]}`, "already_subscribed"},
		{`{"op":"unsubscribe","channels":["orders"]}`, ""},
		{`{"op":"unsubscribe","channels":["orders"]}`, "not_subscribed"},
		{`{"op":"subscribe","channels":["orders"],"after":null}`, "invalid_after"}, // not from now on
		{`{"op":"subscribe","channels":["orders"],"after":{"BTC-USD":17}}`, "invalid_after"},
		{`{"op":"subscribe","channels":["orders"],"after":{"BTC-USD":"17"}}`, "invalid_after"},
		{`{"op":"subscribe","channels":["orders"],"after":{"BTC-USD":""}}`, "invalid_after"},
		{`{"op":"subscribe","channels":["orders"],"after":{}}`, ""},
	} {
		writeMsg(t, conn, c.msg)
		if m, raw := readOwn(t, conn); m.Code != c.code || (c.code == "") == (m.Type == "error") {
			t.Errorf("%s: %s, want the code %q", c.msg, raw, c.code)
		}
	}
}

// TestCancelOnDisconnect: the open orders of an account go when its last
// stream that asked for it ends, whichever way that is, and stay when the
// client unsubscribes first. A stream of another account changes nothing.
func TestCancelOnDisconnect(t *testing.T) {
	const timeout = 400 * time.Millisecond
	ask := `,"cancel_on_disconnect":true`
	for _, c := range []struct {
		name   string
		end    func(t *testing.T, env *testEnv, conn *websocket.Conn)
		left   int
		reason string // of the disconnect in the metrics
	}{
		{"the connection is cut", func(_ *testing.T, _ *testEnv, conn *websocket.Conn) { _ = conn.CloseNow() }, 0, "client"},
		{"the client closes", func(_ *testing.T, _ *testEnv, conn *websocket.Conn) {
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}, 0, "client"},
		{"the network stalls", func(*testing.T, *testEnv, *websocket.Conn) {
			// Nobody reads, so no ping is answered, and TCP says nothing.
		}, 0, "no_pong"},
		{"the server shuts down", func(t *testing.T, env *testEnv, conn *websocket.Conn) {
			conn.CloseRead(t.Context()) // answers the close
			env.srv.CloseStreams()
		}, 0, "shutdown"},
		{"the client unsubscribes", func(t *testing.T, _ *testEnv, conn *websocket.Conn) {
			writeMsg(t, conn, `{"op":"unsubscribe","channels":["orders"]}`)
			for m := (ownMsg{}); m.Type != "unsubscribed"; m, _ = readOwn(t, conn) {
				continue
			}
			_ = conn.CloseNow()
		}, 2, "client"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newEnv(t, envConfig{writeTimeout: timeout})
			env.place(t, limitOrder("buy", 100, 1))
			env.place(t, limitOrder("buy", 101, 1).with("symbol", eth))
			env.postAs(t, env.other, limitOrder("buy", 99, 1))
			first, ack := env.own(t, env.key, ask)
			if !ack.CancelOnDisconnect {
				t.Fatalf("subscribed %+v does not say that the cancels are on", ack)
			}
			second, _ := env.own(t, env.key, ask)
			other, _ := env.own(t, env.other, "")
			reading := second.CloseRead(t.Context()) // answers the pings
			other.CloseRead(t.Context())
			_ = other.CloseNow()
			_ = first.CloseNow()
			// The second stream lives on through several pings, and as long
			// as it does the orders stay.
			time.Sleep(3 * timeout)
			if n := env.openCount(t, env.key); n != 2 || reading.Err() != nil {
				t.Fatalf("%d orders open while a second stream is, want 2; it ended with %v", n, reading.Err())
			}
			last, _ := env.own(t, env.key, ask)
			_ = second.CloseNow()
			await := func(done func() bool) {
				for deadline := time.Now().Add(waitFor); !done() && time.Now().Before(deadline); {
					time.Sleep(5 * time.Millisecond)
				}
			}
			await(func() bool { return env.metrics(t).value("matching_engine_ws_connections") == 1 })
			ended := env.metrics(t).value("matching_engine_ws_disconnects_total", "reason", c.reason)
			c.end(t, env, last)
			await(func() bool { return env.openCount(t, env.key) == c.left })
			await(func() bool {
				return env.metrics(t).value("matching_engine_ws_disconnects_total", "reason", c.reason) > ended
			})
			expectDisconnects(t, env, c.reason, ended+1)
			if c.left > 0 {
				time.Sleep(timeout) // nothing cancels them later either
			}
			if n, others := env.openCount(t, env.key), env.openCount(t, env.other); n != c.left || others != 1 {
				t.Errorf("%d orders open, and %d of the other account; want %d and 1", n, others, c.left)
			}
		})
	}
}

// ownClient follows docs/API.md: it knows its orders by their IDs and keeps
// how much of each is filled.
type ownClient struct {
	mu     sync.Mutex
	orders map[uint64]*ownOrder
}

type ownOrder struct {
	side   string
	filled int64
	ended  bool
}

// set notes what a message or an answer says of an order. They can come in
// another order than they were made, so filled never goes back.
func (c *ownClient) set(id uint64, side string, filled int64, ended bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.orders[id]
	if o == nil {
		o = &ownOrder{side: side}
		c.orders[id] = o
	}
	o.filled = max(o.filled, filled)
	o.ended = o.ended || ended
}

func (c *ownClient) learn(o orderStatus) {
	c.set(o.OrderID, o.Side, o.FilledQty, o.Status != "open")
}

// catchUp is what a client does after a reset, or when it begins: it reads
// its open orders, and each one it holds as open that is not among them.
func (c *ownClient) catchUp(t *testing.T, env *testEnv) {
	listed := map[uint64]bool{}
	c.mu.Lock()
	var held []uint64
	for id, o := range c.orders {
		if !o.ended {
			held = append(held, id)
		}
	}
	c.mu.Unlock()
	for _, o := range env.openOrders(t, "Bearer "+env.key.String(), "?limit=1000") {
		listed[o.OrderID] = true
		c.learn(o)
	}
	for _, id := range held {
		if !listed[id] {
			c.learn(env.getOrder(t, id))
		}
	}
}

// TestPositionAfterResets: two accounts trade without a pause while a client
// of the first one begins anew or meets a reset 1,000 times, and reads its
// orders each time as docs/API.md says. In the end what it holds as filled of
// each order is what the operator's trades add up to, and so its position. So
// was what each fill said on the way.
func TestPositionAfterResets(t *testing.T) {
	const joins = 1000
	env := newEnv(t, envConfig{noSelfTrade: true})
	c := &ownClient{orders: map[uint64]*ownOrder{}}
	stop := make(chan struct{})
	var traders sync.WaitGroup
	for i, key := range []auth.Key{env.key, env.key, env.other, env.other} {
		r := rand.New(rand.NewPCG(uint64(i), 0x90))
		traders.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				o := limitOrder([]string{"buy", "sell"}[r.IntN(2)], 98+r.Int64N(5), 1+r.Int64N(5))
				if r.IntN(2) == 0 { // or so many come to rest that their list takes long
					o = marketOrder(o["side"].(string), 1+r.Int64N(5))
				}
				res, err := env.sendAs("Bearer "+key.String(), http.MethodPost, "/v1/orders", o.body())
				var reply orderReply
				if err == nil {
					err = json.Unmarshal(res.body, &reply)
				}
				if err != nil || res.status != http.StatusOK {
					t.Errorf("POST: %d %s %v", res.status, res.body, err)
					return
				}
				if key == env.key {
					c.learn(reply.Order) // the stream can be ahead of the answer
				}
				time.Sleep(time.Millisecond) // or the client reads finished orders most of the time
			}
		})
	}
	messages, resets := 0, 0
	said := map[uint64]int64{} // the filled quantity in the fill of each trade
	r := rand.New(rand.NewPCG(9, 9))
	follow := func(fields string, until func(ownMsg) bool) {
		conn, _, err := env.dialAs(t.Context(), env.key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.CloseNow() }()
		writeMsg(t, conn, `{"op":"subscribe","channels":["orders"]`+fields+`}`)
		for m := (ownMsg{}); ; {
			m, _ = readOwn(t, conn)
			messages++
			switch m.Type {
			case "subscribed":
				if fields == "" {
					c.catchUp(t, env)
				}
			case "reset":
				resets++
				c.catchUp(t, env)
			case "fill":
				c.set(m.OrderID, m.Side, m.FilledQty, false)
				said[m.TradeID] = m.FilledQty
			case "order":
				c.learn(m.Order)
			}
			if until(m) {
				return
			}
		}
	}
	for n := range joins {
		fields, more := "", r.IntN(4)
		if n%2 == 0 {
			fields = `,"after":{"BTC-USD":"3:3"}` // of another history
		}
		follow(fields, func(m ownMsg) bool {
			if m.Type == "fill" || m.Type == "order" {
				more--
			}
			return more < 0
		})
	}
	// After the last join the client reads its orders once, while they trade,
	// and has only the messages from then on.
	more, last := 1000, ""
	follow("", func(m ownMsg) bool {
		if more--; more == 0 {
			close(stop)
			traders.Wait()
			f, err := env.eng.Follow(t.Context(), engine.Account(1), nil, false)
			if err != nil {
				t.Fatal(err)
			}
			places, _ := f.Places()
			last = fmt.Sprintf("%d:%d", places[btc].N, places[btc].Sum)
		}
		return m.Place == last && last != ""
	})
	if resets < joins/2 {
		t.Fatalf("%d resets, want one in every second of %d joins", resets, joins)
	}

	filled, position := map[uint64]int64{}, int64(0)
	trades := 0
	for after := uint64(0); ; {
		page := env.settledTrades(t, fmt.Sprintf("?after=%d&limit=1000", after))
		for _, tr := range page.Trades {
			id, bought := tr.TakerOrderID, tr.TakerSide == "buy"
			if tr.MakerAccount == 1 {
				id, bought = tr.MakerOrderID, !bought
			}
			filled[id] += tr.Qty
			if got, told := said[tr.TradeID]; told && got != filled[id] {
				t.Errorf("the fill of trade %d says that %d of order %d is filled, the operator's trades make %d", tr.TradeID, got, id, filled[id])
			}
			if position += tr.Qty; !bought {
				position -= 2 * tr.Qty
			}
			after = tr.TradeID
			trades++
		}
		if after == page.LastTradeID {
			break
		}
	}
	got := int64(0)
	for id, o := range c.orders {
		if o.filled != filled[id] {
			t.Errorf("the client holds %d of order %d as filled, the operator's trades make %d", o.filled, id, filled[id])
		}
		delete(filled, id)
		if o.side == "buy" {
			got += o.filled
		} else {
			got -= o.filled
		}
	}
	if len(filled) > 0 || got != position {
		t.Errorf("position %d, the operator's trades make %d; %d orders that traded are unknown to the client", got, position, len(filled))
	}
	t.Logf("%d trades of %d orders, %d messages, %d resets", trades, len(c.orders), messages, resets)
}

// TestManyPlaces: a client can come back with a place on each of 10,000
// symbols, which is more than the 4 KB that a client without a key may send.
func TestManyPlaces(t *testing.T) {
	env := newEnv(t, envConfig{})
	places := map[string]string{}
	for i := range 10_000 {
		places[fmt.Sprintf("GONE-%027d", i)] = "18446744073709551615:18446744073709551615"
	}
	b, err := json.Marshal(places)
	if err != nil {
		t.Fatal(err)
	}
	conn, _ := env.own(t, env.key, `,"after":`+string(b))
	for range places {
		if m, raw := readOwn(t, conn); m.Type != "reset" || m.Reason != "unknown_symbol" || !strings.HasPrefix(m.Symbol, "GONE-") {
			t.Fatalf("%s, want a reset for each symbol that is not served", raw)
		}
	}
	plain := env.dial(t)
	writeMsg(t, plain, `{"op":"subscribe","after":`+string(b)+`}`)
	var closed websocket.CloseError
	if _, _, err := plain.Read(t.Context()); !errors.As(err, &closed) || closed.Code != websocket.StatusMessageTooBig {
		t.Errorf("the same without a key: %v, want the code 1009", err)
	}
}
