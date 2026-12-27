package main

import (
	"bufio"
	"fmt"
	"net/http"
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
// around it says: it starts, is stopped while an order of its account trades,
// has the engine killed under it, comes back with a place the engine does not
// know, and then finds an order that has ended and one it never heard of.
// It says everything once.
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
	c := startClient(t, client, dir, addr, key)
	c.says(t, fmt.Sprintf("order %d is open, 0 filled", first), "following")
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

	before, after, _ := strings.Cut(stop(4), `"4:`)
	_, after, _ = strings.Cut(after, `"`)
	if err := os.WriteFile(path, []byte(before+`"4:4"`+after), 0o600); err != nil { // a place of another history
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
