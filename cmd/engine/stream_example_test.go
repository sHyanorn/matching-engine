package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// exampleClient builds the program that docs/API.md gives as an example of a
// client of the channel orders, with changes to its text: pairs of what is
// there and what comes in its place.
func exampleClient(t *testing.T, changes ...string) string {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "API.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(strings.ReplaceAll(string(doc), "\r\n", "\n"), "\n### An example client\n")
	_, program, _ := strings.Cut(section, "\n```go\n")
	program, _, ok := strings.Cut(program, "\n```\n")
	if !ok {
		t.Fatal("docs/API.md has no program under \"An example client\"")
	}
	for i := 0; i < len(changes); i += 2 {
		if !strings.Contains(program, changes[i]) {
			t.Fatalf("the program has no %q", changes[i])
		}
	}
	program = strings.NewReplacer(changes...).Replace(program)
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "client.go"), filepath.Join(dir, "client.exe") // Windows needs the ending
	if err := os.WriteFile(src, []byte(program+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"vet", src}, {"build", "-o", bin, src}} {
		if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
	return bin
}

// clientProcess is the example running.
type clientProcess struct {
	cmd    *exec.Cmd
	stdin  io.Writer
	lines  chan string
	stderr bytes.Buffer
}

func startClient(t *testing.T, bin, dir, addr string, key auth.Key) *clientProcess {
	t.Helper()
	c := &clientProcess{cmd: exec.Command(bin), lines: make(chan string, 100)}
	c.cmd.Dir = dir
	c.cmd.Env = append(os.Environ(), "ENGINE="+addr, "KEY="+key.String())
	c.cmd.Stderr = &c.stderr
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if c.stdin, err = c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.kill()
		if log := c.stderr.Bytes(); t.Failed() {
			t.Logf("the end of the log of client %d:\n%s", c.cmd.Process.Pid, log[max(0, len(log)-1000):])
		}
	})
	go func() {
		defer close(c.lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			c.lines <- sc.Text()
		}
	}()
	return c
}

func (c *clientProcess) kill() {
	_ = c.cmd.Process.Kill() // it may have ended
	_ = c.cmd.Wait()
}

func (c *clientProcess) says(t *testing.T, want ...string) {
	t.Helper()
	for _, w := range want {
		select {
		case got := <-c.lines:
			if got != w {
				t.Fatalf("the client says %q, want %q", got, w)
			}
		case <-time.After(waitFor):
			t.Fatalf("the client does not say %q", w)
		}
	}
}

// comesTo waits until the client says want, whatever it says before.
func (c *clientProcess) comesTo(t *testing.T, want string) {
	t.Helper()
	for timeout := time.After(waitFor); ; {
		select {
		case got, more := <-c.lines:
			if got == want {
				return
			}
			if !more {
				t.Fatalf("the client ended before it said %q", want)
			}
		case <-timeout:
			t.Fatalf("the client does not say %q", want)
		}
	}
}

// orders has the client send an order at 100, and returns its ID.
func (c *clientProcess) orders(t *testing.T, name, side string, qty int, status string) (id uint64) {
	t.Helper()
	c.types(t, name, side, qty)
	line := <-c.lines
	if n, _ := fmt.Sscanf(line, name+": order %d "+status, &id); n != 1 {
		t.Fatalf("the client says %q of its order %s, want it %s", line, name, status)
	}
	return id
}

func (c *clientProcess) types(t *testing.T, name, side string, qty int) {
	t.Helper()
	if _, err := fmt.Fprintf(c.stdin, `{"symbol":%q,"side":%q,"type":"limit","price":100,"qty":%d,"client_id":%q}`+"\n", symbol, side, qty, name); err != nil {
		t.Fatal(err)
	}
}

// gate passes the requests of a client on to the engine at base, each one
// once before has returned, and returns its address. While base is empty
// there is no engine.
func gate(t *testing.T, base *atomic.Pointer[string], before func(r *http.Request)) (addr string) {
	forward := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			engine, err := url.Parse(*base.Load())
			if err != nil {
				t.Error(err)
			}
			r.SetURL(engine)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before(r)
		if *base.Load() == "" {
			http.Error(w, "the engine is gone", http.StatusBadGateway)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	s.Config.ErrorLog = forward.ErrorLog
	s.Start()
	t.Cleanup(s.CloseClientConnections)
	return s.Listener.Addr().String()
}

// desk is an engine with one symbol, and a client of its account 1.
type desk struct {
	*testing.T
	f       *floor
	bin     string
	flags   []string
	data    string // the engine's directory
	p       *process
	base    atomic.Pointer[string]
	program string
	dir     string // the client's
}

func newDesk(t *testing.T, bin, program string, flags ...string) *desk {
	d := &desk{T: t, bin: bin, data: t.TempDir(), program: program, dir: t.TempDir()}
	d.f, d.flags = newFloor(t, 0, nil, symbol)
	d.flags = append(d.flags, flags...)
	d.startEngine()
	return d
}

func (d *desk) startEngine() {
	d.Helper()
	d.p = startProcess(d.T, d.bin, d.data, d.flags...)
	d.base.Store(&d.p.base)
}

// client starts the client. Its requests go through before, if there is one.
func (d *desk) client(before func(r *http.Request)) *clientProcess {
	d.Helper()
	addr := strings.TrimPrefix(d.p.base, "http://")
	if before != nil {
		addr = gate(d.T, &d.base, before)
	}
	return startClient(d.T, d.program, d.dir, addr, d.f.accounts[0].Transport.(asKey).key)
}

// relay returns an address of the engine from which the client gets only the
// first messages of the stream. It calls before once, when the client asks for
// its open orders.
func (d *desk) relay(messages int, before func()) (addr string) {
	d.Helper()
	engine, err := url.Parse(d.p.base)
	if err != nil {
		d.Fatal(err)
	}
	var once sync.Once
	forward := httputil.NewSingleHostReverseProxy(engine)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/stream" {
			if r.URL.Path == "/v1/orders" {
				once.Do(before)
			}
			forward.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		from, _, err := websocket.Dial(ctx, "ws://"+engine.Host+"/v1/stream", &websocket.DialOptions{HTTPClient: d.f.accounts[0]})
		if err != nil {
			return
		}
		defer func() { _ = from.CloseNow() }()
		to, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = to.CloseNow() }()
		_, data, err := to.Read(ctx) // the subscription
		if err == nil {
			err = from.Write(ctx, websocket.MessageText, data)
		}
		for i := 0; i < messages && err == nil; i++ {
			if _, data, err = from.Read(ctx); err == nil {
				err = to.Write(ctx, websocket.MessageText, data)
			}
		}
		_, _, _ = to.Read(ctx) // until the client is gone
	}))
	d.Cleanup(s.CloseClientConnections)
	return s.Listener.Addr().String()
}

// order places an order of account, and not through the client.
func (d *desk) order(account int, side string, price, qty int) {
	d.Helper()
	place(d.T, d.f.accounts[account-1], d.p.base, fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":%d,"qty":%d}`, symbol, side, price, qty))
}

// saved waits until the client's state has what in it: it prints first.
func (d *desk) saved(what string) {
	d.Helper()
	for deadline := time.Now().Add(waitFor); ; time.Sleep(time.Millisecond) {
		data, err := os.ReadFile(filepath.Join(d.dir, "state.json"))
		if strings.Contains(string(data), what) {
			return
		}
		if time.Now().After(deadline) {
			d.Fatalf("the client's state is %s, %v; want %s in it", data, err, what)
		}
	}
}

// edit changes a field of the state while the client is not running.
func (d *desk) edit(field string, change func(old string) string) {
	d.Helper()
	path, state := filepath.Join(d.dir, "state.json"), map[string]json.RawMessage{}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &state)
	}
	if err == nil {
		state[field] = json.RawMessage(change(string(state[field])))
		data, err = json.Marshal(state)
	}
	if err == nil {
		err = os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		d.Fatal(err)
	}
}

// operatorsRow puts the position after the newest trade in place of the
// client's ledger.
func (d *desk) operatorsRow(side string, qty int) {
	d.Helper()
	var newest struct {
		Trades []struct {
			ID uint64 `json:"trade_id"`
			TS int64  `json:"ts"`
		}
	}
	decode(d.T, get(d.T, d.f.accounts[0], d.p.base+"/v1/trades/"+symbol+"?limit=1"), &newest)
	d.edit("Ledger", func(string) string {
		return fmt.Sprintf(`{%q:[{"trade_id":%d,"ts":%d,"side":%q,"qty":%d}]}`, symbol, newest.Trades[0].ID, newest.Trades[0].TS, side, qty)
	})
}

// losePlace gives the client a place of a history that was undone.
func (d *desk) losePlace() {
	d.Helper()
	d.edit("Places", func(string) string { return fmt.Sprintf(`{%q:"1:1"}`, symbol) })
}

// TestExampleClient runs the client of docs/API.md through what a random
// history does not meet: what it prints, an order that trades while nobody
// gets its answer and that no fill tells of, trades that the engine no longer
// has, after which the operator gives the position, and a trade that is
// undone without a reset.
func TestExampleClient(t *testing.T) {
	d := newDesk(t, buildEngine(t), exampleClient(t), "-trades", "4")
	row := func(id uint64, side string, qty, position int) string {
		return fmt.Sprintf("%s: order %d %s %d at 100, position %d", symbol, id, side, qty, position)
	}
	c := d.client(nil)
	c.says(t, "following")
	id := c.orders(t, "c1", "sell", 10, "open")
	d.order(2, "buy", 100, 3)
	c.says(t, row(id, "sell", 3, -3))
	d.order(2, "buy", 100, 7)
	c.says(t, row(id, "sell", 7, -10), fmt.Sprintf("order %d is filled", id))
	d.saved(fmt.Sprintf(`{%q:"3:`, symbol))
	c.kill()

	// The next order fills at once, and the client is gone before the answer.
	d.order(2, "sell", 100, 5)
	engine, err := url.Parse(d.p.base)
	if err != nil {
		t.Fatal(err)
	}
	forward, gone := httputil.NewSingleHostReverseProxy(engine), make(chan struct{})
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			defer close(gone)
			w = httptest.NewRecorder()
			defer c.kill()
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(network.Close)
	c = startClient(t, d.program, d.dir, strings.TrimPrefix(network.URL, "http://"), d.f.accounts[0].Transport.(asKey).key)
	c.says(t, "following")
	c.types(t, "c2", "buy", 5)
	<-gone
	d.losePlace()
	c = d.client(nil)
	line := <-c.lines
	if n, _ := fmt.Sscanf(line, "c2: order %d filled", &id); n != 1 {
		t.Fatalf("the client says %q, want that c2 is filled", line)
	}
	c.says(t, "following", symbol+": reset, unknown_place", symbol+": read the trades, position -5")

	// An order trades while the client is away, and the engine drops the trade.
	id = c.orders(t, "c3", "sell", 2, "open")
	d.order(2, "buy", 100, 1)
	c.says(t, row(id, "sell", 1, -6))
	d.saved(`"qty":1,"Told":true}`)
	c.kill()
	for range 5 {
		d.order(3, "buy", 100, 1)
		d.order(2, "sell", 100, 1)
	}
	d.order(3, "buy", 100, 1)
	c = d.client(nil)
	c.says(t, fmt.Sprintf("order %d is not open any more", id), "following", symbol+": reset, dropped", "following", symbol+": reset, dropped")
	c.kill()
	if log := c.stderr.String(); !strings.Contains(log, symbol+": trades_dropped: ") {
		t.Errorf("the client logged %q", log)
	}
	d.operatorsRow("sell", 7)
	c = d.client(nil)
	read := symbol + ": read the trades, position -7"
	c.says(t, read, "following", symbol+": reset, dropped", read)
	id = c.orders(t, "c4", "sell", 2, "open")
	d.order(2, "buy", 100, 2)
	c.says(t, row(id, "sell", 2, -9), fmt.Sprintf("order %d is filled", id))

	// A crash undid a trade that no fill had told of, and there is no reset.
	d.saved(`"qty":2,"Told":true}`)
	c.kill()
	d.edit("Ledger", func(old string) string {
		return strings.Replace(old, "]", fmt.Sprintf(`,{"trade_id":99,"ts":1,"order_id":%d,"side":"sell","qty":1}]`, id), 1)
	})
	c = d.client(nil)
	c.says(t, symbol+": read the trades, position -9", "following")
}

// TestExampleClientReadsTrades has the client of docs/API.md read the public
// trades after a reset, and holds one rule of the reading in each part.
func TestExampleClientReadsTrades(t *testing.T) {
	bin := buildEngine(t)
	program := exampleClient(t)

	// It is done with the last trade that there was when it asked, so that it
	// gets back to the stream before the engine closes the connection.
	t.Run("of a symbol that goes on trading", func(t *testing.T) {
		d := newDesk(t, bin, program)
		c := d.client(nil)
		c.says(t, "following")
		id := c.orders(t, "c1", "sell", 5, "open")
		d.saved(fmt.Sprintf(`"%d":true`, id))
		c.kill()
		d.order(2, "buy", 100, 1)
		d.losePlace()
		stop, stopped := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
					postTo(d.f.accounts[1+i%2], d.p.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":99,"qty":1}`, symbol, []string{"buy", "sell"}[i%2]))
				}
			}
		}()
		c = d.client(func(r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/trades/") {
				time.Sleep(100 * time.Millisecond) // it is far away
			}
		})
		c.comesTo(t, symbol+": reset, unknown_place")
		d.order(3, "buy", 100, 4)
		c.comesTo(t, fmt.Sprintf("order %d is filled", id)) // only the stream says so
		close(stop)
		<-stopped
	})

	// What the client has only read goes when it reads again, so a page from
	// before a crash does no harm.
	t.Run("of an engine that loses some between two pages", func(t *testing.T) {
		d := newDesk(t, bin, exampleClient(t, "&limit=1000", "&limit=3"))
		c := d.client(nil)
		c.says(t, "following")
		id := c.orders(t, "c1", "sell", 20, "open")
		d.saved(fmt.Sprintf(`"%d":true`, id))
		c.kill()
		seg := filepath.Join(d.data, symbol+".0000000000000001.seg")
		d.order(2, "buy", 100, 1)
		first, err := os.Stat(seg)
		if err != nil {
			t.Fatal(err)
		}
		for range 4 {
			d.order(2, "buy", 100, 1)
		}
		d.losePlace()
		asked, crashed, n := make(chan struct{}), make(chan struct{}), atomic.Int64{}
		c = d.client(func(r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/trades/") && n.Add(1) == 2 {
				close(asked)
				<-crashed
			}
		})
		<-asked
		d.p.kill(t)
		if err := os.Truncate(seg, first.Size()); err != nil {
			t.Fatal(err)
		}
		d.startEngine()
		for range 4 {
			d.order(2, "buy", 100, 3)
		}
		close(crashed)
		c.comesTo(t, symbol+": read the trades, position -13")
	})

	// The first trade of the answer counts: a message of the stream can end
	// between the two fills of a trade of the account with itself.
	t.Run("after one side of a trade with itself", func(t *testing.T) {
		d := newDesk(t, bin, program, "-allow-self-trade")
		c := d.client(nil)
		c.says(t, "following")
		id := c.orders(t, "c1", "sell", 5, "open")
		c.orders(t, "c2", "buy", 5, "filled")
		c.comesTo(t, fmt.Sprintf("%s: order %d sell 5 at 100, position 0", symbol, id))
		d.saved(fmt.Sprintf(`{%q:"4:`, symbol))
		c.kill()
		d.edit("Ledger", func(old string) string { return old[:strings.LastIndex(old, ",{")] + "]}" })
		d.losePlace()
		c = d.client(nil)
		c.comesTo(t, symbol+": read the trades, position 0")
	})

	// The rows stand in the order of the trades. An order of another program
	// can come to light only with its fill, after a later trade was read.
	t.Run("before a fill of an earlier one", func(t *testing.T) {
		d := newDesk(t, bin, program)
		c := d.client(nil)
		c.says(t, "following")
		id := c.orders(t, "c1", "sell", 10, "open")
		d.order(2, "buy", 100, 1)
		c.says(t, fmt.Sprintf("%s: order %d sell 1 at 100, position -1", symbol, id))
		d.saved(`"Told":true}`)
		c.kill()
		d.order(2, "buy", 100, 1)
		d.losePlace()
		c = d.client(nil)
		c.comesTo(t, symbol+": read the trades, position -2")
		d.saved(`"Told":false}`)
		c.kill()

		// Another program sells 1 while the client is about to read, and then
		// c1 trades. The client gets no message after the first fill.
		d.order(2, "buy", 99, 1)
		seg := filepath.Join(d.data, symbol+".0000000000000001.seg")
		var third os.FileInfo
		var other orderReply
		traded := make(chan error, 1)
		c = startClient(t, program, d.dir, d.relay(2, func() {
			res := postTo(d.f.accounts[0], d.p.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":"sell","type":"limit","price":99,"qty":1}`, symbol))
			err := json.Unmarshal(res.body, &other)
			if err == nil {
				third, err = os.Stat(seg)
			}
			postTo(d.f.accounts[1], d.p.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":"buy","type":"limit","price":100,"qty":1}`, symbol))
			traded <- err
		}), d.f.accounts[0].Transport.(asKey).key)
		c.comesTo(t, "following")
		if err := <-traded; err != nil {
			t.Fatal(err)
		}
		c.comesTo(t, fmt.Sprintf("%s: order %d sell 1 at 99, position -4", symbol, other.Order.OrderID))
		d.saved(`"price":99,"qty":1,"Told":true}`)
		c.kill()

		d.p.kill(t)
		if err := os.Truncate(seg, third.Size()); err != nil {
			t.Fatal(err)
		}
		d.startEngine()
		c = d.client(nil)
		c.comesTo(t, "following")
		d.order(2, "buy", 100, 2)
		c.comesTo(t, fmt.Sprintf("%s: order %d sell 2 at 100, position -5", symbol, id))
	})

	// The engine has forgotten the old orders of the account and still has
	// their trades, which then look like those of others.
	t.Run("of an account that has traded before", func(t *testing.T) {
		const symbols, remembers = 1000, 25_600 // ended orders for each symbol
		list := symbol
		for i := range symbols - 1 {
			list += fmt.Sprintf(",IDLE-%d", i)
		}
		d := newDesk(t, bin, program, "-symbols", list)
		d.order(2, "sell", 100, 3)
		d.order(1, "buy", 100, 3)
		var others sync.WaitGroup
		for range 8 {
			others.Go(func() {
				for range remembers / 8 {
					postTo(d.f.accounts[1], d.p.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":"buy","type":"limit","tif":"ioc","price":1,"qty":1}`, symbol))
				}
			})
		}
		others.Wait()
		c := d.client(nil)
		c.says(t, "following", symbol+": reset, dropped", "following", symbol+": reset, dropped")
		c.kill()
		if log := c.stderr.String(); !strings.Contains(log, symbol+": the account has traded here before") {
			t.Errorf("the client logged %q", log)
		}
		d.operatorsRow("buy", 3)
		c = d.client(nil)
		read := symbol + ": read the trades, position 3"
		c.says(t, read, "following", symbol+": reset, dropped", read)
		id := c.orders(t, "c1", "sell", 1, "open")
		d.order(2, "buy", 100, 1)
		c.says(t, fmt.Sprintf("%s: order %d sell 1 at 100, position 2", symbol, id), fmt.Sprintf("order %d is filled", id))
	})

	// The place counts an event that no order known to the client explains.
	t.Run("with an order that another program of the account sent", func(t *testing.T) {
		d := newDesk(t, bin, program)
		c := d.client(nil)
		c.says(t, "following")
		d.saved(fmt.Sprintf(`"%d":true`, c.orders(t, "c1", "sell", 5, "open")))
		c.kill()
		d.order(2, "sell", 99, 1)
		d.order(1, "buy", 99, 1)
		d.losePlace()
		c = d.client(nil)
		read := symbol + ": read the trades, position 0"
		c.says(t, "following", symbol+": reset, unknown_place", read, "following", symbol+": reset, unknown_place", read)
		c.kill()
		if log := c.stderr.String(); !strings.Contains(log, symbol+": 2 events of the account are not known here") {
			t.Errorf("the client logged %q", log)
		}
	})
}
