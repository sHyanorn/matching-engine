package api_test

import (
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"testing"
	"time"
)

// abandon sends a GET of path with the test's key and closes the connection
// after wait, whatever has come back.
func abandon(t *testing.T, env *testEnv, path string, wait time.Duration) {
	t.Helper()
	conn, err := redial(t.Context(), "tcp", env.http.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", path, env.key)
	time.Sleep(wait)
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0) // a reset, as from a client that is gone
	}
	if errClose := conn.Close(); err != nil || errClose != nil {
		t.Fatal(err, errClose)
	}
}

// TestClientsThatHangUp closes connections in the middle of every query,
// first while the symbol is held up, so that it runs the query after the
// request has ended, and then at random moments while orders trade. Under
// the race detector this fails if a request shares memory with a query it
// gave up. The answers after it are whole.
func TestClientsThatHangUp(t *testing.T) {
	env := newEnv(t, envConfig{})
	var id uint64
	for range 20 {
		env.tradeOnce(t, 1)
		id = env.place(t, limitOrder("buy", 50, 1)).Order.OrderID
	}
	paths := []string{"/v1/trades/BTC-USD", "/v1/trades/BTC-USD?after=0", "/v1/orders", "/v1/orders?symbol=BTC-USD&limit=5", orderPath(id), "/v1/books/BTC-USD"}
	placed := make(chan error, 1)
	place := func(o order) {
		res, err := env.send(http.MethodPost, "/v1/orders", o.body())
		if err == nil && res.status != http.StatusOK {
			err = fmt.Errorf("%d %s", res.status, res.body)
		}
		placed <- err
	}
	for _, path := range paths {
		entered, release := env.clock.Stall()
		go place(limitOrder("buy", 40, 1))
		receive(t, entered, "stalled book goroutine")
		abandon(t, env, path, 20*time.Millisecond)
		time.Sleep(30 * time.Millisecond) // the handler gives up; to wait for it would hide a race
		release()
		if err := receive(t, placed, "answer to the order"); err != nil {
			t.Fatal(err)
		}
	}

	r := rand.New(rand.NewPCG(5, 5))
	trades := env.getTrades(t, "?after=0").LastTradeID
	for i := range 300 {
		if i%2 == 0 {
			env.place(t, limitOrder("sell", 100, 1))
		}
		go place(limitOrder([]string{"buy", "sell"}[i%2], 100, 1))
		abandon(t, env, paths[r.IntN(len(paths))], time.Duration(r.IntN(300))*time.Microsecond)
		if err := receive(t, placed, "answer to the order"); err != nil {
			t.Fatal(err)
		}
	}
	page := env.getTrades(t, "?limit=1000&after=0")
	if n := uint64(len(page.Trades)); n != page.LastTradeID || n <= trades {
		t.Errorf("%d trades up to %d after the hang-ups, %d before", n, page.LastTradeID, trades)
	}
	if open := env.openOrders(t, "Bearer "+env.key.String(), "limit=7"); len(open) < 20+len(paths) {
		t.Errorf("%d open orders, want at least %d", len(open), 20+len(paths))
	}
}
