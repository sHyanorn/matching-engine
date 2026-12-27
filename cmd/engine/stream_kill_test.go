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
}

func newBadNetwork(t *testing.T) *badNetwork {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	n := &badNetwork{ln: ln}
	n.to.Store(new(string))
	go func() {
		r := rand.New(rand.NewPCG(4, 2))
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go n.carry(client, 300+r.Int64N(1<<(9+r.IntN(9))))
		}
	}()
	return n
}

func (n *badNetwork) carry(client net.Conn, bytes int64) {
	defer func() { _ = client.Close() }()
	engine, err := net.Dial("tcp", *n.to.Load())
	if err != nil {
		return // it is down
	}
	defer func() { _ = engine.Close() }()
	go func() { _, _ = io.Copy(engine, client) }() // ends with the connections
	if sent, _ := io.CopyN(client, engine, bytes); sent == bytes {
		n.cuts.Add(1)
	}
}

// ownStream is a program that has the stream of its account and nothing
// else. It keeps every fill, and the last state of each order that ended.
type ownStream struct {
	client *http.Client // presents the account's key
	places map[string]string
	fills  map[string][]ownFill
	ends   map[uint64]orderStatus
	failed string
	joins  int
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
		if number(m.Place) != number(s.places[m.Symbol])+uint64(len(m.Events)) {
			s.failed = fmt.Sprintf("%s follows the place %q", data, s.places[m.Symbol])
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

// TestStreamAcrossKills: three accounts trade while the engine is killed six
// times and the network of their streams cut again and again. A program that
// has only the stream of one account then holds that account's side of every
// trade the operator has, each once and in order, and no other, and the end
// of each of its orders that is no longer open. At last the stream of one
// account asks for its orders to be canceled, and the engine is killed: the
// next start has canceled them, and no other's.
func TestStreamAcrossKills(t *testing.T) { eachWay(t, streamAcrossKills) }

func streamAcrossKills(t *testing.T, idle []string) {
	const kills = 6
	bin := buildEngine(t)
	dir := t.TempDir()
	f, flags := newFloor(t, 12, idle, "BTC-USD", "ETH-USD")
	flags = append(flags, "-segment-size", "16384") // snapshots all the time
	network := newBadNetwork(t)
	ctx, stop := context.WithCancel(t.Context())
	var streams []*ownStream
	var reading sync.WaitGroup
	for _, c := range f.accounts {
		s := &ownStream{client: &http.Client{Transport: asKey{&http.Transport{DisableKeepAlives: true}, c.Transport.(asKey).key}}, places: map[string]string{}, fills: map[string][]ownFill{}, ends: map[uint64]orderStatus{}}
		streams = append(streams, s)
		reading.Go(func() {
			s.follow(ctx, network)
			stop() // if it has failed, so that nobody waits for its cuts
		})
	}
	defer reading.Wait()
	defer stop()
	start := func() *process {
		p := startProcess(t, bin, dir, flags...)
		addr := strings.TrimPrefix(p.base, "http://")
		network.to.Store(&addr)
		f.settle(t, p)
		return p
	}
	r := rand.New(rand.NewPCG(11, 12))
	p := start()
	for range kills {
		// A slow machine trades less in the same time, so a kill waits for
		// the cuts too.
		cut := network.cuts.Load() + 10
		_, wait := f.run(t, p)
		time.Sleep(time.Duration(100+r.IntN(300)) * time.Millisecond)
		for deadline := time.Now().Add(waitFor); network.cuts.Load() < cut && ctx.Err() == nil; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the network was cut %d times, want %d", network.cuts.Load(), cut)
			}
		}
		p.kill(t)
		wait()
		p = start()
	}
	f.check(t, p)
	stop()
	reading.Wait()

	// Nobody trades any more. What the engine says of each account now is
	// where its stream must end.
	url := "ws" + strings.TrimPrefix(p.base, "http") + "/v1/stream"
	subscribe := func(s *ownStream, fields string) (conn *websocket.Conn, places map[string]string) {
		conn, _, err := websocket.Dial(t.Context(), url, &websocket.DialOptions{HTTPClient: s.client})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		var data []byte
		var ack struct{ After map[string]string }
		if err = conn.Write(t.Context(), websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"]`+fields+`}`)); err == nil {
			_, data, err = conn.Read(t.Context())
		}
		if err == nil {
			err = json.Unmarshal(data, &ack)
		}
		if err != nil {
			t.Fatal(err)
		}
		return conn, ack.After
	}
	for i, s := range streams {
		_, places := subscribe(s, "")
		for deadline := time.Now().Add(waitFor); !maps.Equal(s.places, places) && s.failed == "" && time.Now().Before(deadline); {
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			s.read(ctx, network.ln.Addr().String())
			cancel()
		}
		if !maps.Equal(s.places, places) {
			t.Errorf("account %d: the stream ends at %v, the engine is at %v", i+1, s.places, places)
		}
	}
	joins := 0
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
			if o.account != account || o.status() == "open" {
				continue
			}
			ended++
			if got, told := s.ends[id]; !told {
				t.Errorf("account %d was not told that order %d is %s", account, id, o.status())
			} else {
				f.checkOrder(t, o, got)
			}
		}
		if len(s.ends) != ended {
			t.Errorf("account %d was told of the ends of %d orders, %d have ended", account, len(s.ends), ended)
		}
	}
	t.Logf("%d kills, %d connections cut, %d subscriptions, %d orders", kills, network.cuts.Load(), joins, len(f.byID))

	var open [3]int
	for i, c := range f.accounts {
		open[i] = len(listOrders(t, c, p.base))
	}
	subscribe(streams[0], `,"cancel_on_disconnect":true`)
	p.kill(t)
	p = startProcess(t, bin, dir, flags...)
	for i, c := range f.accounts {
		want := open[i]
		if i == 0 {
			want = 0
		}
		if n := len(listOrders(t, c, p.base)); n != want || open[i] == 0 {
			t.Errorf("account %d: %d orders open after the kill, %d before; want %d", i+1, n, open[i], want)
		}
	}
}
