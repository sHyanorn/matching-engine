package api_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// TestAmendReplies: the replies to amends that keep the place, that queue the
// order again, that trade, that change nothing and that end the order, field
// by field, and what /metrics counts of them.
func TestAmendReplies(t *testing.T) {
	env := newEnv(t, envConfig{})
	ask := env.place(t, limitOrder("sell", 105, 2)).Order.OrderID
	o := env.place(t, limitOrder("buy", 100, 5).with("client_id", "c-1")).Order
	id := o.OrderID
	if o.Amends != 0 {
		t.Errorf("a new order has %d amends", o.Amends)
	}
	want := o
	status := func(r orderReply, edit func(*orderStatus)) {
		t.Helper()
		edit(&want)
		checkStatus(t, r.Order, want)
		checkStatus(t, env.getOrder(t, id), want)
	}

	r := env.amend(t, id, 100, 4, 1)
	status(r, func(o *orderStatus) { o.Qty, o.RemainingQty, o.Amends = 4, 4, 1 })
	checkEvents(t, r, 5, 0, event{Type: "amended", OrderID: id, Side: "buy", Price: 100, Qty: 4, Remaining: 4, LevelSide: "buy", LevelQty: 4, LevelOrders: 1})

	r = env.amend(t, id, 100, 4, 1) // sent again
	status(r, func(*orderStatus) {})
	checkEvents(t, r, 0, 1)

	r = env.amend(t, id, 105, 9, 2)
	status(r, func(o *orderStatus) { o.Price, o.Qty, o.FilledQty, o.RemainingQty, o.Amends = 105, 9, 2, 7, 2 })
	checkEvents(t, r, 6, 0,
		event{Type: "amended", OrderID: id, Side: "buy", Price: 105, Qty: 9, Remaining: 9, Requeued: true},
		event{Type: "dequeued", OrderID: id, Side: "buy", Price: 100, Qty: 4, LevelSide: "buy"},
		event{Type: "trade", OrderID: id, MakerID: ask, Side: "buy", Price: 105, Qty: 2, LevelSide: "sell"},
		event{Type: "rested", OrderID: id, Side: "buy", Price: 105, Qty: 7, LevelSide: "buy", LevelQty: 7, LevelOrders: 1},
	)
	r = env.amend(t, id, 105, 8, 3)
	checkEvents(t, r, 10, 0, event{Type: "amended", OrderID: id, Side: "buy", Price: 105, Qty: 8, Remaining: 6, LevelSide: "buy", LevelQty: 6, LevelOrders: 1})

	r = env.amend(t, id, 105, 2, 4)
	status(r, func(o *orderStatus) {
		o.Qty, o.RemainingQty, o.Amends, o.Status, o.Reason = 8, 0, 4, "canceled", "amended"
	})
	checkEvents(t, r, 11, 0, event{Type: "canceled", OrderID: id, Side: "buy", Price: 105, Qty: 6, Reason: "amended", LevelSide: "buy"})
	r = env.amend(t, id, 105, 2, 4)
	status(r, func(*orderStatus) {})

	m := env.metrics(t)
	if trades, done, again := m.value("matching_engine_trades_total", "symbol", btc), m.value("matching_engine_amends_total", "symbol", btc, "result", "amended"),
		m.value("matching_engine_amends_total", "symbol", btc, "result", "retried"); trades != 1 || done != 4 || again != 2 {
		t.Errorf("counted %v trades, %v amends and %v sent again, want 1, 4 and 2", trades, done, again)
	}
}

// TestHeldAmend: an amend to a price that trades is held up on its way, and the
// client sends another one with the same number on a second connection, for
// what the order has. That one is answered, so the first is stale when it
// arrives (D126).
func TestHeldAmend(t *testing.T) {
	env := newEnv(t, envConfig{})
	env.postAs(t, env.other, limitOrder("sell", 85, 10))
	want := env.place(t, limitOrder("buy", 80, 10)).Order
	id := want.OrderID

	conn, err := net.Dial("tcp", env.http.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(waitFor)); err != nil {
		t.Fatal(err)
	}
	body := amendBody(85, 10, 1)
	last := len(body) - 1
	if _, err := fmt.Fprintf(conn, "PATCH %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s", orderPath(id), env.key, len(body), body[:last]); err != nil {
		t.Fatal(err)
	}

	r := env.amend(t, id, 80, 10, 1)
	want.Amends = 1
	checkStatus(t, r.Order, want)
	checkEvents(t, r, 0, 1)

	if _, err := io.WriteString(conn, body[last:]); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	expectError(t, httpResult{resp.StatusCode, resp.Header, answer}, http.StatusConflict, "amend_stale")
	checkStatus(t, env.getOrder(t, id), want)
}

// TestAmendErrors: the errors of an amend. None of them changes the order.
func TestAmendErrors(t *testing.T) {
	env := newEnv(t, envConfig{})
	id := env.place(t, limitOrder("buy", 100, 5)).Order.OrderID
	done := env.place(t, limitOrder("buy", 99, 5)).Order.OrderID
	env.cancel(t, done)
	env.place(t, limitOrder("sell", 105, 5))
	post := env.place(t, limitOrder("buy", 100, 5).with("tif", "post_only")).Order.OrderID
	env.amend(t, id, 100, 4, 1)
	before, book := env.getOrder(t, id), env.book(t, btc, "")
	for _, tc := range []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"the number before", orderPath(id), amendBody(101, 4, 1), http.StatusConflict, "amend_stale"},
		{"a number too far", orderPath(id), amendBody(101, 4, 3), http.StatusConflict, "amend_stale"},
		{"no number", orderPath(id), `{"price":101,"qty":4}`, http.StatusConflict, "amend_stale"},
		{"no price", orderPath(id), `{"qty":4,"amend":2}`, http.StatusBadRequest, "invalid_price"},
		{"no quantity", orderPath(id), `{"price":101,"amend":2}`, http.StatusBadRequest, "invalid_qty"},
		{"a price with a fraction", orderPath(id), `{"price":101.5,"qty":4,"amend":2}`, http.StatusBadRequest, "bad_request"},
		{"a negative number", orderPath(id), `{"price":101,"qty":4,"amend":-1}`, http.StatusBadRequest, "bad_request"},
		{"another field", orderPath(id), `{"price":101,"qty":4,"amend":2,"side":"sell"}`, http.StatusBadRequest, "bad_request"},
		{"no body", orderPath(id), ``, http.StatusBadRequest, "bad_request"},
		{"an ID that is none", "/v1/orders/x", amendBody(101, 4, 2), http.StatusBadRequest, "invalid_order_id"},
		{"an order never issued", orderPath(999 << 16), amendBody(101, 4, 1), http.StatusNotFound, "unknown_order"},
		{"a finished order", orderPath(done), amendBody(101, 4, 1), http.StatusConflict, "order_finished"},
		{"a post-only order to a price that trades", orderPath(post), amendBody(105, 5, 1), http.StatusConflict, "would_trade"},
		{"the same again", orderPath(post), amendBody(105, 5, 1), http.StatusConflict, "would_trade"},
		{"its number with another price", orderPath(post), amendBody(101, 5, 1), http.StatusConflict, "amend_stale"},
	} {
		t.Run(tc.name, func(t *testing.T) { expectError(t, env.do(t, "PATCH", tc.path, tc.body), tc.status, tc.code) })
	}
	checkStatus(t, env.getOrder(t, id), before)
	after := env.book(t, btc, "")
	checkLevels(t, "bids", after.Bids, book.Bids)
	checkLevels(t, "asks", after.Asks, book.Asks)
	m := env.metrics(t)
	for result, want := range map[string]float64{
		"amended": 1, "rejected": 2, "stale": 4, "invalid": 2, "finished": 1, "unknown": 0, "retried": 0, "halted": 0, "busy": 0, "failed": 0,
	} {
		if got := m.value("matching_engine_amends_total", "symbol", btc, "result", result); got != want {
			t.Errorf("%v amends counted as %s, want %v", got, result, want)
		}
	}
}

// TestPostOnlyReplies: a post_only order that would trade is answered as a
// FOK order that cannot fill, and one that would not rests.
func TestPostOnlyReplies(t *testing.T) {
	env := newEnv(t, envConfig{})
	env.place(t, limitOrder("sell", 105, 2))
	r := env.place(t, limitOrder("buy", 105, 5).with("tif", "post_only"))
	if o := r.Order; o.Status != "rejected" || o.Reason != "would_trade" || o.TIF != "post_only" || o.FilledQty != 0 {
		t.Errorf("one that would trade: %+v", o)
	}
	checkEvents(t, r, 3, 0, event{Type: "rejected", OrderID: r.Order.OrderID, Reason: "would_trade"})
	r = env.place(t, limitOrder("buy", 104, 5).with("tif", "post_only"))
	if o := r.Order; o.Status != "open" || o.TIF != "post_only" || o.RemainingQty != 5 {
		t.Errorf("one that would not: %+v", o)
	}
	expectError(t, env.do(t, "POST", "/v1/orders", marketOrder("buy", 5).with("tif", "post_only").body()), http.StatusBadRequest, "market_gtc")
}
