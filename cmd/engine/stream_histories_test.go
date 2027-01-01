package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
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

	"github.com/sHyanorn/matching-engine/internal/auth"
)

var (
	clientHistories = flag.Int("client-histories", 2, "how many random histories the client of docs/API.md goes through")
	clientSeed      = flag.Uint64("client-seed", 1, "the seed of the first of them")
)

// TestExampleClientHistories holds the client of docs/API.md against random
// histories on 150 symbols, one for each seed. Its account has traded before.
// It goes on with another and with itself, by orders that the client sends and
// that another program of the account sends, amends and cancels. Some of all
// these are stop orders, which trades of anybody trigger. Meanwhile the
// network breaks or goes dead without a word, the client is killed, the
// operator changes its account's key, and the engine is killed, loses the last
// records of some logs, or is replaced by one from a backup, often while the
// client waits for an answer. After every few of these the client's position
// on each symbol is what the engine's trades add up to, and its open orders
// are the engine's: first those of the client as it runs, and then those it
// has when it has come back once more. Now and then the engine then does not
// serve the last symbol for a while, and the position there holds.
func TestExampleClientHistories(t *testing.T) {
	bin := buildEngine(t)
	client := tellingClient(t,
		"time.Sleep(5 * time.Second)", "time.Sleep(100 * time.Millisecond)",
		"WithTimeout(ctx, 10*time.Second)", "WithTimeout(ctx, 500*time.Millisecond)",
		"{Timeout: 10 * time.Second}", "{Timeout: time.Second}",
		`"limit": {"1000"}`, `"limit": {"50"}`)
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
			snaps, err := filepath.Glob(filepath.Join(h.data, "*.snap"))
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("compared %d times, %d of them after messages since the last break: %d trades, %d sides the client's; %d subscriptions; %d times the client was told of a trigger, %d parked orders; %d snapshots at the end; %v",
				2*rounds, h.lived, h.trades, h.sides, h.joins.Load(), h.triggers.Load(), h.parked, len(snaps), met)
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

	key     atomic.Pointer[auth.Key] // of the client's account
	program string                   // the client
	dir     string                   // of its state
	client  atomic.Pointer[clientProcess]
	network *badNetwork
	left    atomic.Int64       // so many requests of the client pass before one waits
	busy    atomic.Bool        // the next question for a book is refused
	types   atomic.Bool        // the client is given orders, and does not only follow
	waiting chan chan struct{} // it waits until the channel that it sends is closed

	did           []string
	joins         atomic.Int64     // that the client told of
	triggers      atomic.Int64     // the same, of its account's stop orders
	states        chan clientState // that it has told
	others        sync.Map         // the IDs of the orders of another program of its account
	trades, sides int              // at the last comparison
	parked        int              // orders of the client's account, over all comparisons
	lived         int              // comparisons with a client that got messages since it came back
}

func newHistory(t *testing.T, bin, program string, seed uint64) *history {
	h := &history{
		t: t, r: rand.New(rand.NewPCG(seed, 0x1ed6e4)), bin: bin, program: program,
		data: t.TempDir(), dir: t.TempDir(), headers: map[string]int64{}, waiting: make(chan chan struct{}), states: make(chan clientState, 1),
	}
	for i := range 150 {
		h.symbols = append(h.symbols, fmt.Sprintf("S%d", i))
	}
	h.floor, h.flags = newFloor(t, 0, nil, h.symbols...)
	h.key.Store(&testKey)
	h.floor.accounts[0] = &http.Client{Transport: asNow{h.floor.accounts[0].Transport.(asKey).RoundTripper, &h.key}, Timeout: 3 * waitFor}
	h.flags = append(h.flags, "-allow-self-trade", "-max-stops", "3", "-segment-size", "500") // so that most symbols start from a snapshot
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
	addr := gate(t, &h.base, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/v1/books/") && h.busy.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"busy","message":"the engine is busy"}}`)
			return true
		}
		if h.left.Add(-1) == 0 {
			goOn := make(chan struct{})
			h.waiting <- goOn
			<-goOn
		}
		return false
	})
	h.network = newBadNetwork(t)
	h.network.to.Store(&addr)

	// The account has traded by another program before the client comes.
	for range 500 {
		postTo(h.floor.accounts[h.r.IntN(2)], h.engine.base+"/v1/orders", fmt.Sprintf(`{"symbol":%q,"side":%q,"type":"limit","price":%d,"qty":%d}`,
			h.symbols[h.r.IntN(len(h.symbols))], []string{"buy", "sell"}[h.r.IntN(2)], 99+h.r.IntN(3), 1+h.r.IntN(9)))
	}
	h.come()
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

// come starts the client, unless it runs.
func (h *history) come() {
	if c := h.client.Load(); c != nil && c.cmd.ProcessState == nil {
		return
	}
	c := startClient(h.t, h.program, h.dir, h.network.ln.Addr().String(), *h.key.Load())
	h.client.Store(c)
	go h.listen(c)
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
	h.types.Store(h.r.IntN(3) > 0)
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
		h.come()
	}
	if h.r.IntN(4) > 0 { // the client follows for a while, and nothing happens but trades
		h.network.calm.Store(true)
		time.Sleep(time.Duration(100+h.r.IntN(400)) * time.Millisecond)
	}
	close(stop)
	traders.Wait()
}

// listen takes what the client says.
func (h *history) listen(c *clientProcess) {
	for line := range c.lines {
		if strings.HasPrefix(line, "following") {
			h.joins.Add(1)
		}
		if line == "triggered" {
			h.triggers.Add(1)
		}
		if said, ok := strings.CutPrefix(line, "?"); ok {
			var s clientState
			if err := json.Unmarshal([]byte(said), &s); err != nil {
				h.t.Errorf("the client says %s: %v", said, err)
			}
			h.states <- s
		}
	}
}

// trade does one thing on symbol, if there is an engine.
func (h *history) trade(r *rand.Rand, symbol string) {
	base := *h.base.Load()
	if base == "" {
		return
	}
	side := r.IntN(2)
	order := fmt.Sprintf(`{"symbol":%q,"side":%q,"qty":%d`, symbol, []string{"buy", "sell"}[side], 1+r.IntN(9))
	limit, stop := fmt.Sprintf(`,"price":%d`, 99+r.IntN(3)), fmt.Sprintf(`,"stop_price":%d`, 98+2*(1-side)+r.IntN(3))
	switch r.IntN(8) {
	case 0:
		order += `,"type":"market"` + stop
	case 1, 2:
		order += `,"type":"limit"` + limit + stop
	case 3:
		order += `,"type":"limit","tif":"ioc"` + limit
	default:
		order += `,"type":"limit"` + limit
	}
	own := h.floor.accounts[0]
	switch k := r.IntN(11); {
	case k < 3:
		postTo(h.floor.accounts[1], base+"/v1/orders", order+"}")
	case k == 10 || k < 7 && !h.types.Load(): // another program of the account
		var reply orderReply
		if res := postTo(own, base+"/v1/orders", order+"}"); res.err == nil && json.Unmarshal(res.body, &reply) == nil {
			h.others.Store(reply.Order.OrderID, true)
		}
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
		if o.Status != "parked" {
			stop = ""
		}
		if o.Type == "market" {
			limit = ""
		}
		change(own, http.MethodPatch, orderURL(base, o.OrderID), fmt.Sprintf(`{"qty":%d,"amend":%d%s%s}`, 1+r.IntN(12), o.Amends+1, limit, stop))
	}
}

// happen does one thing to the client, the network or the engine.
func (h *history) happen() {
	what := []string{"network cut", "network dead", "client killed", "engine killed", "logs cut", "logs cut", "restored", "restored", "backup", "key changed"}[h.r.IntN(10)]
	if what == "restored" && h.backup == "" {
		what = "backup"
	}
	h.did = append(h.did, what)
	switch what {
	case "network cut":
		h.network.cutAll()
	case "network dead":
		h.network.dieAll()
	case "client killed":
		if c := h.client.Load(); c.cmd.ProcessState == nil {
			c.kill()
		}
	case "key changed":
		h.changeKey()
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

// changeKey gives the client's account another key while the engine runs. Its
// client cannot come back with the old one, and starts anew.
func (h *history) changeKey() {
	key, file := auth.NewKey(), h.flags[3]
	lines, err := os.ReadFile(file)
	if err != nil {
		h.t.Fatal(err)
	}
	was := auth.Line(1, *h.key.Load())
	if err := os.WriteFile(file, []byte(strings.Replace(string(lines), was, auth.Line(1, key), 1)), 0o644); err != nil {
		h.t.Fatal(err)
	}
	if o := change(h.floor.operator.client, http.MethodPost, h.engine.ops+"/v1/operator/reload-keys", ""); o.err != nil || o.status != http.StatusOK || !strings.Contains(string(o.body), `"added":1,"removed":1`) {
		h.t.Fatalf("reload: %d %s, %v", o.status, o.body, o.err)
	}
	h.key.Store(&key)
	h.client.Load().kill()
}

// asNow is asKey with a key that can change.
type asNow struct {
	http.RoundTripper
	key *atomic.Pointer[auth.Key]
}

func (k asNow) RoundTrip(r *http.Request) (*http.Response, error) {
	return asKey{k.RoundTripper, *k.key.Load()}.RoundTrip(r)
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

// check compares the client with the engine as it runs, and again once it has
// come back.
func (h *history) check() {
	h.t.Helper()
	defer func() {
		if h.t.Failed() {
			h.t.Logf("what happened: %s", strings.Join(h.did, ", "))
		}
	}()
	h.network.calm.Store(true)
	defer h.network.calm.Store(false)
	s := h.compare("as it runs", 1)
	if s.Messages > 0 {
		h.lived++
	}
	h.network.cutAll()
	s = h.compare("when it has come back", s.Joins+1)
	if h.r.IntN(4) == 0 {
		h.did = append(h.did, "symbol away")
		h.withdraw(s)
	}
}

// withdraw has the engine not serve the last symbol, on which the client has
// the position it says in s, and then serve it again. The client asks for
// the symbol, and is first told that the engine is busy.
func (h *history) withdraw(s clientState) {
	h.t.Helper()
	served, last := h.symbols, h.symbols[len(h.symbols)-1]
	away, flags := h.t.TempDir(), h.flags
	move := func(from, to string) {
		files, err := filepath.Glob(filepath.Join(from, last+".*"))
		if err != nil || len(files) == 0 {
			h.t.Fatalf("the files of %s: %v, %v", last, files, err)
		}
		for _, file := range files {
			if err := os.Rename(file, filepath.Join(to, filepath.Base(file))); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	h.killEngine()
	move(h.data, away)
	h.symbols, h.flags = served[:len(served)-1], append([]string{"-symbols", strings.TrimSuffix(flags[1], ","+last)}, flags[2:]...)
	h.busy.Store(true)
	h.startEngine(h.data)
	got := h.compare("without "+last, s.Joins+1)
	if got.Positions[last] != s.Positions[last] {
		h.t.Fatalf("%s is not served, and the client's position there went from %d to %d", last, s.Positions[last], got.Positions[last])
	}
	h.killEngine()
	move(away, h.data)
	h.symbols, h.flags = served, flags
	h.startEngine(h.data)
	h.compare("with "+last+" again", got.Joins+1)
}

// ask returns what the client knows once it follows, for the time joins at
// least, has an answer to every order and has been told of everything. A stop
// order that it sent again can have found no room. Then it asks for it once
// more after the next break.
func (h *history) ask(joins int) (s clientState) {
	h.t.Helper()
	for deadline := time.Now().Add(waitFor); ; time.Sleep(5 * time.Millisecond) {
		_, _ = fmt.Fprintln(h.client.Load().stdin, "?")
		select {
		case s = <-h.states:
		case <-time.After(waitFor):
			h.t.Fatal("the client does not answer")
		}
		waits := false
		for _, order := range s.Sent {
			waits = waits || !strings.Contains(string(order), "stop_price")
		}
		want := h.places()
		if s.Follows && s.Joins >= joins && !waits && maps.Equal(s.Places, want) {
			return s
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("the client says %+v\nand the places are %v", s, want)
		}
	}
}

func (h *history) compare(when string, joins int) clientState {
	h.t.Helper()
	got := h.ask(joins)
	h.trades, h.sides = 0, 0
	for i, symbol := range h.symbols {
		op := h.floor.operator
		op.trades[i] = nil
		for n := -1; n < len(op.trades[i]); {
			if n = len(op.trades[i]); !op.next(h.engine.ops, h.symbols, i, 0) {
				h.t.Fatalf("the operator: %v", op.failed.Load())
			}
		}
		want := int64(0)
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
		if have := got.Positions[symbol]; have != want {
			h.t.Errorf("%s, %s: the client's position is %d, and the engine's trades make %d", when, symbol, have, want)
		}
	}
	open := maps.Clone(got.Open)
	for _, o := range listOrders(h.t, h.floor.accounts[0], h.engine.base) {
		if o.Status == "parked" {
			h.parked++
		}
		_, other := h.others.Load(o.OrderID)
		_, asks := got.Sent[o.ClientID]
		if !open[o.OrderID] && !other && !asks {
			h.t.Errorf("%s: order %d is open, and the client does not know it", when, o.OrderID)
		}
		delete(open, o.OrderID)
	}
	if len(open) > 0 {
		h.t.Errorf("%s: the client has the orders %v as open, and they are not", when, open)
	}
	if h.t.Failed() {
		h.t.FailNow()
	}
	return got
}
