package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// settled is a trade as the operator gets it.
type settled struct {
	fill
	TakerAccount uint32 `json:"taker_account"`
	MakerAccount uint32 `json:"maker_account"`
}

// collector is an operator's program that keeps every trade: it asks, over
// and over, for the trades after the last one it has. Each symbol's trades
// are for one goroutine.
type collector struct {
	client *http.Client
	trades [][]settled // by symbol
	halts  []halts     // by symbol
	failed atomic.Pointer[string]
}

// halts counts the operator's halts and resumptions of one symbol: 0 while it
// is open, 1 while a halt is asked for and not answered, 2 while it is
// halted, 3 while a resumption is on its way, 4 once it is open again, and
// so on.
type halts struct{ n atomic.Int64 }

// judge says whether an order that was sent at count from and answered at
// count to had to be refused, or must not have been; neither if a request of
// the operator's was on its way meanwhile.
func judge(from, to int64) (halted, open bool) {
	return from == to && from%4 == 2, from == to && from%4 == 0
}

// haltOnAndOff halts and resumes symbols[i] until the engine is gone.
func (c *collector) haltOnAndOff(ops string, symbols []string, i int) {
	n := &c.halts[i].n
	for {
		for _, verb := range []string{"halt", "resume"} {
			time.Sleep(time.Duration(1+n.Load()%5) * time.Millisecond)
			n.Add(1)
			res := postTo(c.client, ops+"/v1/operator/"+verb, fmt.Sprintf(`{"symbol":%q}`, symbols[i]))
			if res.err != nil {
				return
			}
			if res.status != http.StatusOK {
				why := fmt.Sprintf("%s: %s: %d %s", symbols[i], verb, res.status, res.body)
				c.failed.Store(&why)
				return
			}
			n.Add(1)
		}
	}
}

// checkHalts requires each symbol to be halted or open as the operator's
// last answered request left it, or either if one got no answer. In a halt
// an order whose answer was thrown away is still found by its client_id.
// Then it has every symbol trade again.
func (f *floor) checkHalts(t *testing.T, p *process) {
	t.Helper()
	var health struct{ Halted []string }
	decode(t, get(t, f.accounts[0], p.base+"/healthz"), &health)
	for i, symbol := range f.symbols {
		n := f.operator.halts[i].n.Load()
		halted := slices.Contains(health.Halted, symbol)
		if n%2 == 0 && halted != (n%4 == 2) {
			t.Fatalf("%s: halted %v after the restart, and the operator's last request, answered, was number %d; an odd one halts", symbol, halted, n/2)
		}
		if halted {
			f.halted++
			for _, w := range f.traders {
				for _, o := range w.unanswered {
					if o.symbol != symbol || o.thrown == 0 {
						continue
					}
					if r := place(t, w.client, p.base, o.body()); r.Order.OrderID != o.thrown || len(r.Events) != 0 {
						t.Fatalf("%s, sent again in a halt, is order %d with %d events, want %d", o.name, r.Order.OrderID, len(r.Events), o.thrown)
					}
				}
				for _, o := range w.amended {
					if o.symbol != symbol || !o.lost.thrown {
						continue
					}
					var r orderReply
					decode(t, sendAmend(w.client, p.base, o), &r)
					if r.Order.Amends != o.lost.number || len(r.Events) != 0 {
						t.Fatalf("%+v, sent again in a halt: %+v", o.lost, r)
					}
				}
			}
		}
		if res := postTo(f.operator.client, p.ops+"/v1/operator/resume", fmt.Sprintf(`{"symbol":%q}`, symbol)); res.err != nil || res.status != http.StatusOK {
			t.Fatalf("resume %s: %d %s %v", symbol, res.status, res.body, res.err)
		}
		f.operator.halts[i].n.Store((n + 3) / 4 * 4)
	}
}

// next asks once for the trades of symbols[i] after those c has, waiting
// for one up to wait seconds, and reports whether the engine answered with
// trades that follow.
func (c *collector) next(ops string, symbols []string, i, wait int) bool {
	after := len(c.trades[i])
	res := fetch(c.client, fmt.Sprintf("%s/v1/operator/trades/%s?after=%d&wait=%d", ops, symbols[i], after, wait))
	if res.err != nil {
		return false
	}
	var page struct {
		Trades []settled `json:"trades"`
	}
	ok := res.status == http.StatusOK && json.Unmarshal(res.body, &page) == nil
	for n, tr := range page.Trades {
		ok = ok && tr.TradeID == uint64(after+n+1)
	}
	if !ok {
		why := fmt.Sprintf("%s: trades after %d: %d %s", symbols[i], after, res.status, res.body)
		c.failed.Store(&why)
		return false
	}
	c.trades[i] = append(c.trades[i], page.Trades...)
	return true
}

// checkOperator fetches what the operator lacks and compares its trades
// with those of the public route, which checkTrades has read.
func (f *floor) checkOperator(t *testing.T, p *process) {
	t.Helper()
	for i, symbol := range f.symbols {
		followed := len(f.operator.trades[i])
		for want := len(f.tape[symbol]); len(f.operator.trades[i]) < want && f.operator.next(p.ops, f.symbols, i, 0); {
		}
		if why := f.operator.failed.Load(); why != nil {
			t.Fatalf("the operator: %s", *why)
		}
		if got, want := len(f.operator.trades[i]), len(f.tape[symbol]); got != want {
			t.Fatalf("%s: the operator has %d trades, there are %d", symbol, got, want)
		}
		for n, tr := range f.operator.trades[i] {
			taker, maker := f.byID[tr.Taker], f.byID[tr.Maker]
			if tr.TakerAccount == tr.MakerAccount {
				t.Fatalf("%s: an account traded with itself: %+v", symbol, tr)
			}
			if tr.fill != f.tape[symbol][n] || taker == nil || maker == nil || tr.TakerAccount != taker.account || tr.MakerAccount != maker.account {
				t.Fatalf("%s: the operator has trade %+v, followed while it was made: %v; it is %+v, of orders %+v and %+v", symbol, tr, n < followed, f.tape[symbol][n], taker, maker)
			}
		}
	}
}

// TestOperatorAddr: the operator's port opens with -operator-addr, which
// needs a key of the operator's, as keygen makes one. An operator that
// waits for a trade does not hold a shutdown up.
func TestOperatorAddr(t *testing.T) {
	dir := t.TempDir()
	keys, opsKey := filepath.Join(dir, "keys"), filepath.Join(dir, "ops.key")
	if err := os.WriteFile(keys, []byte(auth.Line(1, testKey)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-addr", "127.0.0.1:0", "-data", filepath.Join(dir, "data"), "-keys", keys, "-operator-addr", "127.0.0.1:0"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := run(ctx, args, os.Stdout); err == nil || !strings.Contains(err.Error(), "keygen -keys "+keys+" operator") {
		t.Fatalf("without a key of the operator's: %v, want the way to make one", err)
	}
	if err := keygen([]string{"-keys", keys, "operator", opsKey}, nil); err != nil {
		t.Fatal(err)
	}
	key, err := auth.ReadKeyFile(opsKey)
	if err != nil {
		t.Fatal(err)
	}
	in := start(t, filepath.Join(dir, "data"), "-keys", keys, "-operator-addr", "127.0.0.1:0")
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	ops := &http.Client{Transport: asKey{tr, key}, Timeout: 3 * waitFor}
	url := in.ops + "/v1/operator/trades/" + symbol + "?after=0"
	if res := fetch(ops, url); res.err != nil || res.status != http.StatusOK {
		t.Fatalf("GET %s: %d %s %v", url, res.status, res.body, res.err)
	}
	answer := make(chan outcome, 1)
	go func() { answer <- fetch(ops, url+"&wait=60") }()
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	if err := in.stop(t); err != nil || time.Since(began) > 5*time.Second {
		t.Fatalf("shutdown with a waiting operator: %v after %v", err, time.Since(began))
	}
	if res := <-answer; res.err != nil || errorCode(res.body) != "shutting_down" {
		t.Fatalf("the waiting operator got %d %s %v", res.status, res.body, res.err)
	}
}

// TestKillDuringOperatorCancel kills the engine up to three times while it
// cancels the 200,000 open orders of an account for the operator, each time
// once some of them have left the books, and asks again after the restart.
// They are so many that a kill comes long before the last cancel, also where
// the engine and the test share one slow CPU: of 6,000 none was left there.
// No order canceled before a kill is open after it, the last request cancels
// all that are left and says how many, and the orders of the other account
// stay as they are. With few orders left a kill can come after the last
// cancel or after the answer, and then none may be open. The first one must
// find orders left.
func TestKillDuringOperatorCancel(t *testing.T) { eachWay(t, killDuringOperatorCancel) }

func killDuringOperatorCancel(t *testing.T, idle []string) {
	each := []int{100_000, 3000} // orders of an account on a symbol
	bin := buildEngine(t)
	dir := t.TempDir()
	f, flags := newFloor(t, 0, idle, "BTC-USD", "ETH-USD")
	placeOrders(t, dir, f.symbols, idle, each)
	p := startProcess(t, bin, dir, flags...)
	// resting counts the orders in both books, or returns -1 if the engine
	// is gone.
	resting := func() (n int) {
		for _, symbol := range f.symbols {
			var bk bookReply
			if res := fetch(f.accounts[0], p.base+"/v1/books/"+symbol+"?depth=1000"); res.err != nil || json.Unmarshal(res.body, &bk) != nil {
				return -1
			}
			for _, l := range bk.Bids {
				n += l.Orders
			}
		}
		return n
	}
	ask := func() outcome { return postTo(f.operator.client, p.ops+"/v1/operator/cancel", `{"account":1}`) }
	others := listOrders(t, f.accounts[1], p.base)
	rest := 2 * each[1] // those of the other account
	open := resting() - rest
	if open != 2*each[0] || len(others) != rest {
		t.Fatalf("%d and %d orders open, want %d and %d", open, len(others), 2*each[0], rest)
	}
	for kill := 0; kill < 3 && open > 0; kill++ {
		answer := make(chan outcome, 1)
		go func() { answer <- ask() }()
		seen := open // orders left in the books before the kill
		for seen == open && len(answer) == 0 {
			seen = resting() - rest
		}
		p.kill(t)
		res := <-answer
		p = startProcess(t, bin, dir, flags...)
		left := resting() - rest
		if left < 0 || left >= open || kill == 0 && left == 0 {
			t.Fatalf("kill %d: %d orders open, %d were before it; want some of them canceled", kill, left, open)
		}
		if left > seen {
			t.Fatalf("kill %d: %d orders open, and %d were left before it", kill, left, seen)
		}
		if res.err == nil && left != 0 {
			t.Fatalf("kill %d: %d orders open after the answer %s", kill, left, res.body)
		}
		t.Logf("kill %d: %d of %d orders left", kill, left, open)
		open = left
	}
	if res, want := ask(), fmt.Sprintf(`{"canceled":%d}`, open); res.err != nil || strings.TrimSpace(string(res.body)) != want {
		t.Fatalf("after the kills: %d %s %v, want %s", res.status, res.body, res.err, want)
	}
	if left := listOrders(t, f.accounts[0], p.base); len(left) != 0 {
		t.Fatalf("%d orders open after the answer", len(left))
	}
	if now := listOrders(t, f.accounts[1], p.base); !slices.Equal(now, others) {
		t.Fatalf("the other account has %d orders open, it had %d, or they changed", len(now), len(others))
	}
}

// placeOrders gives the new data directory dir each[a] resting orders of
// account a+1 on each of symbols, without HTTP.
func placeOrders(t *testing.T, dir string, symbols, idle []string, each []int) {
	t.Helper()
	e, err := engine.New(engine.Config{Symbols: slices.Concat(symbols, idle), DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	const senders = 16
	for a, orders := range each {
		for _, symbol := range symbols {
			for s := range senders {
				wg.Go(func() {
					for n := s; n < orders; n += senders {
						o := engine.NewOrder{Account: engine.Account(a + 1), Symbol: symbol, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: book.Price(1 + n%50), Qty: 1}
						if _, err := e.PlaceOrder(context.Background(), o); err != nil {
							t.Errorf("order of account %d on %s: %v", a+1, symbol, err)
							return
						}
					}
				})
			}
		}
	}
	wg.Wait()
	if err := e.Close(); err != nil || t.Failed() {
		t.Fatalf("placing the orders: %v", err)
	}
}

// TestKillDuringUpgrade kills the engine during its first start on a data
// directory of v0.2.1, at each of its first milliseconds and as soon as a
// file of the new version appears, and starts it again. Every order and
// trade must be there, as the sample's file says.
func TestKillDuringUpgrade(t *testing.T) {
	sample := filepath.Join("..", "..", "internal", "engine", "testdata", "v021")
	var said struct {
		Trades map[string][][7]uint64
		Open   map[string][][4]any
	}
	b, err := os.ReadFile(sample + ".json")
	if err == nil {
		err = json.Unmarshal(b, &said)
	}
	if err != nil {
		t.Fatal(err)
	}
	bin := buildEngine(t)
	f, flags := newFloor(t, 0, nil, "BTC-USD", "ETH-USD", "SOL-USD")
	begun := 0
	for n := range 40 {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(sample)); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"-addr", "127.0.0.1:0", "-data", dir}, flags...)
		first := &process{cmd: exec.Command(bin, args...)}
		if err := first.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		isNew := func() bool { // a segment of this version, or its temporary file
			names, err := filepath.Glob(filepath.Join(dir, "*.seg*"))
			return err != nil || slices.ContainsFunc(names, func(name string) bool {
				_, err := os.Stat(filepath.Join(sample, filepath.Base(name)))
				return err != nil
			})
		}
		if n%2 == 0 {
			time.Sleep(time.Duration(n/2) * time.Millisecond)
		} else {
			for began := time.Now(); !isNew() && time.Since(began) < waitFor; {
			}
		}
		first.kill(t)
		if isNew() {
			begun++
		}
		p := startProcess(t, bin, dir, flags...)
		f.operator.trades = make([][]settled, len(f.symbols))
		for i, s := range f.symbols {
			f.operator.next(p.ops, f.symbols, i, 0)
			var got [][7]uint64
			for _, tr := range f.operator.trades[i] {
				got = append(got, [7]uint64{tr.TradeID, uint64(tr.Price), uint64(tr.Qty), tr.Taker, tr.Maker, uint64(tr.TakerAccount), uint64(tr.MakerAccount)})
			}
			if want := said.Trades[s]; !slices.Equal(got, want) {
				t.Fatalf("kill %d: %s has trades %v, want %v", n, s, got, want)
			}
		}
		for a, c := range f.accounts {
			var got [][4]any
			for _, o := range listOrders(t, c, p.base) {
				got = append(got, [4]any{float64(o.OrderID), float64(o.FilledQty), float64(o.RemainingQty), o.ClientID})
			}
			if want := said.Open[fmt.Sprint(a+1)]; !slices.Equal(got, want) {
				t.Fatalf("kill %d: account %d has open orders %v, want %v", n, a+1, got, want)
			}
		}
		p.kill(t)
	}
	t.Logf("%d of 40 kills came after the first file of this version", begun)
}
