package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// trade is one trade as GET /v1/trades and the stream give it.
type trade struct {
	TradeID      uint64 `json:"trade_id"`
	BookSeq      uint64 `json:"book_seq"`
	Price        int64  `json:"price"`
	Qty          int64  `json:"qty"`
	TakerSide    string `json:"taker_side"`
	TakerOrderID uint64 `json:"taker_order_id"`
	MakerOrderID uint64 `json:"maker_order_id"`
	TS           int64  `json:"ts"`
}

type tradesReply struct {
	Symbol      string  `json:"symbol"`
	Trades      []trade `json:"trades"`
	LastTradeID uint64  `json:"last_trade_id"`
}

func eventTrade(e event) trade {
	return trade{e.TradeID, e.Seq, e.Price, e.Qty, e.Side, e.OrderID, e.MakerID, e.TS}
}

// getTrades reads one page; it needs no key.
func (e *testEnv) getTrades(t *testing.T, query string) tradesReply {
	t.Helper()
	res, err := e.sendAs("", http.MethodGet, "/v1/trades/"+btc+query, "")
	if err != nil || res.status != http.StatusOK {
		t.Fatalf("GET trades%s: %d %s %v", query, res.status, res.body, err)
	}
	requireJSON(t, res)
	var r tradesReply
	decodeStrict(t, res.body, &r)
	if r.Symbol != btc || r.Trades == nil {
		t.Fatalf("GET trades%s: %s, want %s and an array of trades", query, res.body, btc)
	}
	return r
}

// tradeOnce makes one trade of qty and returns it as the taker's answer has
// it.
func (e *testEnv) tradeOnce(t *testing.T, qty int64) trade {
	t.Helper()
	e.place(t, limitOrder("sell", 100, qty))
	return eventTrade(tradeEvents(e.place(t, limitOrder("buy", 100, qty)))[0])
}

// TestGetTrades: the trades after any number come in pages without a gap,
// as the answers to the orders had them, and once some are no longer held a
// request that needs one of them is refused and names the oldest held.
func TestGetTrades(t *testing.T) {
	const held = 10
	env := newEnv(t, envConfig{trades: held})
	if r := env.getTrades(t, "?after=0"); len(r.Trades) != 0 || r.LastTradeID != 0 {
		t.Fatalf("before the first trade: %+v", r)
	}
	var all []trade
	for i := range int64(25) {
		all = append(all, env.tradeOnce(t, 1+i%4))
		n := len(all)
		if last := all[n-1].TradeID; last != uint64(n) {
			t.Fatalf("trade %d has trade_id %d", n, last)
		}
		oldest := max(n-held, 0) // trades before the oldest held
		for after := range n + 1 {
			path := fmt.Sprintf("?after=%d&limit=4", after)
			if after < oldest {
				res := env.do(t, http.MethodGet, "/v1/trades/"+btc+path, "")
				var e struct {
					Error struct {
						Code   string `json:"code"`
						Oldest uint64 `json:"oldest_trade_id"`
					} `json:"error"`
				}
				if err := json.Unmarshal(res.body, &e); err != nil || res.status != http.StatusGone || e.Error.Code != "trades_dropped" || e.Error.Oldest != uint64(oldest+1) {
					t.Fatalf("%s with %d trades: %d %s, want 410 trades_dropped with the oldest %d", path, n, res.status, res.body, oldest+1)
				}
				continue
			}
			r := env.getTrades(t, path)
			if want := all[after:min(after+4, n)]; !slices.Equal(r.Trades, want) || r.LastTradeID != uint64(n) {
				t.Fatalf("%s with %d trades: %+v, want %+v", path, n, r, want)
			}
		}
		if r := env.getTrades(t, "?limit=3"); !slices.Equal(r.Trades, all[max(n-3, 0):]) {
			t.Fatalf("the newest 3 of %d: %+v", n, r)
		}
		if r := env.getTrades(t, ""); !slices.Equal(r.Trades, all[oldest:]) {
			t.Fatalf("the newest of %d: %+v", n, r)
		}
	}
}

// tradeClient follows the trades of BTC-USD and the fills of its own orders
// by the steps of docs/API.md, "Reconnecting without missing or doubling a
// trade".
type tradeClient struct {
	env     *testEnv
	started bool
	last    trade // the last trade handled, zero if none
	handled []trade
	losses  int // how often it found that trades are lost to it
	asked   int // requests to GET /v1/trades

	orders    map[uint64]orderStatus // its own, as it last read them
	recent    map[uint64]bool        // those placed or changed since it connected
	void      []uint64               // those a crash lost, to place again if still wanted
	forgotten []uint64               // those that may have ended, not to be sent again
	waiting   int                    // orders sent and not answered yet
	unknown   []trade                // trades that came meanwhile
}

func newTradeClient(env *testEnv) *tradeClient {
	return &tradeClient{env: env, orders: map[uint64]orderStatus{}, recent: map[uint64]bool{}}
}

// trades asks for the trades after a number. The status is 200, 404 or 410.
func (c *tradeClient) trades(t *testing.T, after uint64, limit int) (trades []trade, status int) {
	t.Helper()
	c.asked++
	path := fmt.Sprintf("/v1/trades/%s?after=%d&limit=%d", btc, after, limit)
	res := c.env.do(t, http.MethodGet, path, "")
	switch res.status {
	case http.StatusNotFound, http.StatusGone:
		return nil, res.status
	case http.StatusOK:
		var r tradesReply
		decodeStrict(t, res.body, &r)
		return r.Trades, res.status
	}
	t.Fatalf("GET %s: %d %s", path, res.status, res.body)
	return nil, 0
}

// begin is step 2: the trade with number n becomes the last one.
func (c *tradeClient) begin(t *testing.T, n uint64) {
	t.Helper()
	c.last = trade{}
	if n > 0 {
		if trades, _ := c.trades(t, n-1, 1); len(trades) > 0 {
			c.last = trades[0]
		}
	}
}

// connect is steps 1 to 3. Step 4 is follow, on the stream it returns.
func (c *tradeClient) connect(t *testing.T) *stream {
	t.Helper()
	ws := c.env.stream(t)
	ws.send(t, `{"op":"subscribe","channels":["trades:BTC-USD"]}`)
	now := ws.control(t, "subscribed", tradesBTC).LastTradeID
	recent := c.recent
	c.recent = map[uint64]bool{}
	if !c.started {
		c.started = true
		c.begin(t, now)
		return ws
	}
	for again := true; again; again = c.last.TradeID < now {
		trades, status := c.trades(t, max(c.last.TradeID, 1)-1, 3) // small pages, so that a break takes several
		ok := status == http.StatusOK
		if c.last.TradeID > 0 && ok {
			if ok = len(trades) > 0 && trades[0] == c.last; ok {
				trades = trades[1:]
			}
		}
		if !ok {
			c.losses++
			c.begin(t, now)
			for id, o := range c.orders {
				if (o.Status == "open" || recent[id]) && !c.read(t, id) {
					delete(c.orders, id)
					if status == http.StatusGone {
						c.forgotten = append(c.forgotten, id)
					} else {
						c.void = append(c.void, id)
					}
				}
			}
			break
		}
		for _, tr := range trades {
			c.handle(t, tr)
		}
	}
	return ws
}

// follow is step 4, until the trade with number last.
func (c *tradeClient) follow(t *testing.T, ws *stream, last uint64) {
	t.Helper()
	for c.last.TradeID < last {
		m := ws.data(t, tradesBTC)
		if m.TradeID > c.last.TradeID {
			c.handle(t, trade{m.TradeID, m.BookSeq, m.Price, m.Qty, m.TakerSide, m.TakerOrderID, m.MakerOrderID, m.TS})
		}
	}
}

func (c *tradeClient) handle(t *testing.T, tr trade) {
	t.Helper()
	c.handled, c.last = append(c.handled, tr), tr
	c.own(t, tr)
	if c.waiting > 0 {
		c.unknown = append(c.unknown, tr)
	}
}

// own reads the client's orders in tr again.
func (c *tradeClient) own(t *testing.T, tr trade) {
	t.Helper()
	for _, id := range []uint64{tr.TakerOrderID, tr.MakerOrderID} {
		if _, mine := c.orders[id]; mine && !c.read(t, id) {
			t.Errorf("order %d of trade %d is unknown", id, tr.TradeID)
		}
	}
}

// read reads an order again, and reports whether the engine knows it.
func (c *tradeClient) read(t *testing.T, id uint64) bool {
	t.Helper()
	res := c.env.do(t, http.MethodGet, orderPath(id), "")
	if res.status == http.StatusNotFound {
		return false
	}
	var o orderStatus
	decodeStrict(t, res.body, &o)
	c.set(o)
	return true
}

func (c *tradeClient) set(o orderStatus) { c.orders[o.OrderID], c.recent[o.OrderID] = o, true }

// place sends an order and takes its answer.
func (c *tradeClient) place(t *testing.T, o order) uint64 {
	t.Helper()
	c.waiting++
	answer := c.env.place(t, o).Order
	c.answered(t, answer)
	return answer.OrderID
}

// answered takes the answer to one of the client's orders.
func (c *tradeClient) answered(t *testing.T, o orderStatus) {
	t.Helper()
	c.set(o)
	for _, tr := range c.unknown {
		c.own(t, tr)
	}
	if c.waiting--; c.waiting == 0 {
		c.unknown = nil
	}
}

// checkOrders compares the client's orders with the engine's.
func (c *tradeClient) checkOrders(t *testing.T) {
	t.Helper()
	for id, o := range c.orders {
		if st := c.env.getOrder(t, id); st != o {
			t.Errorf("the engine has %+v, the client %+v", st, o)
		}
	}
}

// buyer makes trades against a resting sell, and keeps them.
type buyer struct {
	env *testEnv
	all []trade
}

func (b *buyer) buy(t *testing.T, qty int64) {
	t.Helper()
	b.all = append(b.all, eventTrade(tradeEvents(b.env.place(t, limitOrder("buy", 100, qty)))[0]))
}

// TestTradesAcrossABreak breaks a client's stream again and again while
// orders trade, without a pause around the reconnects. The client handles
// every trade since its start exactly once, in order, and learns of trades
// it missed also when nothing trades after it is back. It has the right
// fills of its own order, of which trades come before the answer.
func TestTradesAcrossABreak(t *testing.T) {
	env := newEnv(t, envConfig{})
	for range 3 {
		env.tradeOnce(t, 1) // before the client starts
	}
	b, c := &buyer{env: env}, newTradeClient(env)
	c.waiting++
	var answer orderStatus // of the client's order, which it gets in the fifth round
	for round := range 20 {
		ws := c.connect(t)
		if round == 0 {
			answer = env.place(t, limitOrder("sell", 100, 1_000)).Order
		}
		b.buy(t, 1)
		b.buy(t, 2)
		c.follow(t, ws, 3+uint64(len(b.all)))
		if round == 5 {
			c.answered(t, answer)
		}
		if round > 4 {
			c.checkOrders(t)
		}
		if err := ws.conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		for range round % 4 {
			b.buy(t, 3) // while the client is away
		}
		if round%2 == 0 { // and while it comes back
			replies, errc := make([]httpResult, 2), make(chan error, 1)
			go func() {
				var errs [2]error
				for i := range replies {
					replies[i], errs[i] = env.send(http.MethodPost, "/v1/orders", limitOrder("buy", 100, int64(4+i)).body())
				}
				errc <- errors.Join(errs[:]...)
			}()
			ws := c.connect(t)
			if err := receive(t, errc, "answers to two orders"); err != nil {
				t.Fatal(err)
			}
			for _, res := range replies {
				b.all = append(b.all, eventTrade(tradeEvents(decodeOrderReply(t, res))[0]))
			}
			_ = ws.conn.Close(websocket.StatusNormalClosure, "")
		}
	}
	c.connect(t) // nothing trades any more
	if !slices.Equal(c.handled, b.all) || c.losses > 0 {
		t.Fatalf("the client handled %d trades with %d losses, the answers to the orders hold %d", len(c.handled), c.losses, len(b.all))
	}
	c.checkOrders(t)
	if o := c.orders[answer.OrderID]; len(c.orders) != 1 || o.FilledQty < 100 {
		t.Errorf("orders %v, want one filled over 100", c.orders)
	}
}

// TestTradesDroppedDuringABreak: more trades pass in a break than the engine
// holds, and they go on without a pause while the client comes back. It
// needs few requests to learn of the loss and go on, and then has every
// trade of the stream and the right fills. One of its orders filled in the
// break and has been forgotten since: the client does not send it again.
func TestTradesDroppedDuringABreak(t *testing.T) {
	env := newEnv(t, envConfig{trades: 10, history: 5})
	b, c := &buyer{env: env}, newTradeClient(env)
	ws := c.connect(t)
	c.place(t, limitOrder("sell", 100, 1_000_000))
	b.buy(t, 1)
	c.follow(t, ws, 1)
	filled := c.place(t, limitOrder("sell", 99, 1)) // by the first buy in the break
	if err := ws.conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		b.buy(t, 1)
	}
	stop, busy := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				busy <- nil
				return
			default:
			}
			if res, err := env.send(http.MethodPost, "/v1/orders", limitOrder("buy", 100, 1).body()); err != nil || res.status != http.StatusOK {
				busy <- fmt.Errorf("%d %s %w", res.status, res.body, err)
				return
			}
		}
	}()
	c.asked = 0
	ws = c.connect(t)
	if c.losses != 1 || c.asked > 2 {
		t.Errorf("%d losses found with %d requests, want 1 with at most 2", c.losses, c.asked)
	}
	if !slices.Equal(c.forgotten, []uint64{filled}) || len(c.void) > 0 {
		t.Errorf("orders not to be sent again %v, to be placed again %v; want %d and none", c.forgotten, c.void, filled)
	}
	from := len(c.handled)
	time.Sleep(20 * time.Millisecond)
	close(stop)
	if err := receive(t, busy, "end of the trading"); err != nil {
		t.Fatal(err)
	}
	c.follow(t, ws, env.getTrades(t, "").LastTradeID)
	for i, tr := range c.handled[from:] {
		if want := c.handled[from].TradeID + uint64(i); tr.TradeID != want {
			t.Fatalf("trade %d follows, want %d", tr.TradeID, want)
		}
	}
	if len(c.handled) == from {
		t.Error("no trade was handled after the break")
	}
	c.checkOrders(t)
}

// TestTradesLostByTheServer: the client has handled ten trades when the
// server's machine crashes and loses the last five, and some new ones are
// made before the client is back. However many, the client learns of the
// loss, and its orders are the engine's again, also those of which the crash
// undid the end: one that was filled, one that was canceled, and one that
// was placed and is gone with its fills.
func TestTradesLostByTheServer(t *testing.T) {
	for _, made := range []int{0, 4, 5, 7} {
		t.Run(fmt.Sprintf("%d new trades", made), func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, btc+".0000000000000001.seg")
			c := newTradeClient(nil)
			var kept int64 // bytes of the log that survive
			var gone, canceled uint64
			t.Run("before", func(t *testing.T) {
				c.env = newEnv(t, envConfig{dir: dir})
				b := &buyer{env: c.env}
				ws := c.connect(t)
				c.place(t, limitOrder("sell", 100, 1_000))
				for range 5 {
					b.buy(t, 1)
				}
				filled := c.place(t, limitOrder("sell", 99, 1))
				canceled = c.place(t, limitOrder("sell", 200, 1))
				info, err := os.Stat(log)
				if err != nil {
					t.Fatal(err)
				}
				kept = info.Size()

				for range 4 {
					b.buy(t, 1)
				}
				c.set(c.env.cancel(t, canceled).Order)
				c.env.place(t, limitOrder("buy", 98, 4))
				gone = c.place(t, limitOrder("sell", 98, 5).with("tif", "ioc"))
				c.follow(t, ws, 10)
				c.checkOrders(t)
				if c.orders[filled].Status != "filled" || c.orders[canceled].Status != "canceled" || c.orders[gone].FilledQty != 4 {
					t.Fatalf("orders before the crash: %+v", c.orders)
				}
			})
			if err := os.Truncate(log, kept); err != nil {
				t.Fatal(err)
			}
			c.env = newEnv(t, envConfig{dir: dir})
			b := &buyer{env: c.env}
			for range made { // the first fills the order at 99 again
				b.buy(t, 1)
			}
			ws := c.connect(t)
			if c.losses != 1 || c.last.TradeID != uint64(5+made) {
				t.Errorf("%d losses found, the last trade is %d; want 1 and %d", c.losses, c.last.TradeID, 5+made)
			}
			if !slices.Equal(c.void, []uint64{gone}) || len(c.forgotten) > 0 {
				t.Errorf("orders lost %v, forgotten %v; want %d and none", c.void, c.forgotten, gone)
			}
			if o := c.orders[canceled]; o.Status != "open" || len(c.orders) != 3 {
				t.Errorf("the order whose cancel was lost is %+v among %d; want it open among 3", o, len(c.orders))
			}
			c.checkOrders(t)
			b.buy(t, 1)
			c.follow(t, ws, uint64(6+made))
			if got := c.handled[len(c.handled)-1]; len(c.handled) != 11 || got != b.all[made] {
				t.Errorf("%d trades handled, the last %+v; want 11 and %+v", len(c.handled), got, b.all[made])
			}
			c.checkOrders(t)
		})
	}
}

// The snapshot of a book channel carries the last trade too, as of the same
// moment as the book.
func TestBookSnapshotNamesTheLastTrade(t *testing.T) {
	env := newEnv(t, envConfig{})
	for n := range uint64(3) {
		ws := env.stream(t)
		ws.send(t, `{"op":"subscribe","channels":["book:BTC-USD"]}`)
		if m := ws.data(t, bookBTC); m.LastTradeID != n {
			t.Errorf("after %d trades: last_trade_id %d in %s", n, m.LastTradeID, m.raw)
		}
		env.tradeOnce(t, 1)
	}
}
