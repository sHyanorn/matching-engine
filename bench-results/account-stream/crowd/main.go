// Command crowd starts an engine and measures the stream orders on it.
// crowd.sh uses it.
//
//	crowd ENGINE many   1,000 connections ask for the stream of one account,
//	                    and all but four of them do not read
//	crowd ENGINE live   a client that keeps up, at 10,000 orders/s
//	crowd ENGINE far    a client with a round trip of 200 ms catches up
//
// It prints one line. Times are from the ts of an event, the time at which
// the engine took the order that caused it, to its arrival.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

const (
	subscribe = `{"op":"subscribe","channels":["orders"]}`
	missed    = 60_000                 // events, for far
	oneWay    = 100 * time.Millisecond // of a round trip of 200 ms
)

var client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}}

// venue is an engine with the accounts 1 and 2.
type venue struct {
	addr string
	keys [3]auth.Key
	pid  int
}

func main() {
	log.SetFlags(0)
	dir, err := os.MkdirTemp("", "crowd")
	if err != nil {
		log.Fatal(err)
	}
	v := &venue{keys: [3]auth.Key{1: auth.NewKey(), 2: auth.NewKey()}}
	stop, err := v.start(os.Args[1], dir)
	if err == nil {
		var said string
		said, err = map[string]func() (string, error){"many": v.many, "live": v.live, "far": v.far}[os.Args[2]]()
		fmt.Println(said)
		stop()
	}
	if err = errors.Join(err, os.RemoveAll(dir)); err != nil {
		log.Fatal(err)
	}
}

func (v *venue) start(engine, dir string) (stop func(), err error) {
	keys := filepath.Join(dir, "keys")
	if err := os.WriteFile(keys, []byte(auth.Line(1, v.keys[1])+"\n"+auth.Line(2, v.keys[2])+"\n"), 0o644); err != nil {
		return nil, err
	}
	cmd := exec.Command(engine, "-addr", "127.0.0.1:0", "-data", filepath.Join(dir, "data"), "-keys", keys, "-symbols", "A")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	stop = func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	addr, ok := strings.CutPrefix(strings.TrimSpace(line), "listening on ")
	if !ok {
		stop()
		return nil, fmt.Errorf("the engine says %q: %w", line, err)
	}
	v.addr, v.pid = addr, cmd.Process.Pid
	return stop, nil
}

func (v *venue) place(account int, side, tif string) error {
	body := fmt.Sprintf(`{"symbol":"A","side":%q,"type":"limit","tif":%q,"price":100,"qty":1}`, side, tif)
	req, err := http.NewRequest(http.MethodPost, "http://"+v.addr+"/v1/orders", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+v.keys[account].String())
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if b, err := io.ReadAll(res.Body); err != nil || res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s %w", res.Status, b, err)
	}
	return nil
}

// trade has clients send orders for d, those of account 1 to buy and those of
// account 2 to sell, all at one price. Each waits for every, or if that is 0
// for its answer alone. It returns the orders sent in a second.
func (v *venue) trade(clients int, every, d time.Duration) (float64, error) {
	var orders atomic.Int64
	var sending sync.WaitGroup
	errs := make(chan error, clients)
	begun := time.Now()
	for i := range clients {
		sending.Go(func() {
			for due := begun.Add(every * time.Duration(i) / time.Duration(clients)); time.Since(begun) < d; due = due.Add(every) {
				time.Sleep(time.Until(due))
				if err := v.place(1+i%2, []string{"buy", "sell"}[i%2], "gtc"); err != nil {
					errs <- err
					return
				}
				orders.Add(1)
			}
		})
	}
	sending.Wait()
	close(errs)
	return float64(orders.Load()) / d.Seconds(), <-errs
}

// reader reads the stream of an account.
type reader struct {
	conn   *websocket.Conn
	places map[string]string

	mu     sync.Mutex
	times  []time.Duration
	closed error
}

func (v *venue) open(addr string, account int, after string) (*reader, error) {
	conn, _, err := websocket.Dial(context.Background(), "ws://"+addr+"/v1/stream",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + v.keys[account].String()}}})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(1 << 20)
	if err := conn.Write(context.Background(), websocket.MessageText, []byte(strings.TrimSuffix(subscribe, "}")+after+"}")); err != nil {
		return nil, err
	}
	if _, b, err := conn.Read(context.Background()); err != nil || !strings.Contains(string(b), `"subscribed"`) {
		return nil, fmt.Errorf("subscribing: %s %w", b, err)
	}
	return &reader{conn: conn}, nil
}

// read reads until the connection ends, or n events have come if n is not 0,
// and returns how many came and the last place.
func (r *reader) read(n int) (events int, place string) {
	for n == 0 || events < n {
		_, b, err := r.conn.Read(context.Background())
		at := time.Now()
		var m struct {
			Type, Place string
			Events      []struct{ TS int64 }
		}
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		if err == nil && m.Type != "events" {
			err = fmt.Errorf("unexpected: %s", b)
		}
		r.mu.Lock()
		if r.closed = err; err == nil {
			for _, e := range m.Events {
				r.times = append(r.times, at.Sub(time.Unix(0, e.TS)))
			}
		}
		r.mu.Unlock()
		if err != nil {
			return events, place
		}
		events, place = events+len(m.Events), m.Place
	}
	return events, place
}

// figures returns the times so far, and forgets them.
func (r *reader) figures() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.times
	r.times = nil
	if len(t) == 0 {
		return "no events"
	}
	slices.Sort(t)
	return fmt.Sprintf("p50_us %d p99_us %d max_us %d", t[len(t)/2].Microseconds(), t[len(t)*99/100].Microseconds(), t[len(t)-1].Microseconds())
}

func (v *venue) peakMB() int {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", v.pid))
	if err != nil {
		log.Fatal(err)
	}
	_, kb, _ := strings.Cut(string(b), "VmHWM:")
	n, err := strconv.Atoi(strings.Fields(kb)[0])
	if err != nil {
		log.Fatal(err)
	}
	return n * 1024 / 1_000_000
}

// many: the figures are those of account 1, whose one stream is read.
func (v *venue) many() (string, error) {
	other, err := v.open(v.addr, 1, "")
	if err != nil {
		return "", err
	}
	go other.read(0)
	var read []*reader
	for range 4 {
		r, err := v.open(v.addr, 2, "")
		if err != nil {
			return "", err
		}
		read = append(read, r)
		go r.read(0)
	}
	rate, err := v.trade(8, 0, 2*time.Second)
	if err != nil {
		return "", err
	}
	said := fmt.Sprintf("alone orders/s %.0f %s with orders/s ", rate, other.figures())
	var idle []net.Conn
	for range 1000 - len(read) {
		c, err := v.raw()
		if err != nil {
			return said, err
		}
		defer func() { _ = c.Close() }()
		idle = append(idle, c)
	}
	// Less than the 10 s after which one that does not read is closed.
	if rate, err = v.trade(8, 0, 8*time.Second); err != nil {
		return said, err
	}
	said += fmt.Sprintf("%.0f %s peak_MB %d", rate, other.figures(), v.peakMB())
	closed, refused := 0, 0
	for _, r := range append(read, other) {
		r.mu.Lock()
		if r.closed != nil {
			closed++
		}
		r.mu.Unlock()
	}
	for _, c := range idle {
		b := make([]byte, 4096)
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		if n, _ := c.Read(b); strings.Contains(string(b[:n]), "too_many_streams") {
			refused++
		}
	}
	return said + fmt.Sprintf(" readers_closed %d refused %d", closed, refused), nil
}

// raw opens a connection that asks for the stream of account 2 and then reads
// nothing. It has a small buffer.
func (v *venue) raw() (net.Conn, error) {
	c, err := net.Dial("tcp", v.addr)
	if err != nil {
		return nil, err
	}
	_ = c.(*net.TCPConn).SetReadBuffer(4096)
	_, err = fmt.Fprintf(c, "GET /v1/stream HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nAuthorization: Bearer %s\r\n\r\n", v.keys[2])
	if err == nil {
		// HTTP/1.1 101, and the rest stays unread but for its first bytes later.
		_, err = io.ReadFull(c, make([]byte, 12))
	}
	if err == nil { // a text frame, masked with zeros
		_, err = c.Write(append([]byte{0x81, byte(0x80 | len(subscribe)), 0, 0, 0, 0}, subscribe...))
	}
	return c, err
}

func (v *venue) live() (string, error) {
	r, err := v.open(v.addr, 1, "")
	if err != nil {
		return "", err
	}
	go r.read(0)
	const clients, rate = 32, 10_000
	pause := time.Second * clients / rate
	if _, err := v.trade(clients, pause, time.Second); err != nil {
		return "", err
	}
	r.figures() // that was the warmup
	got, err := v.trade(clients, pause, 5*time.Second)
	time.Sleep(100 * time.Millisecond)
	return fmt.Sprintf("orders/s %.0f %s", got, r.figures()), err
}

func (v *venue) far() (string, error) {
	var sending sync.WaitGroup
	for i := range 32 {
		sending.Go(func() {
			for n := i; n < missed; n += 32 {
				if err := v.place(1, "buy", "ioc"); err != nil { // ends at once
					log.Fatal(err)
				}
			}
		})
	}
	sending.Wait()
	addr, err := v.delayed()
	if err != nil {
		return "", err
	}
	after, got, closed := `,"after":{}`, 0, 0
	begun := time.Now()
	for got < missed {
		r, err := v.open(addr, 1, after)
		if err != nil {
			return "", err
		}
		n, place := r.read(missed - got)
		if got += n; got < missed {
			if closed++; closed > 100 {
				return "", r.closed
			}
			after = fmt.Sprintf(`,"after":{"A":%q}`, place)
		}
	}
	return fmt.Sprintf("events %d took_s %.1f closed %d", got, time.Since(begun).Seconds(), closed), nil
}

// delayed returns an address that leads to the engine and takes oneWay in
// each direction, whatever the amount.
func (v *venue) delayed() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			b, err := net.Dial("tcp", v.addr)
			if err != nil {
				_ = a.Close()
				continue
			}
			go carry(a, b)
			go carry(b, a)
		}
	}()
	return ln.Addr().String(), nil
}

func carry(to, from net.Conn) {
	type part struct {
		due  time.Time
		data []byte
	}
	parts := make(chan part, 1<<16)
	go func() {
		defer close(parts)
		for {
			b := make([]byte, 16<<10)
			n, err := from.Read(b)
			if n > 0 {
				parts <- part{time.Now().Add(oneWay), b[:n]}
			}
			if err != nil {
				return
			}
		}
	}()
	for p := range parts {
		time.Sleep(time.Until(p.due))
		if _, err := to.Write(p.data); err != nil {
			break
		}
	}
	_ = to.Close()
	_ = from.Close()
	for range parts { // until the reader has seen the end
	}
}
