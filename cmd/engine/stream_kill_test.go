package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// badNetwork carries connections to the engine whose address it holds, and
// cuts each one after a random number of bytes from the engine, often in the
// middle of a message.
type badNetwork struct {
	ln   net.Listener
	to   atomic.Pointer[string]
	cuts atomic.Int64
	calm atomic.Bool // new connections last

	mu      sync.Mutex
	clients map[net.Conn]*atomic.Bool // true: it is dead
}

func newBadNetwork(t *testing.T) *badNetwork {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	n := &badNetwork{ln: ln, clients: map[net.Conn]*atomic.Bool{}}
	n.to.Store(new(string))
	go func() {
		r := rand.New(rand.NewPCG(4, 2))
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			bytes := 300 + r.Int64N(1<<(9+r.IntN(9)))
			if n.calm.Load() {
				bytes = 1 << 40
			}
			go n.carry(client, bytes)
		}
	}()
	return n
}

// cutAll cuts every connection that is there.
func (n *badNetwork) cutAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for client := range n.clients {
		_ = client.Close()
	}
}

// dieAll has every connection that is there carry nothing any more. Neither
// end is told.
func (n *badNetwork) dieAll() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, dead := range n.clients {
		dead.Store(true)
	}
}

// wire swallows what is written to it once it is dead.
type wire struct {
	net.Conn
	dead *atomic.Bool
}

func (w wire) Write(b []byte) (int, error) {
	if w.dead.Load() {
		return len(b), nil
	}
	return w.Conn.Write(b)
}

func (n *badNetwork) carry(client net.Conn, bytes int64) {
	dead := new(atomic.Bool)
	n.mu.Lock()
	n.clients[client] = dead
	n.mu.Unlock()
	defer func() {
		_ = client.Close()
		n.mu.Lock()
		delete(n.clients, client)
		n.mu.Unlock()
	}()
	engine, err := net.Dial("tcp", *n.to.Load())
	if err != nil {
		return // it is down
	}
	defer func() { _ = engine.Close() }()
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		_, _ = io.Copy(wire{engine, dead}, client)
		if !dead.Load() {
			_ = engine.Close()
		}
	}()
	if sent, _ := io.CopyN(wire{client, dead}, engine, bytes); sent == bytes {
		n.cuts.Add(1)
	}
	if dead.Load() { // each end has to find out by itself
		_, _ = io.Copy(io.Discard, engine)
		_ = engine.Close()
		<-gone
	}
}

// ownStream is a program that has the stream of its account and nothing
// else. It keeps every fill, and the last state of each order that ended.
type ownStream struct {
	client    *http.Client // presents the account's key
	places    map[string]string
	positions map[string]int64 // that the fills make
	fills     map[string][]ownFill
	ends      map[uint64]orderStatus
	triggered map[uint64]int // how often each order was told to be triggered
	failed    string
	joins     int
}

type ownFill struct {
	TradeID uint64 `json:"trade_id"`
	OrderID uint64 `json:"order_id"`
	Side    string `json:"side"`
	Price   int64  `json:"price"`
	Qty     int64  `json:"qty"`
	Maker   bool   `json:"maker"`
}

// follow reads the stream over network, and comes back with the places it has
// whenever that breaks, until ctx ends.
func (s *ownStream) follow(ctx context.Context, network *badNetwork) {
	for ctx.Err() == nil && s.failed == "" {
		if !s.read(ctx, network.ln.Addr().String()) {
			time.Sleep(time.Millisecond)
		}
	}
}

// read connects once and handles messages until the connection ends. It
// reports whether it was subscribed.
func (s *ownStream) read(ctx context.Context, addr string) bool {
	conn, _, err := websocket.Dial(ctx, "ws://"+addr+"/v1/stream", &websocket.DialOptions{HTTPClient: s.client})
	if err != nil {
		return false
	}
	defer func() { _ = conn.CloseNow() }()
	after, err := json.Marshal(s.places)
	if err != nil {
		s.failed = err.Error()
		return false
	}
	if conn.Write(ctx, websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"],"after":`+string(after)+`}`)) != nil {
		return false
	}
	for joined := false; ; joined = true {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return joined
		}
		if !joined {
			s.joins++
		}
		var m struct {
			Type, Symbol, Place string
			Position            int64
			Events              []struct {
				Type string
				ownFill
				Order orderStatus
			}
		}
		if err := json.Unmarshal(data, &m); err != nil {
			// The library gives a message that was cut where one of its reads
			// ended as a whole one, and the error with the next.
			if _, _, cut := conn.Read(ctx); cut == nil {
				s.failed = fmt.Sprintf("%s: %v", data, err)
			}
			return true
		}
		switch m.Type {
		case "subscribed", "halted", "resumed":
			continue
		case "events":
			for _, e := range m.Events {
				if e.Type == "fill" {
					s.fills[m.Symbol] = append(s.fills[m.Symbol], e.ownFill)
					s.positions[m.Symbol] += map[string]int64{"buy": e.Qty, "sell": -e.Qty}[e.Side]
					continue
				}
				if e.Type == "triggered" {
					s.triggered[e.OrderID]++
					continue
				}
				if _, twice := s.ends[e.Order.OrderID]; twice || e.Type != "order" {
					s.failed = "an order ended twice, or an unknown event: " + string(data)
				}
				s.ends[e.Order.OrderID] = e.Order
			}
		default:
			s.failed = "unexpected: " + string(data)
		}
		if number(m.Place) != number(s.places[m.Symbol])+uint64(len(m.Events)) || m.Position != s.positions[m.Symbol] {
			s.failed = fmt.Sprintf("%s follows the place %q, and the position is %d", data, s.places[m.Symbol], s.positions[m.Symbol])
		}
		s.places[m.Symbol] = m.Place
		if s.failed != "" {
			return true
		}
	}
}

// number is that of a place, 0 for none.
func number(place string) uint64 {
	n, _, _ := strings.Cut(place, ":")
	v, _ := strconv.ParseUint(n, 10, 64) // 0 for none
	return v
}

// followAll has a program follow each account's stream over network until
// stop is called, which returns once they have ended, or one of them fails.
// Then ctx ends.
func (f *floor) followAll(t *testing.T, network *badNetwork) (ctx context.Context, streams []*ownStream, stop func()) {
	ctx, cancel := context.WithCancel(t.Context())
	var reading sync.WaitGroup
	for _, c := range f.accounts {
		s := &ownStream{client: &http.Client{Transport: asKey{&http.Transport{DisableKeepAlives: true}, c.Transport.(asKey).key}}, places: map[string]string{}, positions: map[string]int64{}, fills: map[string][]ownFill{}, ends: map[uint64]orderStatus{}, triggered: map[uint64]int{}}
		streams = append(streams, s)
		reading.Go(func() {
			s.follow(ctx, network)
			cancel() // if it has failed, so that nobody waits for its cuts
		})
	}
	stop = func() {
		cancel()
		reading.Wait()
	}
	t.Cleanup(stop)
	return ctx, streams, stop
}

// checkStreams has each stream read what it lacks, now that nobody trades any
// more, and compares what it told with the operator's trades and the orders
// that check knows. It returns how often they subscribed.
func (f *floor) checkStreams(t *testing.T, p *process, network *badNetwork, streams []*ownStream) (joins int) {
	t.Helper()
	for i, s := range streams {
		// Where the engine says the account is now, its stream must end.
		conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(p.base, "http")+"/v1/stream", &websocket.DialOptions{HTTPClient: s.client})
		if err != nil {
			t.Fatal(err)
		}
		var data []byte
		var ack struct{ After map[string]string }
		if err = conn.Write(t.Context(), websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"]}`)); err == nil {
			_, data, err = conn.Read(t.Context())
		}
		if err == nil {
			err = json.Unmarshal(data, &ack)
		}
		_ = conn.CloseNow()
		if err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(waitFor); !maps.Equal(s.places, ack.After) && s.failed == "" && time.Now().Before(deadline); {
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			s.read(ctx, network.ln.Addr().String())
			cancel()
		}
		if !maps.Equal(s.places, ack.After) {
			t.Errorf("account %d: the stream ends at %v, the engine is at %v", i+1, s.places, ack.After)
		}
	}
	for i, s := range streams {
		joins += s.joins
		if s.failed != "" {
			t.Fatalf("the stream of account %d: %s", i+1, s.failed)
		}
		account := uint32(i + 1)
		for j, symbol := range f.symbols {
			var want []ownFill
			for _, tr := range f.operator.trades[j] {
				other := map[string]string{"buy": "sell", "sell": "buy"}[tr.Side]
				switch account {
				case tr.TakerAccount:
					want = append(want, ownFill{tr.TradeID, tr.Taker, tr.Side, tr.Price, tr.Qty, false})
				case tr.MakerAccount:
					want = append(want, ownFill{tr.TradeID, tr.Maker, other, tr.Price, tr.Qty, true})
				}
			}
			if got := s.fills[symbol]; !slices.Equal(got, want) || len(want) < 100 {
				t.Errorf("account %d on %s: the stream told of %d fills, the operator has %d, or they differ", account, symbol, len(got), len(want))
			}
		}
		ended := 0
		for id, o := range f.byID {
			if s := o.status(); o.account != account || s == "open" || s == "parked" {
				continue
			}
			ended++
			if got, told := s.ends[id]; !told {
				t.Errorf("account %d was not told that order %d is %s", account, id, o.status())
			} else {
				f.checkOrder(t, o, got)
			}
		}
		f.checkTriggers(t, account, s.triggered)
		if len(s.ends) != ended {
			t.Errorf("account %d was told of the ends of %d orders, %d have ended", account, len(s.ends), ended)
		}
	}
	return joins
}
