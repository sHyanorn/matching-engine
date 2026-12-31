package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

// orders has the client send an order at 100, and returns its ID.
func (c *clientProcess) orders(t *testing.T, name, side string, qty int, status string) (id uint64) {
	t.Helper()
	if _, err := fmt.Fprintf(c.stdin, `{"symbol":%q,"side":%q,"type":"limit","price":100,"qty":%d,"client_id":%q}`+"\n", symbol, side, qty, name); err != nil {
		t.Fatal(err)
	}
	line := <-c.lines
	if n, _ := fmt.Sscanf(line, name+": order %d "+status, &id); n != 1 {
		t.Fatalf("the client says %q of its order %s, want it %s", line, name, status)
	}
	return id
}

// trade is what makes a trade the same one wherever it is read.
type trade struct {
	ID uint64 `json:"trade_id"`
	TS int64  `json:"ts"`
}

// TestExampleClient runs the client of docs/API.md through what a random
// history does not meet: what it prints, an order that trades while nobody
// gets its answer and that no fill tells of, trades that the engine no longer
// has, after which the operator gives the position, and a trade that is
// undone without a reset.
func TestExampleClient(t *testing.T) {
	client, bin, dir := exampleClient(t), buildEngine(t), t.TempDir()
	f, flags := newFloor(t, 0, nil, symbol)
	p := startProcess(t, bin, t.TempDir(), append(flags, "-trades", "4")...)
	addr, key := strings.TrimPrefix(p.base, "http://"), f.accounts[0].Transport.(asKey).key
	other := func(account int, side string, qty int) {
		t.Helper()
		place(t, f.accounts[account-1], p.base, fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":100,"qty":%d}`, symbol, side, qty))
	}
	path := filepath.Join(dir, "state.json")
	saved := func(what string) { // it prints first
		t.Helper()
		for deadline := time.Now().Add(waitFor); ; time.Sleep(time.Millisecond) {
			data, err := os.ReadFile(path)
			if strings.Contains(string(data), what) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the client's state is %s, %v; want %s in it", data, err, what)
			}
		}
	}
	edit := func(field, value string) { // the client is not running
		t.Helper()
		state := map[string]json.RawMessage{}
		data, err := os.ReadFile(path)
		if err == nil {
			err = json.Unmarshal(data, &state)
		}
		if err != nil {
			t.Fatal(err)
		}
		state[field] = json.RawMessage(value)
		if data, err = json.Marshal(state); err == nil {
			err = os.WriteFile(path, data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	c := startClient(t, client, dir, addr, key)
	c.says(t, "following")
	id := c.orders(t, "c1", "sell", 10, "open")
	other(2, "buy", 3)
	c.says(t, fmt.Sprintf("%s: order %d sell 3 at 100, position -3", symbol, id))
	other(2, "buy", 7)
	c.says(t, fmt.Sprintf("%s: order %d sell 7 at 100, position -10", symbol, id), fmt.Sprintf("order %d is filled", id))
	saved(fmt.Sprintf(`{%q:"3:`, symbol))
	c.kill()

	// The next order fills at once, and the client is gone before the answer.
	other(2, "sell", 5)
	engine, err := url.Parse(p.base)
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
	c = startClient(t, client, dir, strings.TrimPrefix(network.URL, "http://"), key)
	c.says(t, "following")
	if _, err := fmt.Fprintf(c.stdin, `{"symbol":%q,"side":"buy","type":"limit","price":100,"qty":5,"client_id":"c2"}`+"\n", symbol); err != nil {
		t.Fatal(err)
	}
	<-gone
	edit("Places", fmt.Sprintf(`{%q:"3:3"}`, symbol)) // a place of a history that was undone
	c = startClient(t, client, dir, addr, key)
	if line := <-c.lines; !strings.HasPrefix(line, "c2: order ") || !strings.HasSuffix(line, " filled") {
		t.Fatalf("the client says %q, want that c2 is filled", line)
	} else {
		id, _ = strconv.ParseUint(strings.Fields(line)[2], 10, 64)
	}
	c.says(t, "following", symbol+": reset, unknown_place", fmt.Sprintf("%s: order %d buy 5 at 100, position -5", symbol, id))

	// An order trades while the client is away, and the engine drops the trade.
	id = c.orders(t, "c3", "sell", 2, "open")
	other(2, "buy", 1)
	c.says(t, fmt.Sprintf("%s: order %d sell 1 at 100, position -6", symbol, id))
	saved(`"qty":1,"Told":true}`)
	c.kill()
	for range 5 {
		other(3, "buy", 1)
		other(2, "sell", 1)
	}
	other(3, "buy", 1)
	c = startClient(t, client, dir, addr, key)
	c.says(t, fmt.Sprintf("order %d is not open any more", id), "following", symbol+": reset, dropped", "following", symbol+": reset, dropped")
	c.kill()
	if log := c.stderr.String(); !strings.Contains(log, symbol+": trades_dropped: ") {
		t.Errorf("the client logged %q", log)
	}
	var newest struct{ Trades []trade }
	decode(t, get(t, f.accounts[0], p.base+"/v1/trades/"+symbol+"?limit=1"), &newest)
	edit("Ledger", fmt.Sprintf(`{%q:[{"trade_id":%d,"ts":%d,"side":"sell","qty":7}]}`, symbol, newest.Trades[0].ID, newest.Trades[0].TS))
	c = startClient(t, client, dir, addr, key)
	c.says(t, "following", symbol+": reset, dropped")
	id = c.orders(t, "c4", "sell", 2, "open")
	other(2, "buy", 2)
	c.says(t, fmt.Sprintf("%s: order %d sell 2 at 100, position -9", symbol, id), fmt.Sprintf("order %d is filled", id))

	// A crash undid a trade that no fill had told of, and there is no reset.
	saved(`"qty":2,"Told":true}`)
	c.kill()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	undone := fmt.Sprintf(`"qty":2,"Told":true},{"trade_id":99,"ts":1,"order_id":%d,"side":"sell","qty":1}`, id)
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), `"qty":2,"Told":true}`, undone, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	c = startClient(t, client, dir, addr, key)
	c.says(t, symbol+": trade 99 was undone, position -9", "following")
}
