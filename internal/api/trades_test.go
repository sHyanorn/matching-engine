package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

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

// tradeClient follows the trades of BTC-USD as docs/API.md tells a client
// to: across breaks of the stream it handles every trade once.
type tradeClient struct {
	env     *testEnv
	last    uint64 // the trade_id of the last trade handled
	handled []trade
}

func (c *tradeClient) handle(tr trade) {
	if tr.TradeID <= c.last {
		return
	}
	c.handled, c.last = append(c.handled, tr), tr.TradeID
}

// connect opens the stream, subscribes and fetches what was missed.
func (c *tradeClient) connect(t *testing.T) *stream {
	t.Helper()
	ws := c.env.stream(t)
	ws.send(t, `{"op":"subscribe","channels":["trades:BTC-USD"]}`)
	now := ws.control(t, "subscribed", tradesBTC).LastTradeID
	for c.last < now {
		for _, tr := range c.env.getTrades(t, fmt.Sprintf("?after=%d&limit=7", c.last)).Trades {
			c.handle(tr)
		}
	}
	return ws
}

// follow handles trades from the stream until the one with ID last.
func (c *tradeClient) follow(t *testing.T, ws *stream, last uint64) {
	t.Helper()
	for c.last < last {
		m := ws.data(t, tradesBTC)
		c.handle(trade{m.TradeID, m.BookSeq, m.Price, m.Qty, m.TakerSide, m.TakerOrderID, m.MakerOrderID, m.TS})
	}
}

// TestTradesAcrossABreak breaks a client's stream again and again while
// orders trade, without a pause around the reconnects. The client handles
// every trade exactly once, in order, and learns of trades it missed also
// when nothing trades after it is back. A resting order's owner finds its
// fills by its order ID.
func TestTradesAcrossABreak(t *testing.T) {
	env := newEnv(t, envConfig{})
	maker := env.place(t, limitOrder("sell", 100, 1_000)).Order.OrderID
	var all []trade
	buy := func(qty int64) {
		all = append(all, eventTrade(tradeEvents(env.place(t, limitOrder("buy", 100, qty)))[0]))
	}
	c := &tradeClient{env: env}
	for round := range 20 {
		ws := c.connect(t)
		buy(1)
		buy(2)
		c.follow(t, ws, uint64(len(all)))
		if err := ws.conn.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		for range round % 4 {
			buy(3) // while the client is away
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
				all = append(all, eventTrade(tradeEvents(decodeOrderReply(t, res))[0]))
			}
			_ = ws.conn.Close(websocket.StatusNormalClosure, "")
		}
	}
	c.connect(t) // nothing trades any more
	if !slices.Equal(c.handled, all) {
		t.Fatalf("the client handled %d trades, the answers to the orders hold %d", len(c.handled), len(all))
	}
	var mine int64
	for _, tr := range c.handled {
		if tr.MakerOrderID == maker || tr.TakerOrderID == maker {
			mine += tr.Qty
		}
	}
	if st := env.getOrder(t, maker); st.FilledQty != mine || mine == 0 {
		t.Errorf("the maker is filled %d, its trades add up to %d", st.FilledQty, mine)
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
