package api_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// reload has the engine read its keys file again, with lines in it.
func (e *testEnv) reload(t *testing.T, lines ...string) httpResult {
	t.Helper()
	writeKeys(t, e.keys, lines...)
	return e.operator(t, http.MethodPost, "/v1/operator/reload-keys", "")
}

// expectStatus sends an authorized GET /v1/orders with key.
func (e *testEnv) expectStatus(t *testing.T, key auth.Key, status int) {
	t.Helper()
	if res, err := e.sendAs("Bearer "+key.String(), http.MethodGet, "/v1/orders", ""); err != nil || res.status != status {
		t.Errorf("GET /v1/orders: %d, %v; want %d", res.status, err, status)
	}
}

// TestReloadKeys: a reload answers what it changed, a file that is refused
// changes nothing, and neither the answer nor the log has a key or its hash.
func TestReloadKeys(t *testing.T) {
	var log bytes.Buffer
	env := newEnv(t, envConfig{logger: slog.New(slog.NewJSONHandler(&log, nil))})
	carol, nextOps := auth.NewKey(), auth.NewKey()
	ops, first := auth.Line(auth.Operator, env.opsKey), auth.Line(1, env.key)
	env.place(t, limitOrder("buy", 50, 1))

	res := env.reload(t, ops, first, auth.Line(3, carol))
	if want := `{"keys":3,"added":1,"removed":1,"accounts_without_key":[]}`; res.status != http.StatusOK || strings.TrimSpace(string(res.body)) != want {
		t.Errorf("reload: %d %s, want %s", res.status, res.body, want)
	}
	env.expectStatus(t, carol, http.StatusOK)
	env.expectStatus(t, env.other, http.StatusUnauthorized)
	res = env.operator(t, http.MethodPost, "/v1/operator/reload-keys", "")
	if want := `{"keys":3,"added":0,"removed":0,"accounts_without_key":[]}`; strings.TrimSpace(string(res.body)) != want {
		t.Errorf("the same file again: %s, want %s", res.body, want)
	}

	line := auth.Line(2, env.other)
	expectError(t, env.reload(t, ops, line[:30]), http.StatusConflict, "keys_refused")
	expectError(t, env.reload(t, ops, line[2:]+" 2"), http.StatusConflict, "keys_refused")
	expectError(t, env.reload(t, first), http.StatusConflict, "keys_refused")
	env.expectStatus(t, env.key, http.StatusOK)
	env.expectStatus(t, carol, http.StatusOK)

	// The operator's own key opens the reload that removes it.
	if res := env.reload(t, auth.Line(auth.Operator, nextOps), first); res.status != http.StatusOK {
		t.Fatalf("reload with the operator's old key: %d %s", res.status, res.body)
	}
	expectError(t, env.operator(t, http.MethodPost, "/v1/operator/reload-keys", ""), http.StatusUnauthorized, "unauthorized")

	for _, key := range []auth.Key{env.key, env.other, env.opsKey, carol, nextOps} {
		if hash := strings.Fields(auth.Line(1, key))[1]; strings.Contains(log.String(), key.String()[:8]) || strings.Contains(log.String(), hash[:8]) {
			t.Errorf("the log has a key or its hash: %s", log.String())
		}
	}
	if n := strings.Count(log.String(), `"level":"ERROR"`); n != 3 {
		t.Errorf("the log has %d errors, want one for each refused file: %s", n, log.String())
	}
}

// TestReloadNamesAccountsWithOrders: each reload names the accounts that have an
// open or a parked order on any symbol and no key, for as long as that is so,
// and no other account.
func TestReloadNamesAccountsWithOrders(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	parks, traded := auth.NewKey(), auth.NewKey()
	ops, first, second := auth.Line(auth.Operator, env.opsKey), auth.Line(1, env.key), auth.Line(2, env.other)
	expect := func(want string, lines ...string) {
		t.Helper()
		if res := env.reload(t, append(lines, ops)...); !strings.Contains(string(res.body), `"accounts_without_key":`+want+`}`) {
			t.Errorf("reload: %d %s, want the accounts %s", res.status, res.body, want)
		}
	}
	expect("[]", first, second, auth.Line(3, traded), auth.Line(4, parks))
	env.place(t, limitOrder("buy", 50, 1))
	env.postAs(t, env.other, limitOrder("sell", 100, 2))
	env.postAs(t, traded, limitOrder("buy", 100, 1)) // and has none left
	stop := env.postAs(t, parks, marketOrder("buy", 1).with("symbol", eth).with("stop_price", 200)).Order.OrderID

	expect("[2,4]", first)
	expect("[2,4]", first)
	expect("[2]", first, auth.Line(4, parks))
	env.as(t, parks, http.MethodDelete, orderPath(stop), "")
	expect("[2]", first)
	env.operator(t, http.MethodPost, "/v1/operator/cancel", `{"account":2}`)
	expect("[]", first)
}

// TestRemovedKeyEndsItsStreams: the streams whose handshake presented a
// removed key end, and no others. That is a break as any other to an account
// that asked for its orders to be canceled then: they go with the last stream
// that asked.
func TestRemovedKeyEndsItsStreams(t *testing.T) {
	const ask = `,"cancel_on_disconnect":true`
	env := newEnv(t, envConfig{})
	spare, quiet := auth.NewKey(), auth.NewKey()
	rest := []string{auth.Line(auth.Operator, env.opsKey), auth.Line(1, quiet)}
	env.reload(t, append(rest, auth.Line(1, env.key), auth.Line(1, spare))...)
	env.postAs(t, quiet, limitOrder("buy", 100, 1))
	leaked, _ := env.own(t, env.key, ask)
	safe, _ := env.own(t, spare, ask)
	public := env.stream(t)

	if res := env.reload(t, append(rest, auth.Line(1, spare))...); res.status != http.StatusOK {
		t.Fatalf("reload: %d %s", res.status, res.body)
	}
	requireClose(t, closedWith(t, leaked), websocket.StatusPolicyViolation, "key removed")
	if n := env.openCount(t, quiet); n != 1 {
		t.Errorf("%d orders open while the other stream is, want 1", n)
	}

	if res := env.reload(t, rest...); res.status != http.StatusOK {
		t.Fatalf("reload: %d %s", res.status, res.body)
	}
	requireClose(t, closedWith(t, safe), websocket.StatusPolicyViolation, "key removed")
	for deadline := time.Now().Add(waitFor); env.openCount(t, quiet) != 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the orders are open after the last stream that asked has ended")
		}
	}
	public.send(t, `{"op":"subscribe","channels":["trades:`+btc+`"]}`)
	public.control(t, "subscribed", "trades:"+btc)
	expectDisconnects(t, env, "key_removed", 2)
}

// TestRemovedKeyBreaksBeforeTheAnswer: the orders that go because the stream of
// a removed key has broken are gone when the reload answers. An order that is
// placed after the answer stays.
func TestRemovedKeyBreaksBeforeTheAnswer(t *testing.T) {
	env := newEnv(t, envConfig{})
	next := auth.NewKey()
	stay := []string{auth.Line(auth.Operator, env.opsKey), auth.Line(1, next)}
	for range 5 {
		leaked := auth.NewKey()
		env.reload(t, append(stay, auth.Line(1, leaked))...)
		for range 1000 { // more than a break cancels in the time of one request
			o := engine.NewOrder{Account: 1, Symbol: btc, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}
			if _, err := env.eng.PlaceOrder(t.Context(), o); err != nil {
				t.Fatal(err)
			}
		}
		env.own(t, leaked, `,"cancel_on_disconnect":true`)
		if res := env.reload(t, stay...); res.status != http.StatusOK {
			t.Fatalf("reload: %d %s", res.status, res.body)
		}
		kept := env.postAs(t, next, limitOrder("buy", 100, 1)).Order.OrderID
		if n := env.openCount(t, next); n != 1 {
			t.Fatalf("%d orders open after the answer, want only the one placed since", n)
		}
		time.Sleep(20 * time.Millisecond)
		if st := env.getAs(t, next, kept); st.Status != "open" {
			t.Fatalf("the order placed after the answer is %s", st.Status)
		}
		env.operator(t, http.MethodPost, "/v1/operator/cancel", `{"account":1}`)
	}
}

func (e *testEnv) getAs(t *testing.T, key auth.Key, id uint64) (st orderStatus) {
	t.Helper()
	res, err := e.sendAs("Bearer "+key.String(), http.MethodGet, orderPath(id), "")
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("GET order %d: %d %s, %v", id, res.status, res.body, err)
	}
	decodeStrict(t, res.body, &st)
	return st
}

// TestRemovedKeyOnAStalledStream: a client that takes nothing keeps its
// connection for as long as a write may take, also after its key is removed.
// What it sends in that time does nothing. A second reader of this version
// had it cancel the orders that the account placed with its new key.
func TestRemovedKeyOnAStalledStream(t *testing.T) {
	for _, c := range []struct {
		unread int    // messages of 60 KB
		reason string // of the end of the connection
	}{
		{8, "key_removed"},
		{30, "slow_consumer_bytes"}, // it was closing already when the key was removed
	} {
		t.Run(c.reason, func(t *testing.T) { removedKeyOnAStalledStream(t, c.unread, c.reason) })
	}
}

func removedKeyOnAStalledStream(t *testing.T, unread int, reason string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	env := newEnv(t, envConfig{listener: shortBuffers{ln}, writeTimeout: 2 * time.Second})
	next := auth.NewKey()
	conn, _, err := websocket.Dial(t.Context(), env.streamURL(), &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err == nil {
				err = c.(*net.TCPConn).SetReadBuffer(4096)
			}
			return c, err
		}}},
		HTTPHeader: http.Header{"Authorization": {"Bearer " + env.key.String()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	for range unread { // the answer to each repeats it, and nobody reads
		writeMsg(t, conn, `{"op":"`+strings.Repeat("x", 60_000)+`"}`)
	}
	time.Sleep(100 * time.Millisecond)
	for deadline := time.Now().Add(waitFor); reason != "key_removed" && env.metrics(t).value("matching_engine_ws_disconnects_total", "reason", reason) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the connection is not closing for %s", reason)
		}
	}
	if res := env.reload(t, auth.Line(auth.Operator, env.opsKey), auth.Line(1, next)); res.status != http.StatusOK {
		t.Fatalf("reload: %d %s", res.status, res.body)
	}
	for range 5 {
		env.postAs(t, next, limitOrder("buy", 100, 1))
	}
	for i := range 10 {
		for _, msg := range []string{
			`{"op":"subscribe","channels":["orders"],"after":{},"cancel_on_disconnect":true}`,
			`{"op":"unsubscribe","channels":["orders"]}`,
		} {
			if err := conn.Write(t.Context(), websocket.MessageText, []byte(msg)); err != nil && i == 0 {
				t.Fatalf("the connection has ended at once, so this tests nothing: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if n := env.openCount(t, next); n != 5 {
			t.Fatalf("%d orders open, want the 5 that the new key has placed", n)
		}
	}
	expectDisconnects(t, env, reason, 1)
}

// shortBuffers has each connection take little that the client does not.
type shortBuffers struct{ net.Listener }

func (l shortBuffers) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		err = c.(*net.TCPConn).SetWriteBuffer(4096)
	}
	return c, err
}

// closedWith returns the error with which conn ends, after what it still has.
func closedWith(t *testing.T, conn *websocket.Conn) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), waitFor)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			return err
		}
	}
}

// TestRemovedKeyOnItsWay: a request that presented its key before the reload,
// and the rest of itself after, is refused; and the reload does not wait for
// it. Nor does it wait for an operator who waits for a trade.
func TestRemovedKeyOnItsWay(t *testing.T) {
	env := newEnv(t, envConfig{})
	oldOps := env.opsKey
	env.opsKey = auth.NewKey()
	body := limitOrder("buy", 100, 1).body()
	halt := `{"symbol":"` + btc + `"}`
	slow := []*slowRequest{
		beginRequest(t, env.http.Listener.Addr(), "POST /v1/orders", env.other, body),
		beginRequest(t, env.ops.Listener.Addr(), "POST /v1/operator/halt", oldOps, halt),
	}
	writeKeys(t, env.keys, auth.Line(auth.Operator, oldOps), auth.Line(auth.Operator, env.opsKey), auth.Line(1, env.key), auth.Line(2, env.other))
	if res, err := sendTo(env.ops, "Bearer "+oldOps.String(), http.MethodPost, "/v1/operator/reload-keys", ""); err != nil || res.status != http.StatusOK {
		t.Fatalf("reload: %d %s, %v", res.status, res.body, err)
	}
	waiting := make(chan httpResult, 1)
	go func() {
		res, _ := sendTo(env.ops, "Bearer "+oldOps.String(), http.MethodGet, "/v1/operator/trades/"+btc+"?after=0&wait=60", "")
		waiting <- res
	}()
	time.Sleep(50 * time.Millisecond)

	start := time.Now()
	if res := env.reload(t, auth.Line(auth.Operator, env.opsKey), auth.Line(1, env.key)); res.status != http.StatusOK {
		t.Fatalf("reload: %d %s", res.status, res.body)
	}
	if took := time.Since(start); took > waitFor/2 {
		t.Errorf("the reload took %v", took)
	}
	for _, r := range slow {
		if status := r.finish(t); status != http.StatusUnauthorized {
			t.Errorf("%s: %d after its key was removed, want 401", r.what, status)
		}
	}
	expectError(t, receive(t, waiting, "the answer to the operator who waits"), http.StatusUnauthorized, "unauthorized")
	if bk := env.book(t, btc, ""); bk.Seq != 0 || bk.Halted {
		t.Errorf("the book is %+v, want it empty and not halted", bk)
	}
}

// slowRequest is a request whose client has sent half of the body.
type slowRequest struct {
	what string
	conn net.Conn
	rest string
}

func beginRequest(t *testing.T, addr net.Addr, what string, key auth.Key, body string) *slowRequest {
	t.Helper()
	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	head := what + " HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + key.String() + "\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n"
	if _, err := io.WriteString(conn, head+body[:5]); err != nil {
		t.Fatal(err)
	}
	return &slowRequest{what, conn, body[5:]}
}

// finish sends the rest and returns the status of the answer.
func (r *slowRequest) finish(t *testing.T) int {
	t.Helper()
	if err := r.conn.SetDeadline(time.Now().Add(waitFor)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(r.conn, r.rest); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(r.conn), nil)
	if err != nil {
		t.Fatalf("%s: %v", r.what, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}
