package api_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// as makes one request with key and returns its answer as "status body".
func (e *testEnv) as(t *testing.T, key auth.Key, method, path, body string) string {
	t.Helper()
	res, err := e.sendAs("Bearer "+key.String(), method, path, body)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d %s", res.status, strings.TrimSpace(string(res.body)))
}

// TestStopReplies: the answers of a stop order's life, byte for byte as
// docs/API.md gives them.
func TestStopReplies(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	trade := func(price int64) {
		env.as(t, env.other, "POST", "/v1/orders", limitOrder("sell", price, 1).body())
		env.as(t, env.key, "POST", "/v1/orders", limitOrder("buy", price, 1).body())
	}
	trade(100) // orders 1 and 2 of the symbol, events 1 to 4
	ts := regexp.MustCompile(`"ts":\d+`)
	id := func(n int) int { return n << 16 }
	expect := func(what, got, want string) {
		t.Helper()
		if got = ts.ReplaceAllString(got, `"ts":T`); got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	status := func(n int, typ, tif string, price, stop, qty, filled, remaining, amends int, state, reason string) string {
		return fmt.Sprintf(`{"order_id":%d,"symbol":"BTC-USD","client_id":"","side":"buy","type":%q,"tif":%q,"price":%d,"stop_price":%d,"qty":%d,"filled_qty":%d,"remaining_qty":%d,"amends":%d,"status":%q,"reason":%q,"ts":T}`,
			id(n), typ, tif, price, stop, qty, filled, remaining, amends, state, reason)
	}
	triggered := func(status string) string {
		return strings.Replace(status, `"qty":`, `"triggered":true,"qty":`, 1)
	}
	do := func(method, path, body string) string { return env.as(t, env.key, method, path, body) }

	expect("a stop-limit order", do("POST", "/v1/orders", `{"symbol":"BTC-USD","side":"buy","type":"limit","price":106,"stop_price":105,"qty":5}`),
		fmt.Sprintf(`200 {"order":%s,"events":[{"seq":5,"ts":T,"type":"accepted","order_id":%d,"side":"buy","price":106,"qty":5},`+
			`{"seq":6,"ts":T,"type":"parked","order_id":%[2]d,"side":"buy","price":106,"stop_price":105,"qty":5}]}`,
			status(3, "limit", "gtc", 106, 105, 5, 0, 5, 0, "parked", ""), id(3)))
	expect("a stop-market order that is reached", do("POST", "/v1/orders", `{"symbol":"BTC-USD","side":"buy","type":"market","stop_price":100,"qty":5}`),
		fmt.Sprintf(`200 {"order":%s,"events":[{"seq":7,"ts":T,"type":"rejected","order_id":%d,"reason":"stop_reached","last_price":100}]}`,
			status(4, "market", "ioc", 0, 100, 5, 0, 0, 0, "rejected", "stop_reached"), id(4)))
	for _, tif := range []string{"ioc", "fok", "post_only"} {
		if got := do("POST", "/v1/orders", fmt.Sprintf(`{"symbol":"BTC-USD","side":"buy","type":"limit","tif":%q,"price":106,"stop_price":105,"qty":5}`, tif)); !strings.HasPrefix(got, `400 {"error":{"code":"invalid_tif"`) {
			t.Errorf("a stop order that is %s: %s", tif, got)
		}
	}
	for tif, code := range map[string]string{"gtc": "market_gtc", "post_only": "market_gtc", "fok": "invalid_tif"} {
		if got := do("POST", "/v1/orders", fmt.Sprintf(`{"symbol":"BTC-USD","side":"buy","type":"market","tif":%q,"stop_price":105,"qty":5}`, tif)); !strings.HasPrefix(got, `400 {"error":{"code":"`+code+`"`) {
			t.Errorf("a stop-market order that is %s: %s", tif, got)
		}
	}
	if got := do("POST", "/v1/orders", `{"symbol":"BTC-USD","side":"buy","type":"limit","price":106,"stop_price":-1,"qty":5}`); !strings.HasPrefix(got, `400 {"error":{"code":"invalid_stop_price"`) {
		t.Errorf("a stop price below 0: %s", got)
	}

	path := orderPath(uint64(id(3)))
	expect("less quantity", do("PATCH", path, `{"price":106,"stop_price":105,"qty":4,"amend":1}`),
		fmt.Sprintf(`200 {"order":%s,"events":[{"seq":8,"ts":T,"type":"amended","order_id":%d,"side":"buy","price":106,"stop_price":105,"qty":4,"remaining_qty":4,"requeued":false}]}`,
			status(3, "limit", "gtc", 106, 105, 4, 0, 4, 1, "parked", ""), id(3)))
	expect("another stop price", do("PATCH", path, `{"price":106,"stop_price":104,"qty":4,"amend":2}`),
		fmt.Sprintf(`200 {"order":%s,"events":[{"seq":9,"ts":T,"type":"amended","order_id":%d,"side":"buy","price":106,"stop_price":104,"qty":4,"remaining_qty":4,"requeued":true}]}`,
			status(3, "limit", "gtc", 106, 104, 4, 0, 4, 2, "parked", ""), id(3)))
	expect("a stop price that is reached", do("PATCH", path, `{"price":106,"stop_price":99,"qty":4,"amend":3}`),
		fmt.Sprintf(`409 {"error":{"code":"stop_reached","message":"engine: the last trade has reached that stop price, it was at 100: amend 3 of order %d is refused, and the next number is 4"}}`, id(3)))
	if got := do("PATCH", path, `{"price":106,"qty":4,"amend":4}`); !strings.HasPrefix(got, `409 {"error":{"code":"amend_mismatch"`) {
		t.Errorf("an amend without a stop price: %s", got)
	}
	now := status(3, "limit", "gtc", 106, 104, 4, 0, 4, 4, "parked", "")
	expect("the order", do("GET", path, ""), "200 "+now)
	expect("the list", do("GET", "/v1/orders", ""), `200 {"orders":[`+now+`]}`)

	trade(104) // two events of the first order, then the second order fills, and triggers it
	expect("the order after a trade at its stop price", do("GET", path, ""), "200 "+triggered(status(3, "limit", "gtc", 106, 104, 4, 0, 4, 4, "open", "")))
	expect("a cancel", do("DELETE", path, ""),
		fmt.Sprintf(`200 {"order":%s,"events":[{"seq":18,"ts":T,"type":"canceled","order_id":%d,"side":"buy","price":106,"qty":4,"reason":"user_cancel","level_side":"buy","level_qty":0,"level_orders":0}]}`,
			triggered(status(3, "limit", "gtc", 106, 104, 4, 0, 0, 4, "canceled", "user_cancel")), id(3)))
	waits := env.place(t, limitOrder("sell", 80, 1).with("stop_price", 90)).Order.OrderID
	if got := do("DELETE", orderPath(waits), ""); !strings.HasPrefix(got, "200 ") || strings.Contains(got, "triggered") {
		t.Errorf("a cancel of an order that no trade reached: %s", got)
	}
}

// TestStopPriceOfNothing: a stop price of 0 or null is refused in an order and in
// an amend, whatever else it says, and never taken for one left out. Nothing is
// applied, and the number of the amend is still the next.
func TestStopPriceOfNothing(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	env.postAs(t, env.other, limitOrder("buy", 100, 9)) // for a market order to trade with
	rests := orderPath(env.place(t, limitOrder("sell", 200, 5)).Order.OrderID)
	parked := orderPath(env.place(t, marketOrder("sell", 5).with("stop_price", 50)).Order.OrderID)
	before := env.as(t, env.key, "GET", "/v1/books/BTC-USD", "")
	refused := func(method, path, body string) {
		t.Helper()
		if got := env.as(t, env.key, method, path, body); !strings.HasPrefix(got, `400 {"error":{"code":"invalid_stop_price"`) {
			t.Errorf("%s %s: %s", method, body, got)
		}
	}
	for _, stop := range []string{"0", "null"} {
		for _, order := range []string{
			`"type":"market"`, `"type":"market","tif":"fok"`,
			`"type":"limit","price":100`, `"type":"limit","price":100,"tif":"ioc"`, `"type":"limit","price":101,"tif":"post_only"`,
		} {
			refused("POST", "/v1/orders", fmt.Sprintf(`{"symbol":"BTC-USD","side":"sell",%s,"qty":1,"stop_price":%s}`, order, stop))
		}
		refused("PATCH", rests, fmt.Sprintf(`{"price":150,"qty":5,"stop_price":%s,"amend":1}`, stop))
		refused("PATCH", parked, fmt.Sprintf(`{"qty":4,"stop_price":%s,"amend":1}`, stop))
	}
	if after := env.as(t, env.key, "GET", "/v1/books/BTC-USD", ""); after != before {
		t.Errorf("the book is %s, and was %s before the refusals", after, before)
	}
	for path, body := range map[string]string{rests: `{"price":150,"qty":5,"amend":1}`, parked: `{"qty":4,"stop_price":50,"amend":1}`} {
		if got := env.as(t, env.key, "PATCH", path, body); !strings.HasPrefix(got, "200 ") {
			t.Errorf("the amend with the same number that leaves it out, or names one: %s", got)
		}
	}
	if got := env.as(t, env.key, "POST", "/v1/orders", `{"symbol":"BTC-USD","side":"sell","type":"market","qty":1,"stop_price":"90"}`); !strings.HasPrefix(got, `400 {"error":{"code":"bad_request","message":"stop_price: `) {
		t.Errorf("a stop price in quotes: %s", got)
	}
}

// TestTooManyStops: the answer to one stop order more than an account can have
// parked, and how it is counted.
func TestTooManyStops(t *testing.T) {
	env := newEnv(t, envConfig{maxStops: 1})
	env.place(t, marketOrder("buy", 1).with("stop_price", 105))
	want := `409 {"error":{"code":"too_many_stops","message":"engine: too many stop orders: the account has the most that it can have parked on BTC-USD, 1"}}`
	if got := env.as(t, env.key, "POST", "/v1/orders", marketOrder("buy", 1).with("stop_price", 106).body()); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if n := env.metrics(t).value("matching_engine_orders_total", "symbol", btc, "result", "invalid"); n != 1 {
		t.Errorf("%v orders are counted as invalid, want 1", n)
	}
}

// hidden is what differs between two runs of the same requests on /metrics: the
// times, and the size of the files. A stop order's record is 8 bytes longer than
// that of the other order, so data_dir_bytes does tell them apart, and D138 and
// docs/API.md say so.
var hidden = regexp.MustCompile(`_seconds|_bytes`)

// TestParkedOrderLooksLikeNothing: an account parks an order in one engine, and
// in another one sends an order of the same kind that finds nobody to trade
// with and is canceled. Nothing that another account can ask for, or that
// needs no key, tells the two apart, before the stop price is reached (D138).
func TestParkedOrderLooksLikeNothing(t *testing.T) {
	seen := map[string][]string{}
	for name, body := range map[string]string{
		"parked": `{"symbol":"BTC-USD","side":"buy","type":"limit","price":106,"stop_price":105,"qty":5}`,
		"nobody": `{"symbol":"BTC-USD","side":"buy","type":"limit","tif":"ioc","price":2,"qty":5}`,
	} {
		env := newEnv(t, envConfig{noSelfTrade: true})
		conn := env.dial(t)
		note := func(what, got string) { seen[name] = append(seen[name], what+": "+got) }
		read := func(n int) {
			for range n {
				_, data, err := conn.Read(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				note("pushed", string(data))
			}
		}
		writeMsg(t, conn, `{"op":"subscribe","channels":["trades:BTC-USD","book:BTC-USD"]}`)
		read(3) // two acknowledgements and a snapshot
		do := func(method, path, body string) { note(method+" "+path, env.as(t, env.other, method, path, body)) }
		do("POST", "/v1/orders", `{"symbol":"BTC-USD","side":"sell","type":"limit","price":100,"qty":5}`)
		do("POST", "/v1/orders", `{"symbol":"ETH-USD","side":"sell","type":"limit","price":100,"qty":5}`)
		env.as(t, env.key, "POST", "/v1/orders", body)
		id := orderPath(3 << 16)
		do("GET", id, "")
		do("DELETE", id, "")
		do("PATCH", id, `{"price":106,"stop_price":105,"qty":4,"amend":1}`)
		do("GET", "/v1/orders", "")
		do("GET", "/v1/books/BTC-USD", "")
		do("POST", "/v1/orders", `{"symbol":"BTC-USD","side":"buy","type":"limit","price":99,"qty":5,"client_id":"x"}`)
		do("GET", "/v1/trades/BTC-USD", "")
		read(2) // a delta for each of the two orders that rest
		do("GET", "/healthz", "")
		res := env.do(t, "GET", "/metrics", "")
		for line := range strings.SplitSeq(string(res.body), "\n") {
			if strings.HasPrefix(line, "matching_engine_") && (!hidden.MatchString(line) || strings.HasPrefix(line, "matching_engine_http_request_duration_seconds_count")) {
				note("metrics", line)
			}
		}
	}
	if len(seen["parked"]) < 40 {
		t.Fatalf("only %d things compared", len(seen["parked"]))
	}
	for i, got := range seen["parked"] {
		if want := seen["nobody"][i]; got != want {
			t.Errorf("with a parked order\n%s\nwithout\n%s", got, want)
		}
	}
}

// TestTriggeredOrdersAreTheirOwners: the account whose order triggers those of
// another one finds nothing of them in its answers, but what the public trades
// say, and its stream has its own events only. Their owner's stream tells of
// the trigger, and then as of any order, live and to who comes later.
func TestTriggeredOrdersAreTheirOwners(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	live, _ := env.own(t, env.key, "")
	sender, _ := env.own(t, env.other, "")
	limit := env.place(t, limitOrder("buy", 107, 5).with("stop_price", 105)).Order.OrderID
	parked := env.place(t, marketOrder("sell", 1).with("stop_price", 5)).Order.OrderID
	env.as(t, env.other, "POST", "/v1/orders", limitOrder("sell", 107, 2).body())
	sell := env.place(t, limitOrder("sell", 105, 1)).Order.OrderID
	answer := env.as(t, env.other, "POST", "/v1/orders", limitOrder("buy", 105, 4).body())
	for _, other := range []uint64{limit, parked} {
		if strings.Contains(answer, fmt.Sprint(other)) {
			t.Errorf("the answer to the account that triggered order %d names it: %s", other, answer)
		}
	}
	if !strings.Contains(answer, `"filled_qty":1,"remaining_qty":3`) || strings.Count(answer, `"seq"`) != 3 {
		t.Errorf("the answer is %s, want the order's own three events and its status", answer)
	}
	if n := env.metrics(t).value("matching_engine_trades_total", "symbol", btc); n != 2 {
		t.Errorf("%v trades counted, want the sender's and that of the order it triggered", n)
	}
	kinds := func(conn *websocket.Conn, n int) (told []string) {
		for len(told) < n {
			m, raw := readOwn(t, conn)
			if m.Type != "events" {
				t.Fatal(raw)
			}
			for _, e := range m.Events {
				told = append(told, fmt.Sprintf("%s %d %d%s", e.Type, e.OrderID, e.FilledQty, e.Order.Status))
			}
		}
		return told
	}
	want := []string{
		fmt.Sprintf("fill %d 1", sell), "order 0 0filled",
		fmt.Sprintf("triggered %d 0", limit), fmt.Sprintf("fill %d 2", limit),
	}
	later, _ := env.own(t, env.key, `,"after":{}`)
	for name, conn := range map[string]*websocket.Conn{"live": live, "later": later} {
		if got := kinds(conn, len(want)); !slices.Equal(got, want) {
			t.Errorf("%s: the owner is told %q, want %q", name, got, want)
		}
	}
	for _, got := range kinds(sender, 3) {
		if strings.Contains(got, fmt.Sprint(limit)) || strings.HasPrefix(got, "triggered") {
			t.Errorf("the sender is told %q", got)
		}
	}
}

// TestTriggeredWhileAway: stop orders are triggered while their owner's stream
// is broken. With its place it is told of each trigger, fill and end in the
// order in which they happened, and then has what GET says of every order.
func TestTriggeredWhileAway(t *testing.T) {
	env := newEnv(t, envConfig{noSelfTrade: true})
	away, ack := env.own(t, env.key, "")
	rests := env.place(t, limitOrder("buy", 110, 5).with("stop_price", 105)).Order.OrderID
	canceled := env.place(t, marketOrder("buy", 3).with("stop_price", 106)).Order.OrderID
	waits := env.place(t, limitOrder("sell", 80, 1).with("stop_price", 90)).Order.OrderID
	_ = away.CloseNow()
	for _, o := range []order{limitOrder("sell", 106, 1), limitOrder("sell", 108, 2), limitOrder("sell", 120, 1)} {
		env.postAs(t, env.other, o)
	}
	first := env.place(t, limitOrder("buy", 106, 1)).Order.OrderID // triggers both
	env.postAs(t, env.other, limitOrder("sell", 110, 1))           // the one that rests is the maker

	places, err := json.Marshal(ack.After)
	if err != nil {
		t.Fatal(err)
	}
	back, _ := env.own(t, env.key, `,"after":`+string(places))
	var got []string
	last := map[uint64]orderStatus{}
	for len(got) < 8 {
		m, raw := readOwn(t, back)
		if m.Type != "events" {
			t.Fatal(raw)
		}
		for _, e := range m.Events {
			id := max(e.OrderID, e.Order.OrderID)
			got = append(got, fmt.Sprintf("%s %d", e.Type, id))
			st := last[id]
			if st.FilledQty = max(st.FilledQty, e.FilledQty); e.Type == "order" {
				st = e.Order
			}
			last[id] = st
		}
	}
	want := []string{
		fmt.Sprintf("fill %d", first), fmt.Sprintf("order %d", first),
		fmt.Sprintf("triggered %d", rests), fmt.Sprintf("fill %d", rests),
		fmt.Sprintf("triggered %d", canceled), fmt.Sprintf("fill %d", canceled), fmt.Sprintf("order %d", canceled),
		fmt.Sprintf("fill %d", rests),
	}
	if !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
	for id, state := range map[uint64]string{first: "filled", rests: "open", canceled: "canceled", waits: "parked"} {
		var now orderStatus
		decodeStrict(t, env.do(t, "GET", orderPath(id), "").body, &now)
		if now.Status != state || now.FilledQty != last[id].FilledQty || last[id].Status != "" && now != last[id] {
			t.Errorf("order %d is %+v, want it %s as the stream says, %+v", id, now, state, last[id])
		}
	}
}
