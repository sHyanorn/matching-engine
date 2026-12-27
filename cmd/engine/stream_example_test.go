package main

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// exampleClient builds the program that docs/API.md gives as an example of a
// client of the channel orders.
func exampleClient(t *testing.T) string {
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
	cmd   *exec.Cmd
	lines chan string
}

func startClient(t *testing.T, bin, dir, addr string, key auth.Key) *clientProcess {
	t.Helper()
	c := &clientProcess{cmd: exec.Command(bin), lines: make(chan string, 100)}
	c.cmd.Dir = dir
	c.cmd.Env = append(os.Environ(), "ENGINE="+addr, "KEY="+key.String())
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.kill)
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

// TestExampleClient runs the client of docs/API.md through what the text
// around it says: it starts, has the machine crash and lose an order without
// events, is stopped while an order of its account trades, has the engine
// killed under it, comes back with a place the engine does not know, and then
// finds an order that has ended and one it never heard of. It says everything
// once.
func TestExampleClient(t *testing.T) {
	client, bin := exampleClient(t), buildEngine(t)
	data, dir := t.TempDir(), t.TempDir()
	f, flags := newFloor(t, 0, nil, symbol)
	key := f.accounts[0].Transport.(asKey).key
	p := startProcess(t, bin, data, flags...)
	addr := strings.TrimPrefix(p.base, "http://")
	flags = append(flags, "-addr", addr) // the same after a restart
	send := func(account int, side string, qty int) uint64 {
		t.Helper()
		body := fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":100,"qty":%d}`, symbol, side, qty)
		return place(t, f.accounts[account-1], p.base, body).Order.OrderID
	}

	first := send(1, "sell", 10)
	log := filepath.Join(data, symbol+".0000000000000001.seg")
	before, err := os.Stat(log)
	if err != nil {
		t.Fatal(err)
	}
	lost := send(1, "sell", 1)
	c := startClient(t, client, dir, addr, key)
	c.says(t, fmt.Sprintf("order %d is open, 0 filled", first), fmt.Sprintf("order %d is open, 0 filled", lost), "following")
	p.kill(t)
	if err := os.Truncate(log, before.Size()); err != nil {
		t.Fatal(err)
	}
	p = startProcess(t, bin, data, flags...)
	c.says(t, fmt.Sprintf("order %d is not known any more", lost))
	send(2, "buy", 3)
	c.says(t, fmt.Sprintf("order %d: sell 3 at 100, 3 filled", first))

	path := filepath.Join(dir, "state.json")
	// stop kills the client once it has kept the place of its nth event: it
	// says a line first, and would say it again.
	stop := func(n int) (state string) {
		t.Helper()
		kept := fmt.Sprintf(`{"Places":{%q:"%d:`, symbol, n)
		for deadline := time.Now().Add(waitFor); !strings.HasPrefix(state, kept); time.Sleep(time.Millisecond) {
			b, err := os.ReadFile(path)
			if time.Now().After(deadline) {
				t.Fatalf("the client's state is %s, %v; want it to begin with %s", b, err, kept)
			}
			state = string(b)
		}
		c.kill()
		return state
	}
	stop(1)
	send(2, "buy", 1)
	send(2, "buy", 2)
	c = startClient(t, client, dir, addr, key)
	c.says(t, fmt.Sprintf("order %d: sell 1 at 100, 4 filled", first), fmt.Sprintf("order %d: sell 2 at 100, 6 filled", first))

	p.kill(t)
	p = startProcess(t, bin, data, flags...)
	send(2, "buy", 1)
	c.says(t, fmt.Sprintf("order %d: sell 1 at 100, 7 filled", first))

	head, tail, _ := strings.Cut(stop(4), `"4:`)
	_, tail, _ = strings.Cut(tail, `"`)
	if err := os.WriteFile(path, []byte(head+`"4:4"`+tail), 0o600); err != nil { // a place of another history
		t.Fatal(err)
	}
	second := send(1, "sell", 5)
	send(2, "buy", 4) // 3 of the first, which ends, and 1 of the second
	c = startClient(t, client, dir, addr, key)
	c.says(t, symbol+": unknown_place, reading the orders", fmt.Sprintf("order %d is open, 1 filled", second), fmt.Sprintf("order %d is filled, 10 filled", first))
	send(2, "buy", 4)
	c.says(t, fmt.Sprintf("order %d: sell 4 at 100, 5 filled", second), fmt.Sprintf("order %d is filled, 5 filled", second))
	if res := deleteOrder(&http.Client{Transport: f.accounts[0].Transport}, p.base, send(1, "sell", 1)); res.status != http.StatusOK {
		t.Fatalf("cancel: %d %s %v", res.status, res.body, res.err)
	}
	line := <-c.lines
	if !strings.HasSuffix(line, " is canceled, 0 filled") {
		t.Fatalf("after a cancel the client says %q", line)
	}
}

// TestExampleClientCutWhileItReads: the way to the engine breaks while the
// client of docs/API.md reads its open orders for the first time, and an order
// that it has said is open ends before it begins again. It says so.
func TestExampleClientCutWhileItReads(t *testing.T) {
	const orders = 1001 // two pages
	client, bin := exampleClient(t), buildEngine(t)
	f, flags := newFloor(t, 0, nil, symbol)
	p := startProcess(t, bin, t.TempDir(), flags...)
	var ids []uint64
	for range orders {
		body := fmt.Sprintf(`{"symbol":%q,"side":"sell","type":"limit","price":100,"qty":1}`, symbol)
		ids = append(ids, place(t, f.accounts[0], p.base, body).Order.OrderID)
	}
	engine, err := url.Parse(p.base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(engine)
	cut := false
	network := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cut || !r.URL.Query().Has("after") {
			forward.ServeHTTP(w, r)
			return
		}
		// The first request for the second page. The client sends the next one
		// once it has the answer.
		cut = true
		if res := deleteOrder(f.accounts[0], p.base, ids[0]); res.status != http.StatusOK {
			t.Errorf("cancel: %d %s %v", res.status, res.body, res.err)
		}
		http.Error(w, "the engine is gone", http.StatusBadGateway)
	}))
	t.Cleanup(network.Close)
	c := startClient(t, client, t.TempDir(), strings.TrimPrefix(network.URL, "http://"), f.accounts[0].Transport.(asKey).key)
	open := map[string]bool{}
	for line := ""; line != "following"; {
		select {
		case line = <-c.lines:
		case <-time.After(waitFor):
			t.Fatal("the client does not follow")
		}
		order, what, _ := strings.Cut(line, " is ")
		switch what {
		case "open, 0 filled":
			open[order] = true
		case "canceled, 0 filled":
			delete(open, order)
		}
	}
	if len(open) != orders-1 || open[fmt.Sprintf("order %d", ids[0])] {
		t.Errorf("the client has said of %d orders that they are open and not that they ended, want the %d others than the one canceled", len(open), orders-1)
	}
}

// TestExampleClientManySymbols: the client of docs/API.md begins with events
// on 300 symbols, whose places do not fit in one message. It keeps them all,
// so that after a break it says what is new and nothing of before.
func TestExampleClientManySymbols(t *testing.T) {
	client, bin, dir := exampleClient(t), buildEngine(t), t.TempDir()
	var symbols []string
	for i := range 300 {
		symbols = append(symbols, fmt.Sprintf("S%d", i))
	}
	f, flags := newFloor(t, 0, nil, symbols...)
	p := startProcess(t, bin, t.TempDir(), flags...)
	addr, key := strings.TrimPrefix(p.base, "http://"), f.accounts[0].Transport.(asKey).key
	trade := func(symbol string) (bought uint64) {
		t.Helper()
		for i, side := range []string{"sell", "buy"} {
			body := fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":100,"qty":1}`, symbol, side)
			bought = place(t, f.accounts[1-i], p.base, body).Order.OrderID
		}
		return bought
	}
	for _, s := range symbols {
		trade(s)
	}
	c := startClient(t, client, dir, addr, key)
	c.says(t, "following")
	for deadline := time.Now().Add(waitFor); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "state.json")); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	c.kill()
	id := trade(symbols[100]) // its place comes in the first message
	c = startClient(t, client, dir, addr, key)
	c.says(t, fmt.Sprintf("order %d: buy 1 at 100, 1 filled", id), fmt.Sprintf("order %d is filled, 1 filled", id))
	select {
	case line := <-c.lines:
		t.Errorf("then the client says %q", line)
	case <-time.After(200 * time.Millisecond):
	}
}
