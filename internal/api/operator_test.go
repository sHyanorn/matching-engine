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
