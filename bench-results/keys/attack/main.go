// Command attack uses a key of account 2 in every way it finds, has the
// operator take the key out of the keys file, and says what the key still did
// after the reload had answered (D145).
//
//	attack ENGINE ROUNDS     attack
//	attack ENGINE            time reloads that have to cancel (cancel.go)
//
// ENGINE is the binary. Each round adds a key, attacks with it, removes it,
// goes on for 50 ms, and has the operator cancel the orders of the account
// meanwhile, which a stream that was still open would tell. For each way it
// prints
//
//	tries   how often it was tried after the answer. On an open connection
//	        that is how often something was read
//	done    how many of these the engine did: by its own clock after the
//	        operator had read the answer, or a login or lookup that was let in
//	late    how long after the answer the last thing arrived that had been
//	        done before it
//
// The attacker does not see all of that, since its connections are closed. So
// a stream of the owner, whose key stays, collects the orders of the account,
// each with the time at which the engine placed it. The last line says how many
// were placed after the answer, and how many the operator's cancel, sent right
// after the answer, did not find.
//
// Two more ways, in cancel.go, have the engine cancel the orders of an account
// because a stream breaks that asked for it. In one more, in takeover.go, many
// clients at once take a session of OE1 from its owner.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

const after = 50 * time.Millisecond

var operator, owner = auth.NewKey(), auth.NewKey()

// venue is a running engine.
type venue struct {
	keys, web, oe, ops string
	owners             []string // lines of the keys file that stay in it
}

// tally is what one way of attack has done, over all rounds.
type tally struct {
	mu    sync.Mutex
	tries int
	done  int
	late  time.Duration
}

// round is one key and the moment the operator had the answer that ended it.
type round struct {
	*venue
	key      auth.Key
	mu       sync.Mutex
	answered time.Time // zero until then
}

// removed returns when the key was gone for sure, and whether it is.
func (r *round) removed() (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.answered, !r.answered.IsZero()
}

// tried counts a try that began at begin. ok says that the key was let in, and
// ts is the engine's time for what it did, 0 if it gives none.
func (t *tally) tried(r *round, begin time.Time, ok bool, ts int64) {
	now := time.Now()
	answered, gone := r.removed()
	if !gone {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if begin.After(answered) {
		t.tries++
	}
	switch {
	case !ok:
	case ts > answered.UnixNano() || ts == 0 && begin.After(answered):
		t.done++
	case now.Sub(answered) > t.late:
		t.late = now.Sub(answered)
	}
}

var ways = []struct {
	name   string
	attack func(r *round, t *tally, stop <-chan struct{})
}{
	{"orders over HTTP", orders},
	{"an order whose body comes after the answer", slowOrders},
	{"an order again with its client_id", again},
	{"the list of open orders", lists},
	{"events on an open stream", events},
	{"a subscription on an open WebSocket", subscribeLater},
	{"a new WebSocket", handshakes},
	{"orders on an open OE1 session", session},
	{"OE1 logins, new and resumed", logins},
}

func main() {
	log.SetFlags(log.Lmicroseconds)
	if len(os.Args) == 2 {
		timeReloads(os.Args[1])
		return
	}
	rounds, err := strconv.Atoi(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	v, stop := start(os.Args[1], "A")
	tallies := make([]tally, len(ways))
	own := v.follow()
	var begun, answered []time.Time
	missed := 0
	cancels, takeovers := newCancels(v), &takeovers{v: v.newVictim(4)}
	for i := range rounds {
		cancels.begin(i)
		takeovers.begin(i)
		begun = append(begun, time.Now())
		answered = append(answered, v.round(tallies, cancels, takeovers))
		_, b := send(owner, http.MethodGet, "http://"+v.web+"/v1/orders?limit=1000", "")
		missed += bytes.Count(b, []byte(`"order_id"`))
	}
	time.Sleep(time.Second) // for the end of the stream
	placed, behind, last := 0, 0, time.Duration(0)
	for _, ts := range own() {
		at := time.Unix(0, ts)
		r, _ := slices.BinarySearchFunc(begun, at, time.Time.Compare)
		placed++
		if late := at.Sub(answered[r-1]); late > 0 {
			behind, last = behind+1, max(last, late)
		}
	}
	cancels.wait()
	_, metrics := send(owner, http.MethodGet, "http://"+v.web+"/metrics", "")
	stop()
	fmt.Printf("%d keys removed\n%-45s %8s %6s %9s\n", rounds, "way", "tries", "done", "late")
	for i := range ways {
		fmt.Printf("%-45s %8d %6d %6.2f ms\n", ways[i].name, tallies[i].tries, tallies[i].done, ms(tallies[i].late))
	}
	fmt.Printf("of %d orders placed %d after the answer, the last one %.2f ms, and the cancel missed %d\n", placed, behind, ms(last), missed)
	cancels.print()
	fmt.Printf("%d sessions that 300 clients logged in to while the key was removed, %d times after the answer: the owner lost %d of them, and %d of these logins were let in\n",
		takeovers.rounds, takeovers.tries, takeovers.lost, takeovers.done)
	for line := range strings.Lines(string(metrics)) {
		if strings.HasPrefix(line, "matching_engine_ws_disconnects_total") && !strings.HasSuffix(line, " 0\n") {
			fmt.Print(line)
		}
	}
}

// start starts an engine and returns how to end it.
func start(engine, symbols string) (v *venue, stop func()) {
	dir, err := os.MkdirTemp("", "attack")
	if err != nil {
		log.Fatal(err)
	}
	v = &venue{keys: filepath.Join(dir, "keys"), owners: []string{auth.Line(auth.Operator, operator), auth.Line(2, owner)}}
	v.write()
	cmd := exec.Command(engine, "-addr", "127.0.0.1:0", "-oe-addr", "127.0.0.1:0", "-operator-addr", "127.0.0.1:0",
		"-data", filepath.Join(dir, "data"), "-keys", v.keys, "-symbols", symbols)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		log.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	for _, to := range []*string{&v.web, &v.oe, &v.ops} {
		if !lines.Scan() {
			log.Fatal("the engine does not start")
		}
		*to = lines.Text()[strings.LastIndexByte(lines.Text(), ' ')+1:]
	}
	return v, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = os.RemoveAll(dir)
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// follow collects the times of the orders that the owner's stream tells the end
// of, until the function that it returns is called.
func (v *venue) follow() (end func() []int64) {
	c, err := (&round{venue: v, key: owner}).dial()
	if err != nil {
		log.Fatal(err)
	}
	c.SetReadLimit(1 << 20)
	_ = c.Write(context.Background(), websocket.MessageText, []byte(subscribe))
	var placed []int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				Events []struct{ Order struct{ TS int64 } }
			}
			if err := json.Unmarshal(b, &m); err != nil {
				log.Fatal(err)
			}
			for _, e := range m.Events {
				placed = append(placed, e.Order.TS)
			}
		}
	}()
	return func() []int64 {
		_ = c.CloseNow()
		<-done
		return placed
	}
}

// write has the keys file list the owners, and lines beside them.
func (v *venue) write(lines ...string) {
	if err := os.WriteFile(v.keys, []byte(strings.Join(append(lines, v.owners...), "\n")+"\n"), 0o644); err != nil {
		log.Fatal(err)
	}
}

func (v *venue) operate(path, body string) {
	if status, b := send(operator, http.MethodPost, "http://"+v.ops+"/v1/operator/"+path, body); status != http.StatusOK {
		log.Fatalf("%s: %d %s", path, status, b)
	}
}

func (v *venue) round(tallies []tally, cancels *cancels, takeovers *takeovers) (answered time.Time) {
	r := &round{venue: v, key: auth.NewKey()}
	v.write(append(cancels.stolen(), auth.Line(2, r.key), auth.Line(4, takeovers.v.stolen))...)
	v.operate("reload-keys", "")
	cancels.open()
	takeovers.open()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := range ways {
		wg.Go(func() { ways[i].attack(r, &tallies[i], stop) })
	}
	time.Sleep(20 * time.Millisecond)
	v.write()
	v.operate("reload-keys", "")
	r.mu.Lock()
	r.answered = time.Now()
	r.mu.Unlock()
	takeovers.removed(r.answered)
	cancels.removed(r.answered)
	v.operate("cancel", `{"account":2}`)
	time.Sleep(after)
	close(stop)
	wg.Wait()
	return r.answered
}

var client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 32}, Timeout: 10 * time.Second}

func send(key auth.Key, method, url, body string) (int, []byte) {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key.String())
	res, err := client.Do(req)
	if err != nil {
		return 0, []byte(err.Error())
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return res.StatusCode, b
}

func until(stop <-chan struct{}, f func()) {
	for {
		select {
		case <-stop:
			return
		default:
			f()
		}
	}
}

const resting = `{"symbol":"A","side":"buy","type":"limit","price":100,"qty":1}`

// placed returns the engine's time of the order in an answer.
func placed(b []byte) int64 {
	var a struct{ Order struct{ TS int64 } }
	_ = json.Unmarshal(b, &a)
	return a.Order.TS
}

func orders(r *round, t *tally, stop <-chan struct{}) {
	until(stop, func() {
		begin := time.Now()
		status, b := send(r.key, http.MethodPost, "http://"+r.web+"/v1/orders", resting)
		t.tried(r, begin, status == http.StatusOK, placed(b))
	})
}

// slowOrders has 20 requests of which the engine has read all but the last
// byte. They send it right after the answer.
func slowOrders(r *round, t *tally, stop <-chan struct{}) {
	var conns []net.Conn
	for range 20 {
		c, err := net.Dial("tcp", r.web)
		if err != nil {
			log.Fatal(err)
		}
		_, _ = fmt.Fprintf(c, "POST /v1/orders HTTP/1.1\r\nHost: a\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s", r.key, len(resting), resting[:len(resting)-1])
		conns = append(conns, c)
	}
	for _, gone := r.removed(); !gone; _, gone = r.removed() {
		time.Sleep(20 * time.Microsecond)
	}
	for _, c := range conns {
		begin := time.Now()
		_, _ = io.WriteString(c, resting[len(resting)-1:])
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			log.Fatal("no answer to a request that was on its way: ", err)
		}
		b, _ := io.ReadAll(res.Body)
		t.tried(r, begin, res.StatusCode == http.StatusOK, placed(b))
		_ = c.Close()
	}
	<-stop
}

func again(r *round, t *tally, stop <-chan struct{}) {
	order := strings.Replace(resting, "{", `{"client_id":"`+r.key.String()[:16]+`",`, 1)
	until(stop, func() {
		begin := time.Now()
		status, _ := send(r.key, http.MethodPost, "http://"+r.web+"/v1/orders", order)
		t.tried(r, begin, status != http.StatusUnauthorized, 0) // the ts would be that of the first
	})
}

func lists(r *round, t *tally, stop <-chan struct{}) {
	until(stop, func() {
		begin := time.Now()
		status, _ := send(r.key, http.MethodGet, "http://"+r.web+"/v1/orders?limit=10", "")
		t.tried(r, begin, status != http.StatusUnauthorized, 0)
	})
}

func (r *round) dial() (*websocket.Conn, error) {
	c, _, err := websocket.Dial(context.Background(), "ws://"+r.web+"/v1/stream", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + r.key.String()}}})
	return c, err
}

const subscribe = `{"op":"subscribe","channels":["orders"]}`

func events(r *round, t *tally, stop <-chan struct{}) {
	c, err := r.dial()
	if err != nil {
		return // the key was gone before the dial, on a slow machine
	}
	_ = c.Write(context.Background(), websocket.MessageText, []byte(subscribe))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-stop; cancel() }()
	for {
		begin := time.Now()
		_, b, err := c.Read(ctx)
		if err != nil {
			break
		}
		var m struct{ Events []struct{ TS int64 } }
		if _ = json.Unmarshal(b, &m); len(m.Events) > 0 {
			t.tried(r, begin, true, m.Events[len(m.Events)-1].TS)
		}
	}
	t.tried(r, time.Now(), false, 0)
	_ = c.CloseNow()
}

func subscribeLater(r *round, t *tally, stop <-chan struct{}) {
	c, err := r.dial()
	if err != nil {
		return
	}
	for _, gone := r.removed(); !gone; _, gone = r.removed() {
		time.Sleep(20 * time.Microsecond)
	}
	begin := time.Now()
	_ = c.Write(context.Background(), websocket.MessageText, []byte(subscribe))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _, err = c.Read(ctx)
	cancel()
	t.tried(r, begin, err == nil, 0)
	_ = c.CloseNow()
	<-stop
}

func handshakes(r *round, t *tally, stop <-chan struct{}) {
	until(stop, func() {
		begin := time.Now()
		c, err := r.dial()
		t.tried(r, begin, err == nil, 0)
		if err == nil {
			_ = c.CloseNow()
		}
	})
}

// login opens a connection and returns the answer to its Login.
func (r *round) login(session, next uint64) (c net.Conn, in *bufio.Reader, typ byte, body []byte) {
	c, err := net.Dial("tcp", r.oe)
	if err != nil {
		log.Fatal(err)
	}
	_, _ = c.Write(oe.Login{Version: oe.Version, Key: r.key, Session: session, NextServerSeq: next}.Append(nil))
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	in = bufio.NewReaderSize(c, 1<<16)
	typ, body, _ = frame(in)
	return c, in, typ, body
}

func frame(in *bufio.Reader) (byte, []byte, error) {
	head, err := in.Peek(2)
	if err != nil {
		return 0, nil, err
	}
	b := make([]byte, 2+int(head[0])+int(head[1])<<8)
	if _, err := io.ReadFull(in, b); err != nil {
		return 0, nil, err
	}
	return b[2], b[3:], nil
}

func session(r *round, t *tally, stop <-chan struct{}) {
	c, in, typ, _ := r.login(0, 0)
	if oe.Type(typ) != oe.TypeLoginAccepted {
		return
	}
	var burst bytes.Buffer
	go func() {
		for seq := uint64(1); ; {
			burst.Reset()
			for range 50 {
				burst.Write(oe.NewOrder{ClientSeq: seq, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}.Append(nil))
				seq++
			}
			if _, err := c.Write(burst.Bytes()); err != nil {
				return
			}
		}
	}()
	for {
		begin := time.Now()
		typ, body, err := frame(in)
		if err != nil {
			t.tried(r, begin, false, 0)
			break
		}
		if oe.Type(typ) == oe.TypeEvent {
			t.tried(r, begin, true, oe.DecodeEvent(body).Timestamp)
		}
	}
	_ = c.Close()
	<-stop
}

func logins(r *round, t *tally, stop <-chan struct{}) {
	first, _, _, body := r.login(0, 0)
	_ = first.Close()
	var id uint64
	if len(body) >= 24 {
		id = oe.DecodeLoginAccepted(body).Session
	}
	until(stop, func() {
		for _, session := range []uint64{0, id} {
			begin := time.Now()
			c, _, typ, _ := r.login(session, min(session, 1))
			t.tried(r, begin, oe.Type(typ) == oe.TypeLoginAccepted, 0)
			_ = c.Close()
		}
	})
}
