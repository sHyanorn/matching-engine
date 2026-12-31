package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var (
	clientHistories = flag.Int("client-histories", 2, "how many random histories the client of docs/API.md goes through")
	clientSeed      = flag.Uint64("client-seed", 1, "the seed of the first of them")
)

// TestExampleClientHistories holds the client of docs/API.md against random
// histories on 100 symbols, one for each seed. Its account has traded before.
// It goes on with another and with itself, by orders that the client sends, amends and
// cancels. Meanwhile the network breaks, the client is killed, and the engine
// is killed, loses the last records of some logs, or is replaced by one from a
// backup, often while the client waits for an answer. After every few of
// these the client's position on each symbol is what the engine's trades add
// up to.
func TestExampleClientHistories(t *testing.T) {
	bin := buildEngine(t)
	client := exampleClient(t,
		"time.Sleep(time.Second)", "time.Sleep(5 * time.Millisecond)",
		`"limit": {"1000"}`, `"limit": {"3"}`,
		"&limit=1000", "&limit=3")
	n, rounds := *clientHistories, 8
	switch {
	case testing.Short():
		n = 1
	case runtime.GOOS == "windows": // to start a process takes much longer there
		n, rounds = 1, 4
	}
	for i := range n {
		seed := *clientSeed + uint64(i)
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			h := newHistory(t, bin, client, seed)
			for range rounds {
				h.live()
				h.check()
			}
			met := map[string]int{}
			for _, what := range h.did {
				met[what]++
			}
			t.Logf("compared %d times: %d trades, %d sides the client's; %d subscriptions, %d resets, %d rows undone; %v",
				rounds, h.trades, h.sides, h.joins.Load(), h.resets.Load(), h.undone.Load(), met)
		})
	}
}

// history is one run of the client against an engine that things happen to.
type history struct {
	t       *testing.T
	r       *rand.Rand
	symbols []string
	floor   *floor
	bin     string
	flags   []string

	data    string // the directory of the engine that runs
	engine  *process
	base    atomic.Pointer[string] // of the engine
	backup  string                 // a copy of data of which the engine has lost nothing since
	copies  int
	headers map[string]int64 // the length of a segment without records

	program  string // the client
	dir      string // of its state
	client   atomic.Pointer[clientProcess]
	network  *badNetwork
	requests atomic.Uint64      // of the client
	left     atomic.Int64       // so many requests of the client pass before one waits
	waiting  chan chan struct{} // it waits until the channel that it sends is closed

	did                   []string
	joins, resets, undone atomic.Int64 // that the client told of
	trades, sides         int          // at the last comparison
}

func newHistory(t *testing.T, bin, program string, seed uint64) *history {
	h := &history{
		t: t, r: rand.New(rand.NewPCG(seed, 0x1ed6e4)), bin: bin, program: program,
		data: t.TempDir(), dir: t.TempDir(), headers: map[string]int64{}, waiting: make(chan chan struct{}),
	}
	for i := range 100 {
		h.symbols = append(h.symbols, fmt.Sprintf("S%d", i))
	}
	h.floor, h.flags = newFloor(t, 0, nil, h.symbols...)
	h.flags = append(h.flags, "-allow-self-trade")
	h.startEngine(h.data)
	for _, s := range h.symbols {
		info, err := os.Stat(h.segment(s))
		if err != nil {
			t.Fatal(err)
		}
		h.headers[s] = info.Size()
	}

	// The client's requests come through a network that cuts its connections
	// now and then, and then through a server that can have them wait.
	addr := gate(t, &h.base, func(req *http.Request) {
		n := h.requests.Add(1)
		if r := rand.New(rand.NewPCG(seed, n)); r.IntN(2) == 0 {
			// The symbol trades while the client is at work on it.
			if symbol, ok := strings.CutPrefix(req.URL.Path, "/v1/trades/"); ok {
				for range 1 + r.IntN(3) {
					h.trade(r, symbol)
				}
			}
		}
		if h.left.Add(-1) == 0 {
			goOn := make(chan struct{})
			h.waiting <- goOn
			<-goOn
		}
	})
	h.network = newBadNetwork(t)
	h.network.to.Store(&addr)

	// The account has traded by another program before the client comes.
	for range 500 {
		postTo(h.floor.accounts[h.r.IntN(2)], h.engine.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":%d,"qty":%d}`,
			h.symbols[h.r.IntN(len(h.symbols))], []string{"buy", "sell"}[h.r.IntN(2)], 99+h.r.IntN(3), 1+h.r.IntN(9)))
	}
	h.check()
	return h
}

// killEngine kills the engine. Nobody asks for it until the next one runs: on
// Windows it takes seconds to be refused.
func (h *history) killEngine() {
	h.base.Store(new(string))
	h.engine.kill(h.t)
}

func (h *history) startEngine(data string) {
	h.data = data
	h.engine = startProcess(h.t, h.bin, data, h.flags...)
	h.base.Store(&h.engine.base)
}

func (h *history) startClient(addr string) *clientProcess {
	return startClient(h.t, h.program, h.dir, addr, h.floor.accounts[0].Transport.(asKey).key)
}

// segment returns the last segment of a symbol's log.
func (h *history) segment(symbol string) string {
	segs, err := filepath.Glob(filepath.Join(h.data, symbol+".*.seg"))
	if err != nil || len(segs) == 0 {
		h.t.Fatalf("the segments of %s: %v, %v", symbol, segs, err)
	}
	return slices.Max(segs)
}

// live has the client run and the two accounts trade while a few things
// happen, one after the other.
func (h *history) live() {
	come := func() {
		c := h.startClient(h.network.ln.Addr().String())
		h.client.Store(c)
		go h.listen(c)
	}
	come()
	stop := make(chan struct{})
	var traders sync.WaitGroup
	for range 4 {
		r := rand.New(rand.NewPCG(h.r.Uint64(), 0))
		traders.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
					h.trade(r, h.symbols[r.IntN(len(h.symbols))])
				}
			}
		})
	}
	for range 1 + h.r.IntN(5) {
		if h.r.IntN(2) == 0 {
			time.Sleep(time.Duration(h.r.IntN(200)) * time.Millisecond)
		}
		h.left.Store(1 + h.r.Int64N(1<<h.r.IntN(10)))
		var goOn chan struct{}
		select {
		case goOn = <-h.waiting:
		case <-time.After(100 * time.Millisecond):
			if h.left.Swap(0) <= 0 {
				goOn = <-h.waiting // it has just begun to wait
			}
		}
		for range 1 + h.r.IntN(2) {
			h.happen()
		}
		if goOn != nil {
			close(goOn)
		}
		if h.client.Load().cmd.ProcessState != nil {
			come()
		}
	}
	close(stop)
	traders.Wait()
	h.client.Load().kill()
}

// listen counts what the client says it met.
func (h *history) listen(c *clientProcess) {
	for line := range c.lines {
		switch {
		case line == "following":
			h.joins.Add(1)
		case strings.Contains(line, ": reset, "):
			h.resets.Add(1)
		case strings.Contains(line, " was undone, "):
			h.undone.Add(1)
		}
	}
}

// trade does one thing on symbol, if there is an engine.
func (h *history) trade(r *rand.Rand, symbol string) {
	base := *h.base.Load()
	if base == "" {
		return
	}
	order := fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","tif":%q,"price":%d,"qty":%d`,
		symbol, []string{"buy", "sell"}[r.IntN(2)], []string{"gtc", "gtc", "gtc", "ioc"}[r.IntN(4)], 99+r.IntN(3), 1+r.IntN(9))
	own := h.floor.accounts[0]
	switch k := r.IntN(10); {
	case k < 3:
		postTo(h.floor.accounts[1], base+"/v1/orders", order+"}")
	case k < 7:
		_, _ = fmt.Fprintf(h.client.Load().stdin, "%s,\"client_id\":\"%x\"}\n", order, r.Uint64()) // it may be gone
	default:
		var open struct{ Orders []orderStatus }
		res := fetch(own, base+"/v1/orders?symbol="+symbol)
		if res.err != nil || json.Unmarshal(res.body, &open) != nil || len(open.Orders) == 0 {
			return
		}
		o := open.Orders[r.IntN(len(open.Orders))]
		if k == 9 {
			deleteOrder(own, base, o.OrderID)
			return
		}
		change(own, http.MethodPatch, orderURL(base, o.OrderID), fmt.Sprintf(`{"price":%d,"qty":%d,"amend":%d}`, 99+r.IntN(3), 1+r.IntN(12), o.Amends+1))
	}
}

// happen does one thing to the client, the network or the engine.
func (h *history) happen() {
	what := []string{"network cut", "client killed", "engine killed", "logs cut", "logs cut", "restored", "restored", "backup"}[h.r.IntN(8)]
	if what == "restored" && h.backup == "" {
		what = "backup"
	}
	h.did = append(h.did, what)
	switch what {
	case "network cut":
		h.network.cutAll()
	case "client killed":
		if c := h.client.Load(); c.cmd.ProcessState == nil {
			c.kill()
		}
	case "engine killed":
		h.killEngine()
		h.startEngine(h.data)
	case "logs cut":
		h.killEngine()
		for _, s := range h.symbols {
			seg := h.segment(s)
			info, err := os.Stat(seg)
			if err != nil {
				h.t.Fatal(err)
			}
			if records := info.Size() - h.headers[s]; records > 0 && h.r.IntN(2) == 0 {
				if err := os.Truncate(seg, info.Size()-h.r.Int64N(1+min(records, 1<<h.r.IntN(12)))); err != nil {
					h.t.Fatal(err)
				}
			}
		}
		h.backup = "" // it can hold what was cut off
		h.startEngine(h.data)
	case "restored":
		h.killEngine()
		h.startEngine(h.backup)
		h.backup = ""
	case "backup":
		h.copies++
		h.backup = filepath.Join(h.dir, fmt.Sprintf("backup-%d", h.copies))
		if out, err := exec.Command(h.bin, "backup", "-data", h.data, h.backup).CombinedOutput(); err != nil {
			h.t.Fatalf("engine backup: %v\n%s", err, out)
		}
	}
}

// clientState is what the client keeps in state.json.
type clientState struct {
	Ledger map[string][]ownFill
	Places map[string]string
	Orders map[string]map[uint64]bool // true while it is open
	Sent   map[string]json.RawMessage
}

// places returns the places of the client's account, as a stream that begins
// now gives them.
func (h *history) places() map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(h.engine.base, "http")+"/v1/stream", &websocket.DialOptions{HTTPClient: h.floor.accounts[0]})
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"]}`)); err != nil {
		h.t.Fatal(err)
	}
	places := map[string]string{}
	for {
		var m struct {
			Type  string
			After map[string]string
		}
		_, data, err := conn.Read(ctx)
		if err == nil {
			err = json.Unmarshal(data, &m)
		}
		if err != nil {
			h.t.Fatal(err)
		}
		maps.Copy(places, m.After)
		if m.Type == "subscribed" {
			return places
		}
	}
}

// check lets the client come back once more, and compares it with the engine
// when it has been told of everything.
func (h *history) check() {
	h.t.Helper()
	defer func() {
		if h.t.Failed() {
			h.t.Logf("what happened: %s", strings.Join(h.did, ", "))
		}
	}()
	c := h.startClient(strings.TrimPrefix(h.engine.base, "http://"))
	for deadline := time.After(waitFor); ; {
		var line string
		select {
		case line = <-c.lines:
		case <-deadline:
			h.t.Fatal("the client does not follow")
		}
		if line == "following" {
			break
		}
	}
	go h.listen(c)
	want := h.places()
	var got clientState
	for deadline := time.Now().Add(waitFor); ; time.Sleep(10 * time.Millisecond) {
		got = clientState{}
		data, err := os.ReadFile(filepath.Join(h.dir, "state.json")) // Windows refuses it while the client replaces it
		if err == nil {
			err = json.Unmarshal(data, &got)
		}
		if err == nil && maps.Equal(got.Places, want) {
			break
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("the client's places are\n%v, %v\nwant\n%v", got.Places, err, want)
		}
	}
	c.kill()

	h.trades, h.sides = 0, 0
	for i, symbol := range h.symbols {
		op := h.floor.operator
		op.trades[i] = nil
		for n := -1; n < len(op.trades[i]); {
			if n = len(op.trades[i]); !op.next(h.engine.ops, h.symbols, i, 0) {
				h.t.Fatalf("the operator: %v", op.failed.Load())
			}
		}
		var want, have int64
		sign := map[string]int64{"buy": 1, "sell": -1}
		for _, tr := range op.trades[i] {
			h.trades++
			if tr.TakerAccount == 1 {
				want += sign[tr.Side] * tr.Qty
				h.sides++
			}
			if tr.MakerAccount == 1 {
				want -= sign[tr.Side] * tr.Qty
				h.sides++
			}
		}
		for _, row := range got.Ledger[symbol] {
			have += sign[row.Side] * row.Qty
		}
		if have != want {
			h.t.Errorf("%s: the client's position is %d, and the engine's trades make %d", symbol, have, want)
		}
	}
	var wantOpen, open []uint64
	for _, o := range listOrders(h.t, h.floor.accounts[0], h.engine.base) {
		wantOpen = append(wantOpen, o.OrderID)
	}
	for _, orders := range got.Orders {
		for id, is := range orders {
			if is {
				open = append(open, id)
			}
		}
	}
	slices.Sort(wantOpen)
	slices.Sort(open)
	if !slices.Equal(open, wantOpen) || len(got.Sent) > 0 {
		h.t.Errorf("the client has the open orders\n%v\nand no answer to %v, want\n%v", open, got.Sent, wantOpen)
	}
	if h.t.Failed() {
		h.t.FailNow()
	}
}
