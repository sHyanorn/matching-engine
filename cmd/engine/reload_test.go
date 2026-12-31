package main

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

// venueKeys is a keys file that a test changes while the engine runs. It
// always has testKey and one key of the operator's.
type venueKeys struct {
	path     string
	operator auth.Key
}

func newVenueKeys(t *testing.T) *venueKeys {
	t.Helper()
	v := &venueKeys{path: filepath.Join(t.TempDir(), "keys"), operator: auth.NewKey()}
	v.write(t)
	return v
}

// write has the file list also the keys of account 2 that are given.
func (v *venueKeys) write(t *testing.T, keys ...auth.Key) {
	t.Helper()
	lines := auth.Line(auth.Operator, v.operator) + "\n" + auth.Line(1, testKey) + "\n"
	for _, k := range keys {
		lines += auth.Line(2, k) + "\n"
	}
	if err := os.WriteFile(v.path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

// as sends a request with key. It never touches t, so any goroutine may call
// it.
func as(key auth.Key, method, url, body string) outcome {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return outcome{err: err}
	}
	req.Header.Set("Authorization", "Bearer "+key.String())
	resp, err := reloadClient.Do(req)
	if err != nil {
		return outcome{err: err}
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close() // the read error, if any, is the one to report
	return outcome{status: resp.StatusCode, body: b, err: err}
}

var reloadClient = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 16}, Timeout: 3 * waitFor}

// reload has the engine at ops read the file again.
func (v *venueKeys) reload(t *testing.T, ops string) {
	t.Helper()
	if o := as(v.operator, http.MethodPost, ops+"/v1/operator/reload-keys", ""); o.err != nil || o.status != http.StatusOK {
		t.Fatalf("reload: %d %s, %v", o.status, o.body, o.err)
	}
}

// oeSession is a session of OE1 that sends orders one after the other.
type oeSession struct {
	conn   net.Conn
	symbol uint8
	buf    []byte
	seq    uint64
}

func newOESession(addr string, key auth.Key, symbol uint8) (*oeSession, error) {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &oeSession{conn: conn, symbol: symbol}
	_, err = conn.Write(oe.Login{Version: oe.Version, Key: key}.Append(nil))
	return s, err
}

// done returns the next Done, once it has come.
func (s *oeSession) done() (oe.Done, error) {
	_ = s.conn.SetReadDeadline(time.Now().Add(waitFor))
	for {
		typ, body, n, err := oe.Next(s.buf)
		if err != nil {
			return oe.Done{}, err
		}
		s.buf = s.buf[n:]
		switch {
		case n > 0 && typ == oe.TypeDone:
			return oe.DecodeDone(body), nil
		case n > 0 && typ == oe.TypeLoginRejected:
			return oe.Done{}, fmt.Errorf("login refused: %v", oe.DecodeLoginRejected(body).Reason)
		case n > 0:
			continue
		}
		var tmp [4096]byte
		k, err := s.conn.Read(tmp[:])
		if k == 0 && err != nil {
			return oe.Done{}, err
		}
		s.buf = append(s.buf, tmp[:k]...)
	}
}

func (s *oeSession) order() error {
	s.seq++
	_, err := s.conn.Write(oe.NewOrder{ClientSeq: s.seq, Symbol: s.symbol, Side: book.Buy, Type: book.Limit, TIF: book.IOC, Price: 900, Qty: 1}.Append(nil))
	return err
}

// TestReloadUnderLoad reloads the keys 1,000 times. Each time account 2 gets a
// new key, and its old one is removed while two clients over HTTP and a
// session of OE1 send orders with it, on a symbol of their own, as fast as they
// can. Once the reload has answered, the book of that symbol, which is asked
// for behind all that is in its queue, may not change any more. All the while clients of account 1, whose key stays, place orders
// over HTTP and on one session, and follow a stream: none is refused, and the
// session and the stream live through all of it.
func TestReloadUnderLoad(t *testing.T) {
	rounds := 1000
	if testing.Short() {
		rounds = 50
	}
	keys := newVenueKeys(t)
	key := auth.NewKey()
	keys.write(t, key)
	in := start(t, t.TempDir(), "-keys", keys.path, "-operator-addr", "127.0.0.1:0", "-oe-addr", "127.0.0.1:0", "-symbols", symbol+",STOLEN")
	order := func(symbol string) string {
		return `{"symbol":"` + symbol + `","side":"buy","type":"limit","tif":"ioc","price":900,"qty":1}`
	}
	bookOfStolen := func() string {
		o := fetch(http.DefaultClient, in.base+"/v1/books/STOLEN")
		if o.err != nil || o.status != http.StatusOK {
			t.Fatalf("the book: %d %s, %v", o.status, o.body, o.err)
		}
		return string(o.body)
	}

	var stop atomic.Bool
	var kept atomic.Int64 // orders of account 1
	var good sync.WaitGroup
	for range 2 {
		good.Go(func() {
			for !stop.Load() {
				o := as(testKey, http.MethodPost, in.base+"/v1/orders", order(symbol))
				if o.err != nil || o.status != http.StatusOK {
					t.Errorf("an order with a key that stays: %d %s, %v", o.status, o.body, o.err)
					return
				}
				kept.Add(1)
				time.Sleep(time.Millisecond) // leaves the CPU to the thieves
			}
		})
	}
	session, err := newOESession(in.oe, testKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	good.Go(func() {
		defer func() { _ = session.conn.Close() }()
		for !stop.Load() {
			if err := session.order(); err != nil {
				t.Errorf("the session with a key that stays: %v", err)
				return
			}
			if d, err := session.done(); err != nil || d.Status != oe.StatusOK {
				t.Errorf("the session with a key that stays: %+v, %v", d, err)
				return
			}
			kept.Add(1)
			time.Sleep(time.Millisecond)
		}
	})
	ws, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(in.base, "http")+"/v1/stream",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + testKey.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(t.Context(), websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"]}`)); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	streamed := make(chan error, 1)
	go func() {
		for {
			if _, _, err := ws.Read(t.Context()); err != nil {
				streamed <- err
				return
			}
		}
	}()

	var stolen atomic.Int64 // orders of account 2
	for i := range rounds {
		before := stolen.Load()
		var thieves sync.WaitGroup
		for range 2 {
			thieves.Go(func() {
				for {
					o := as(key, http.MethodPost, in.base+"/v1/orders", order("STOLEN"))
					if o.err == nil && o.status == http.StatusUnauthorized {
						return
					}
					if o.err != nil || o.status != http.StatusOK {
						t.Errorf("an order with a key that is removed: %d %s, %v; want it taken or 401", o.status, o.body, o.err)
						return
					}
					stolen.Add(1)
				}
			})
		}
		thief, err := newOESession(in.oe, key, 1)
		if err != nil {
			t.Fatal(err)
		}
		thieves.Go(func() {
			for thief.order() == nil { // as fast as the connection takes them, until it ends
				continue
			}
		})
		thieves.Go(func() {
			for {
				if d, err := thief.done(); err != nil {
					_ = thief.conn.Close()
					return
				} else if d.Status == oe.StatusOK {
					stolen.Add(1)
				}
			}
		})
		for deadline := time.Now().Add(waitFor); stolen.Load() < before+3 && !t.Failed(); time.Sleep(100 * time.Microsecond) {
			if time.Now().After(deadline) {
				t.Fatalf("round %d: the key that was added places no orders", i)
			}
		}

		next := auth.NewKey()
		keys.write(t, next)
		keys.reload(t, in.ops)
		then := bookOfStolen()
		waitGroup(t, &thieves, "the clients of the removed key")
		if now := bookOfStolen(); now != then {
			t.Fatalf("round %d: the removed key went on after the answer: the book was %s and is %s", i, then, now)
		}
		select {
		case err := <-streamed:
			t.Fatalf("round %d: the stream of a key that stays: %v", i, err)
		default:
		}
		if t.Failed() {
			break
		}
		key = next
	}
	stop.Store(true)
	waitGroup(t, &good, "the clients of the key that stays")
	t.Logf("%d orders with the key that stays, %d with keys that were removed", kept.Load(), stolen.Load())
}

// TestKillDuringReload kills the engine while it reads its keys file again. The
// next start has the keys of the file, and the orders of an account that has
// none any more, stop orders too: the log knows accounts and no keys (D144).
func TestKillDuringReload(t *testing.T) {
	bin, dir := buildEngine(t), t.TempDir()
	keys := newVenueKeys(t)
	flags := []string{"-keys", keys.path, "-operator-addr", "127.0.0.1:0"}
	p := startProcess(t, bin, dir, flags...)
	for range 5 {
		key := auth.NewKey()
		keys.write(t, key)
		keys.reload(t, p.ops)
		for _, body := range []string{
			orderJSON("buy", 900, 1, ""),
			orderJSON("sell", 1100, 2, ""),
			`{"symbol":"` + symbol + `","side":"sell","type":"limit","price":800,"stop_price":850,"qty":3}`,
		} {
			if o := as(key, http.MethodPost, p.base+"/v1/orders", body); o.err != nil || o.status != http.StatusOK {
				t.Fatalf("an order of account 2: %d %s, %v", o.status, o.body, o.err)
			}
		}
		keys.write(t)
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			as(keys.operator, http.MethodPost, p.ops+"/v1/operator/reload-keys", "")
		}()
		time.Sleep(rand.N(2 * time.Millisecond))
		p.kill(t)
		<-answered

		p = startProcess(t, bin, dir, flags...)
		if o := as(key, http.MethodGet, p.base+"/v1/orders", ""); o.err != nil || o.status != http.StatusUnauthorized {
			t.Errorf("the removed key after the restart: %d %s, %v; want 401", o.status, o.body, o.err)
		}
		if o := as(testKey, http.MethodGet, p.base+"/v1/orders", ""); o.err != nil || o.status != http.StatusOK {
			t.Errorf("the key that stays after the restart: %d %s, %v; want 200", o.status, o.body, o.err)
		}
		if o := as(keys.operator, http.MethodPost, p.ops+"/v1/operator/cancel", `{"account":2}`); string(o.body) != `{"canceled":3}`+"\n" {
			t.Errorf("canceling the orders of an account without a key: %d %s, %v; want all 3 canceled", o.status, o.body, o.err)
		}
	}
}

// TestStartNamesAccountsWithoutAKey: a start warns of the accounts that have
// orders and no key, with their number and the first ten of them, and says
// nothing if there are none.
func TestStartNamesAccountsWithoutAKey(t *testing.T) {
	bin, dir := buildEngine(t), t.TempDir()
	file := filepath.Join(t.TempDir(), "keys")
	own := auth.Line(1, testKey) + "\n"
	lines, keys := own, []auth.Key{testKey}
	for a := range 12 {
		key := auth.NewKey()
		keys = append(keys, key)
		lines += auth.Line(engine.Account(20+a), key) + "\n"
	}
	start := func(lines string) *process {
		t.Helper()
		if err := os.WriteFile(file, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		return startProcess(t, bin, dir, "-keys", file)
	}
	p := start(lines)
	for i, key := range keys {
		body := fmt.Sprintf(`{"symbol":%q,"side":"buy","type":"limit","price":%d,"qty":1}`, symbol, 1+i)
		if o := as(key, http.MethodPost, p.base+"/v1/orders", body); o.err != nil || o.status != http.StatusOK {
			t.Fatalf("order: %d %s, %v", o.status, o.body, o.err)
		}
	}
	p.kill(t)
	p = start(lines)
	p.kill(t)
	if log := p.stderr.String(); strings.Contains(log, "account") {
		t.Errorf("each account has a key, and the start says %s", log)
	}
	p = start(own)
	p.kill(t)
	if log := p.stderr.String(); !strings.Contains(log, `"account_count":12,"first_accounts":[20,21,22,23,24,25,26,27,28,29]}`) {
		t.Errorf("12 accounts have no key, and the start says %s", log)
	}
}
