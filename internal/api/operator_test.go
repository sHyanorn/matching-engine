package api_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// settled is one trade as the operator gets it.
type settled struct {
	trade
	TakerAccount uint32 `json:"taker_account"`
	MakerAccount uint32 `json:"maker_account"`
}

type settledReply struct {
	Symbol        string    `json:"symbol"`
	Trades        []settled `json:"trades"`
	LastTradeID   uint64    `json:"last_trade_id"`
	OldestTradeID uint64    `json:"oldest_trade_id"`
}

func (e *testEnv) settledTrades(t *testing.T, query string) settledReply {
	t.Helper()
	res := e.operator(t, http.MethodGet, "/v1/operator/trades/"+btc+query, "")
	if res.status != http.StatusOK {
		t.Fatalf("GET operator trades%s: %d %s", query, res.status, res.body)
	}
	requireJSON(t, res)
	var r settledReply
	decodeStrict(t, res.body, &r)
	return r
}

// TestOperatorTrades: the operator gets the trades of the public route with
// both accounts, and the oldest one it can still ask for. A request that
// waits is answered with the next trade as it is made, however short the
// server's timeouts are.
func TestOperatorTrades(t *testing.T) {
	const timeout = 300 * time.Millisecond
	env := newEnv(t, envConfig{trades: 3, httpTimeout: timeout})
	if r := env.settledTrades(t, "?after=0&wait=0"); len(r.Trades) != 0 || r.LastTradeID != 0 || r.OldestTradeID != 1 {
		t.Fatalf("before the first trade: %+v", r)
	}
	// On a new connection: a client sends a GET again if a connection it has
	// used before breaks, which would hide a timeout.
	env.ops.Client().CloseIdleConnections()
	got := make(chan settledReply, 1)
	go func() { got <- env.settledTrades(t, "?after=0&wait=30") }()
	time.Sleep(2 * timeout)
	env.place(t, limitOrder("sell", 100, 5))
	res, err := env.sendAs("Bearer "+env.other.String(), http.MethodPost, "/v1/orders", limitOrder("buy", 100, 2).body())
	if err != nil {
		t.Fatal(err)
	}
	first := settled{eventTrade(tradeEvents(decodeOrderReply(t, res))[0]), 2, 1}
	if r := receive(t, got, "the answer to the waiting operator"); r.Symbol != btc || !slices.Equal(r.Trades, []settled{first}) || r.LastTradeID != 1 || r.OldestTradeID != 1 {
		t.Fatalf("the waiting operator got %+v, want %+v", r, first)
	}
	for range 4 {
		env.place(t, limitOrder("sell", 100, 1))
		env.place(t, limitOrder("buy", 100, 1))
	}
	if r := env.settledTrades(t, "?after=3&limit=1"); len(r.Trades) != 1 || r.Trades[0].TradeID != 4 || r.LastTradeID != 5 || r.OldestTradeID != 3 {
		t.Fatalf("the trade after 3 of 5, with 3 held: %+v", r)
	}
	if res := env.operator(t, http.MethodGet, "/v1/operator/trades/"+btc+"?after=1", ""); res.status != http.StatusGone || !strings.Contains(string(res.body), `"oldest_trade_id":3`) {
		t.Fatalf("trades after 1, with 3 to 5 held: %d %s, want 410 and the oldest", res.status, res.body)
	}
	for _, c := range []struct {
		path   string
		status int
		code   string
	}{
		{btc, 400, "invalid_after"},
		{btc + "?after=x", 400, "invalid_after"},
		{btc + "?after=5&wait=61", 400, "invalid_wait"},
		{btc + "?after=5&wait=-1", 400, "invalid_wait"},
		{btc + "?after=5&limit=0", 400, "invalid_limit"},
		{btc + "?after=6&wait=30", 404, "unknown_trade"},
		{"NONE?after=0", 404, "unknown_symbol"},
	} {
		expectError(t, env.operator(t, http.MethodGet, "/v1/operator/trades/"+c.path, ""), c.status, c.code)
	}
}

// TestShutdownEndsTheWaitForATrade: an operator that waits for a trade is
// answered as soon as the server begins to shut down.
func TestShutdownEndsTheWaitForATrade(t *testing.T) {
	env := newEnv(t, envConfig{})
	got := make(chan httpResult, 1)
	go func() { got <- env.operator(t, http.MethodGet, "/v1/operator/trades/"+btc+"?after=0&wait=60", "") }()
	time.Sleep(50 * time.Millisecond)
	env.srv.BeginShutdown()
	expectError(t, receive(t, got, "the answer to the waiting operator"), http.StatusServiceUnavailable, "shutting_down")
}

// operatorRoutes are requests that only the operator may make.
var operatorRoutes = []struct{ method, path, body string }{
	{http.MethodGet, "/v1/operator/trades/" + btc + "?after=0", ""},
	{http.MethodPost, "/v1/operator/cancel", `{"symbol":"BTC-USD"}`},
	{http.MethodPost, "/v1/operator/halt", `{"symbol":"BTC-USD"}`},
	{http.MethodPost, "/v1/operator/resume", `{"symbol":"BTC-USD"}`},
	{http.MethodPost, "/v1/operator/reload-keys", ""},
}

// TestTradingKeyIsNotTheOperators: the operator's routes answer 401 to a
// trading key, an unknown key and none, and are not on the API's port,
// whichever key asks. The operator's key opens no trading route.
func TestTradingKeyIsNotTheOperators(t *testing.T) {
	env := newEnv(t, envConfig{})
	id := env.place(t, limitOrder("sell", 100, 5)).Order.OrderID
	for _, r := range operatorRoutes {
		for _, authorization := range []string{"", "Bearer " + env.key.String(), "Bearer " + env.other.String(), "Bearer " + auth.NewKey().String()} {
			res, err := sendTo(env.ops, authorization, r.method, r.path, r.body)
			if err != nil {
				t.Fatal(err)
			}
			expectError(t, res, http.StatusUnauthorized, "unauthorized")
		}
		for _, key := range []auth.Key{env.key, env.opsKey} {
			res, err := env.sendAs("Bearer "+key.String(), r.method, r.path, r.body)
			if err != nil {
				t.Fatal(err)
			}
			expectError(t, res, http.StatusNotFound, "not_found")
		}
	}
	for _, r := range []struct{ method, path, body string }{
		{http.MethodPost, "/v1/orders", limitOrder("buy", 100, 5).body()},
		{http.MethodDelete, orderPath(id), ""},
		{http.MethodGet, orderPath(id), ""},
		{http.MethodGet, "/v1/orders", ""},
	} {
		res, err := env.sendAs("Bearer "+env.opsKey.String(), r.method, r.path, r.body)
		if err != nil {
			t.Fatal(err)
		}
		expectError(t, res, http.StatusUnauthorized, "unauthorized")
		expectError(t, env.operator(t, r.method, r.path, r.body), http.StatusNotFound, "not_found")
	}
	if st := env.getOrder(t, id); st.Status != "open" || st.FilledQty != 0 {
		t.Fatalf("the order is %+v after the refused requests, want it open", st)
	}
}

// TestOperatorCancel: the operator cancels the open orders of an account, of
// a symbol or of an account on a symbol, and is told how many. The owner
// finds the order canceled by the operator, and the book and its followers
// see it leave. A request that names nobody, or names an account or a
// symbol as null, cancels nothing.
func TestOperatorCancel(t *testing.T) {
	env := newEnv(t, envConfig{})
	place := func(key auth.Key, symbol string) uint64 {
		t.Helper()
		res, err := env.sendAs("Bearer "+key.String(), http.MethodPost, "/v1/orders", limitOrder("buy", 100, 5).with("symbol", symbol).body())
		if err != nil {
			t.Fatal(err)
		}
		return decodeOrderReply(t, res).Order.OrderID
	}
	mine, mineToo, others := place(env.key, btc), place(env.key, eth), place(env.other, btc)
	for _, c := range []struct {
		body   string
		status int
		code   string
	}{
		{`{}`, 400, "bad_request"},
		{`{"account":null,"symbol":"BTC-USD"}`, 400, "invalid_account"},
		{`{"account":0,"symbol":"BTC-USD"}`, 400, "invalid_account"},
		{`{"account":"1","symbol":"BTC-USD"}`, 400, "invalid_account"},
		{`{"account":4294967296}`, 400, "invalid_account"},
		{`{"account":1,"symbol":null}`, 400, "bad_request"},
		{`{"account":1,"symbol":""}`, 400, "bad_request"},
		{`{"acount":1,"symbol":"BTC-USD"}`, 400, "bad_request"},
	} {
		expectError(t, env.operator(t, http.MethodPost, "/v1/operator/cancel", c.body), c.status, c.code)
	}
	res := env.operator(t, http.MethodPost, "/v1/operator/cancel", `{"symbol":"NONE"}`)
	if res.status != http.StatusNotFound || !strings.Contains(string(res.body), `"unknown_symbol"`) || !strings.Contains(string(res.body), `"canceled":0`) {
		t.Fatalf("cancel on an unknown symbol: %d %s", res.status, res.body)
	}
	for _, id := range []uint64{mine, mineToo} {
		if st := env.getOrder(t, id); st.Status != "open" {
			t.Fatalf("order %d is %q after the refused cancels, want open", id, st.Status)
		}
	}

	ws := env.stream(t)
	ws.send(t, `{"op":"subscribe","channels":["`+bookBTC+`"]}`)
	ws.control(t, "subscribed", bookBTC)
	ws.data(t, bookBTC) // the snapshot
	cancel := func(body string, want int) {
		t.Helper()
		res := env.operator(t, http.MethodPost, "/v1/operator/cancel", body)
		var got struct {
			Canceled int `json:"canceled"`
		}
		if res.status != http.StatusOK {
			t.Fatalf("cancel %s: %d %s", body, res.status, res.body)
		}
		if decodeStrict(t, res.body, &got); got.Canceled != want {
			t.Fatalf("cancel %s: %d canceled, want %d", body, got.Canceled, want)
		}
	}
	cancel(`{"account":1,"symbol":"BTC-USD"}`, 1)
	if st := env.getOrder(t, mine); st.Status != "canceled" || st.Reason != "operator_cancel" || st.RemainingQty != 0 {
		t.Fatalf("the canceled order: %+v", st)
	}
	if m := ws.data(t, bookBTC); len(m.Changes) != 1 || m.Changes[0].Qty != 5 || m.Changes[0].Orders != 1 {
		t.Fatalf("the stream: %+v, want the level with the other account's 5 left", m)
	}
	expectError(t, env.do(t, http.MethodDelete, orderPath(mine), ""), http.StatusConflict, "order_finished")
	if st := env.getOrder(t, mineToo); st.Status != "open" {
		t.Fatalf("the order on another symbol: %+v, want it open", st)
	}
	cancel(`{"account":1}`, 1)
	cancel(`{"account":1}`, 0)
	cancel(`{"symbol":"BTC-USD"}`, 1)
	if res, err := env.sendAs("Bearer "+env.other.String(), http.MethodGet, orderPath(others), ""); err != nil || !strings.Contains(string(res.body), `"reason":"operator_cancel"`) {
		t.Fatalf("the other account's order: %s, %v", res.body, err)
	}
	if bk := env.book(t, btc, ""); len(bk.Bids) != 0 {
		t.Fatalf("the book after the cancels: %+v, want it empty", bk)
	}
	env.srv.BeginShutdown()
	if res := env.operator(t, http.MethodPost, "/v1/operator/cancel", `{"account":1}`); res.status != http.StatusServiceUnavailable {
		t.Fatalf("cancel during a shutdown: %d %s", res.status, res.body)
	}
}

// TestOperatorHalt: the operator halts a symbol. New orders on it get 409
// halted and are counted so, cancels and the other symbol go on, and the
// health check, the book and the stream say it until the operator resumes
// the symbol. The stream's messages take no seq, so that the count of data
// messages has no gap for a client that does not know them.
func TestOperatorHalt(t *testing.T) {
	env := newEnv(t, envConfig{})
	resting := env.place(t, limitOrder("sell", 100, 5)).Order.OrderID
	ws := env.stream(t)
	ws.send(t, `{"op":"subscribe","channels":["`+bookBTC+`","`+tradesBTC+`"]}`)
	for _, ch := range []string{bookBTC, tradesBTC} {
		if m := ws.control(t, "subscribed", ch); m.Halted {
			t.Fatalf("subscribed before the halt: %+v", m)
		}
	}
	seq := ws.data(t, bookBTC).Seq
	set := func(verb, want string) {
		t.Helper()
		res := env.operator(t, http.MethodPost, "/v1/operator/"+verb, `{"symbol":"BTC-USD"}`)
		if res.status != http.StatusOK || strings.TrimSpace(string(res.body)) != want {
			t.Fatalf("%s: %d %s, want %s", verb, res.status, res.body, want)
		}
	}
	set("halt", `{"symbol":"BTC-USD","halted":true}`)
	for _, ch := range []string{bookBTC, tradesBTC} {
		if m := ws.control(t, "halted", ch); m.Seq != 0 || m.BookSeq != 2 {
			t.Fatalf("halted on %s: %+v, want no seq and book_seq 2", ch, m)
		}
	}
	before := env.metrics(t)
	expectError(t, env.do(t, http.MethodPost, "/v1/orders", limitOrder("buy", 100, 5).body()), http.StatusConflict, "halted")
	env.metricsAfter(t, before, rise{"matching_engine_orders_total", []string{"symbol", btc, "result", "halted"}, 1})
	if r := env.place(t, limitOrder("buy", 100, 5).with("symbol", eth)); r.Order.Status != "open" {
		t.Fatalf("an order on the other symbol: %+v", r.Order)
	}
	if res := env.do(t, http.MethodGet, "/healthz", ""); res.status != http.StatusOK || strings.TrimSpace(string(res.body)) != `{"status":"ok","halted":["BTC-USD"]}` {
		t.Fatalf("/healthz in the halt: %d %s", res.status, res.body)
	}
	if bk := env.book(t, btc, ""); !bk.Halted || bk.Seq != 2 || len(bk.Asks) != 1 {
		t.Fatalf("the book in the halt: %+v", bk)
	}
	later := env.stream(t)
	later.send(t, `{"op":"subscribe","channels":["`+bookBTC+`"]}`)
	if m := later.control(t, "subscribed", bookBTC); !m.Halted {
		t.Fatalf("subscribed in the halt: %+v, want it to say so", m)
	}
	if r := env.cancel(t, resting); r.Order.Status != "canceled" {
		t.Fatalf("a cancel in the halt: %+v", r.Order)
	}
	if m := ws.data(t, bookBTC); m.Seq != seq+1 {
		t.Fatalf("the cancel on the stream: %+v, want seq %d", m, seq+1)
	}
	set("resume", `{"symbol":"BTC-USD","halted":false}`)
	for _, ch := range []string{bookBTC, tradesBTC} {
		if m := ws.control(t, "resumed", ch); m.BookSeq != 3 {
			t.Fatalf("resumed on %s: %+v, want book_seq 3", ch, m)
		}
	}
	expectHealth(t, env.do(t, http.MethodGet, "/healthz", ""), http.StatusOK, "ok")
	if bk := env.book(t, btc, ""); bk.Halted {
		t.Fatalf("the book after the halt: %+v", bk)
	}
	env.tradeOnce(t, 1)
	expectError(t, env.operator(t, http.MethodPost, "/v1/operator/halt", `{"symbol":"NONE"}`), http.StatusNotFound, "unknown_symbol")
	expectError(t, env.operator(t, http.MethodPost, "/v1/operator/halt", `{}`), http.StatusNotFound, "unknown_symbol")
}

// TestSelfTradeOverREST: an order that reaches one of its own account is
// canceled with the reason self_trade, after its trades with others, and the
// order it reached stays. A FOK order is rejected and trades nothing. The
// stream has the trades and the levels they changed, and no more.
func TestSelfTradeOverREST(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	if res, err := env.sendAs("Bearer "+env.other.String(), http.MethodPost, "/v1/orders", limitOrder("sell", 100, 2).body()); err != nil || res.status != http.StatusOK {
		t.Fatalf("the other account's order: %d %s, %v", res.status, res.body, err)
	}
	mine := env.place(t, limitOrder("sell", 100, 3)).Order.OrderID
	ws := env.stream(t)
	ws.send(t, `{"op":"subscribe","channels":["trades:BTC-USD","book:BTC-USD"]}`)
	ws.control(t, "subscribed", tradesBTC)
	ws.control(t, "subscribed", bookBTC)
	ws.data(t, bookBTC) // the snapshot
	fok := env.place(t, limitOrder("buy", 100, 4).with("tif", "fok"))
	if o := fok.Order; o.Status != "rejected" || o.Reason != "self_trade" || o.FilledQty != 0 || len(fok.Events) != 1 {
		t.Fatalf("the FOK order: %+v", fok)
	}
	r := env.place(t, limitOrder("buy", 100, 5))
	if o := r.Order; o.Status != "canceled" || o.Reason != "self_trade" || o.FilledQty != 2 || o.RemainingQty != 0 || len(tradeEvents(r)) != 1 {
		t.Fatalf("the order: %+v, want 2 filled and the rest canceled", r)
	}
	if m := ws.data(t, bookBTC); m.Type != "book_delta" || !slices.Equal(m.Changes, []change{{"sell", 100, 3, 1}}) {
		t.Fatalf("the stream after the order: %s, want 3 of one order left at 100", m.raw)
	}
	checkTrade(t, ws.data(t, tradesBTC), tradeEvents(r)[0])
	ws.requireNoPending(t)
	if st := env.getOrder(t, mine); st.Status != "open" || st.RemainingQty != 3 {
		t.Fatalf("the order it reached: %+v, want it open", st)
	}
}
