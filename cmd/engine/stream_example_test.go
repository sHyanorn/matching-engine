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

// tellingClient is exampleClient with a client that comes back at once, keeps
// the places that go with its positions, and says all it knows when it reads
// a line with a question mark.
func tellingClient(t *testing.T, changes ...string) string {
	t.Helper()
	return exampleClient(t, append(changes,
		"time.Sleep(time.Second)", "time.Sleep(5 * time.Millisecond)",
		"Type, Symbol, Reason, Message string\n", "Type, Symbol, Reason, Message, Place string\nAfter map[string]string\n",
		"\t\ta.mu.Unlock()\n", "\t\ta.saw(m, err)\n\t\ta.mu.Unlock()\n",
		"a.place(bytes.Clone(in.Bytes()))", "if in.Text() == ask { a.tell() } else { a.place(bytes.Clone(in.Bytes())) }",
		"func main() {", `
const ask = "?"

var (
	places, coming = map[string]string{}, map[string]string{}
	messages, joins int
)

func (a *account) saw(m message, err error) {
	messages++
	for _, e := range m.Events {
		if e.Type == "triggered" {
			fmt.Println("triggered")
		}
	}
	maps.Copy(coming, m.After)
	switch {
	case err != nil:
		coming = map[string]string{}
	case m.Type == "subscribed":
		places, coming, messages = coming, map[string]string{}, 0
		joins++
	case m.Place != "":
		places[m.Symbol] = m.Place
	case m.Type == "reset":
		delete(places, m.Symbol)
	}
}

func (a *account) tell() {
	a.mu.Lock()
	defer a.mu.Unlock()
	data, _ := json.Marshal(map[string]any{"follows": a.conn != nil, "places": places, "messages": messages, "joins": joins,
		"positions": a.positions, "open": a.open, "sent": a.sent})
	fmt.Printf("%s%s\n", ask, data)
}

func main() {`)...)
}

// clientState is what it says.
type clientState struct {
	Follows   bool
	Places    map[string]string
	Messages  int // since it has come back
	Joins     int // how often it has
	Positions map[string]int64
	Open      map[uint64]bool
	Sent      map[string]json.RawMessage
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

// state asks a client of tellingClient what it knows.
func (c *clientProcess) state(t *testing.T) (s clientState) {
	t.Helper()
	if _, err := fmt.Fprintln(c.stdin, "?"); err != nil {
		t.Fatal(err)
	}
	for timeout := time.After(waitFor); ; {
		select {
		case line := <-c.lines:
			if said, ok := strings.CutPrefix(line, "?"); ok {
				if err := json.Unmarshal([]byte(said), &s); err != nil {
					t.Fatalf("the client says %s: %v", said, err)
				}
				return s
			}
		case <-timeout:
			t.Fatal("the client does not say what it knows")
		}
	}
}

// orders has the client send an order, and returns its ID.
func (c *clientProcess) orders(t *testing.T, name, side string, price, qty int, status string, more ...string) (id uint64) {
	t.Helper()
	c.types(t, name, side, price, qty, more...)
	line := <-c.lines
	if n, _ := fmt.Sscanf(line, name+": order %d "+status, &id); n != 1 {
		t.Fatalf("the client says %q of its order %s, want it %s", line, name, status)
	}
	return id
}

// types gives the client an order, with more fields if there are any.
func (c *clientProcess) types(t *testing.T, name, side string, price, qty int, more ...string) {
	t.Helper()
	if _, err := fmt.Fprintf(c.stdin, `{"symbol":%q,"side":%q,"type":"limit","price":%d,"qty":%d,"client_id":%q%s}`+"\n", symbol, side, price, qty, name, strings.Join(more, "")); err != nil {
		t.Fatal(err)
	}
}

// gate passes the requests of a client on to the engine at base, each one
// once before has returned, unless that has answered it, and returns its
// address. While base is empty there is no engine.
func gate(t *testing.T, base *atomic.Pointer[string], before func(w http.ResponseWriter, r *http.Request) (answered bool)) (addr string) {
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
		if before(w, r) {
			return
		}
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

// TestExampleClient runs the client of docs/API.md through what a random
// history does not meet: what it prints, an order that trades while nobody
// gets its answer and one that does not arrive, one sent again to an engine
// without its key or its symbol, its end as it tells of an answer, a reset
// while it follows, and stop orders, one of which first has no room.
func TestExampleClient(t *testing.T) {
	bin, data, dir := buildEngine(t), t.TempDir(), t.TempDir()
	program := tellingClient(t, "r.Order.Status, r.Error.Code)\n", "r.Order.Status, r.Error.Code)\nif id == \"last\" { os.Exit(0) }\n")
	f, flags := newFloor(t, 0, nil, symbol)
	own, other := f.accounts[1], f.accounts[2] // another floor has other keys for these
	flags = append(flags, "-trades", "100", "-max-stops", "1")
	p := startProcess(t, bin, data, flags...)
	var base atomic.Pointer[string]
	base.Store(&p.base)
	var sending atomic.Pointer[func(body string)] // called with each order of the client before it is passed on
	pass := func(string) {}
	sending.Store(&pass)
	addr := gate(t, &base, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body) // it is short, and the client may be gone
			r.Body = io.NopCloser(bytes.NewReader(body))
			(*sending.Load())(string(body))
		}
		return false
	})
	start := func() *clientProcess { return startClient(t, program, dir, addr, own.Transport.(asKey).key) }
	buy := func(qty int) {
		place(t, other, p.base, fmt.Sprintf(`{"symbol":%q,"side":"buy","type":"limit","price":100,"qty":%d}`, symbol, qty))
	}

	c := start()
	c.says(t, "following: positions map[] open orders map[]")
	id := c.orders(t, "c1", "sell", 100, 10, "open")
	buy(3)
	c.says(t, symbol+": position -3")
	buy(7)
	c.says(t, fmt.Sprintf("order %d is filled", id), symbol+": position -10")

	// The client is gone before it has the answer. It knows again of an order
	// that arrived, and sends one that did not.
	lose := func(name string, arrives bool, more ...string) {
		gone := make(chan struct{})
		atOnce := func(body string) {
			if arrives {
				postTo(own, p.base+"/v1/orders", body)
			}
			base.Store(new(string))
			c.kill()
			close(gone)
		}
		sending.Store(&atOnce)
		c.types(t, name, "sell", 100, 5, more...)
		<-gone
		sending.Store(&pass)
		base.Store(&p.base)
	}
	buy(5)
	lose("c2", true)
	c = start()
	if line := <-c.lines; !strings.HasSuffix(line, " filled") {
		t.Fatalf("the client says %q, want that c2 is filled", line)
	}
	c.says(t, "following: positions map["+symbol+":-15] open orders map[]")
	lose("c3", false)
	c = start()
	line := <-c.lines
	if n, _ := fmt.Sscanf(line, "c3: order %d open", &id); n != 1 {
		t.Fatalf("the client says %q, want that c3 is open", line)
	}
	c.says(t, fmt.Sprintf("following: positions map[%s:-15] open orders map[%d:true]", symbol, id))

	// It ends as it tells of an answer, and does not send that order again.
	c.types(t, "last", "sell", 100, 0)
	c.says(t, "last: order 0 invalid_qty")
	c.kill()
	c = start()
	c.says(t, fmt.Sprintf("following: positions map[%s:-15] open orders map[%d:true]", symbol, id))

	// It sends an order that is open again to an engine without its key, and
	// then to one without the symbol. Neither answer speaks of that order.
	_, others := newFloor(t, 0, nil, symbol)
	stranger := startProcess(t, bin, t.TempDir(), others...)
	without := startProcess(t, bin, t.TempDir(), append([]string{"-symbols", "OTHER"}, flags[2:]...)...)
	lose("c7", true)
	came := make(chan struct{})
	moved := func(string) {
		sending.Store(&pass)
		base.Store(&stranger.base)
		close(came)
	}
	sending.Store(&moved)
	c = start()
	<-came
	c.state(t) // it has the answer
	base.Store(&without.base)
	c.says(t, "following: positions map["+symbol+":-15] open orders map[]")
	base.Store(&p.base)
	without.kill(t)
	var c7 uint64
	line = <-c.lines
	if n, _ := fmt.Sscanf(line, "c7: order %d open", &c7); n != 1 {
		t.Fatalf("the client says %q, want that c7 is open", line)
	}
	c.says(t, fmt.Sprintf("following: positions map[%s:-15] open orders map[%d:true %d:true]", symbol, id, c7))

	// While it waits for an answer more happens than the engine holds.
	far, near := c.orders(t, "c4", "sell", 200, 1, "open"), c.orders(t, "c5", "sell", 100, 5000, "open")
	meanwhile := func(string) {
		var buyers sync.WaitGroup
		for range 8 {
			buyers.Go(func() {
				for range 3000 / 8 {
					postTo(other, p.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":"buy","type":"limit","price":100,"qty":1}`, symbol))
				}
			})
		}
		buyers.Wait()
		deleteOrder(own, p.base, far)
	}
	sending.Store(&meanwhile)
	c.types(t, "c6", "buy", 1, 1)
	c.comesTo(t, symbol+": reset, dropped")
	c.says(t, symbol+": position -3015")
	sending.Store(&pass)
	open := c.state(t).Open
	if delete(open, near); len(open) != 1 || open[far] || open[id] {
		t.Errorf("after the reset the open orders are %v and %d, want c6 and that one", open, near)
	}

	// A parked order is open from the answer on. While it is, the account has no
	// room for another. The client asks for that one again after each break, as a
	// copy without an answer can still arrive.
	const stop = `,"stop_price":50`
	parked := c.orders(t, "c8", "sell", 1, 1, "parked", stop)
	if s := c.state(t); !s.Open[parked] {
		t.Errorf("the client has the open orders %v, want its parked order %d too", s.Open, parked)
	}
	lose("c9", false, stop)
	c = start()
	if line := <-c.lines; !strings.HasPrefix(line, "following") {
		t.Errorf("the client says %q of an order that has no room", line)
	}
	if s := c.state(t); s.Sent["c9"] == nil || !s.Open[parked] {
		t.Errorf("the client waits for %v and has the open orders %v, want c9 and %d", s.Sent, s.Open, parked)
	}
	deleteOrder(own, p.base, parked)
	c.comesTo(t, fmt.Sprintf("order %d is canceled", parked))
	c.kill()
	c = start()
	if line := <-c.lines; !strings.HasPrefix(line, "c9: ") || !strings.HasSuffix(line, " parked") {
		t.Errorf("the client says %q, want that c9 is parked", line)
	}
}
