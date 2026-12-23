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
