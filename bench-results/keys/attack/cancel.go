package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

const (
	ask   = `{"op":"subscribe","channels":["orders"],"after":{},"cancel_on_disconnect":true}`
	leave = `{"op":"unsubscribe","channels":["orders"]}`

	stalledEvery = 10 // rounds
	stalledFor   = 16 * time.Second
)

// victim is an account of which one key is stolen and another stays.
type victim struct {
	*venue
	account       engine.Account
	owner, stolen auth.Key
	conn          *websocket.Conn // of the stolen key

	mu       sync.Mutex
	canceled []canceled // its orders that went as a stream had broken
}

// canceled is when the engine placed an order and when it canceled it.
type canceled struct{ placed, at int64 }

// newVictim makes a key for the owner of account, which is in the keys file from
// the next time that it is written.
func (v *venue) newVictim(account engine.Account) *victim {
	c := &victim{venue: v, account: account, owner: auth.NewKey()}
	v.owners = append(v.owners, auth.Line(account, c.owner))
	return c
}

// watch collects from the owner's stream when the engine canceled an order of
// the account as if the account had asked. The owner cancels none.
func (c *victim) watch() {
	conn, err := (&round{venue: c.venue, key: c.owner}).dial()
	if err != nil {
		log.Fatal(err)
	}
	conn.SetReadLimit(1 << 20)
	_ = conn.Write(context.Background(), websocket.MessageText, []byte(subscribe))
	go func() {
		for {
			_, b, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				Events []struct {
					TS    int64
					Order struct {
						Reason string
						TS     int64
					}
				}
			}
			if err := json.Unmarshal(b, &m); err != nil {
				log.Fatal(err)
			}
			c.mu.Lock()
			for _, e := range m.Events {
				if e.Order.Reason == "user_cancel" {
					c.canceled = append(c.canceled, canceled{e.Order.TS, e.TS})
				}
			}
			c.mu.Unlock()
		}
	}()
}

func (c *victim) place(n int) {
	for range n {
		if status, b := send(c.owner, http.MethodPost, "http://"+c.web+"/v1/orders", resting); status != http.StatusOK {
			log.Fatalf("an order of account %d: %d %s", c.account, status, b)
		}
	}
}

// after returns how many orders were canceled after t, and how long after it
// the last one was.
func (c *victim) after(t time.Time) (n int, last time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, o := range c.canceled {
		if late := time.Unix(0, o.at).Sub(t); late > 0 {
			n, last = n+1, max(last, late)
		}
	}
	return n, last
}

// cancels are the two ways that have the engine cancel:
//
//	broken   every second round, a stream that had asked for it before its key
//	         was removed. The owner has 20 orders then, and places more on 32
//	         connections before, during and after the reload. The other rounds
//	         are without it, as the reload waits for the cancels, and what else
//	         is late would not show
//	stalled  every tenth round, a client that takes nothing, so that the engine
//	         cannot end its connection for a while. In that time it asks and
//	         unsubscribes in turns. The owner places 5 orders once the reload
//	         has answered
type cancels struct {
	venue           *venue
	broken, stalled *victim         // stalled is nil in most rounds
	unread          int             // messages that nobody reads, for stalled
	breaks          bool            // this round
	breaksStalled   bool            // and nobody reads what its stream is sent
	answer          chan struct{}   // closed when the reload of a round with breaks has answered
	answered        [2][]time.Time  // of the rounds with breaks, without and with breaksStalled
	since           [2]atomic.Int64 // orders of broken that were sent after the answer
	placing         sync.WaitGroup
	wg              sync.WaitGroup

	mu       sync.Mutex
	stalls   int
	tries    int
	done     int           // orders of the stalled that were canceled after the answer
	late     time.Duration // and when the last of them was
	outlived time.Duration // how long a stalled connection took what it was sent
}

func newCancels(v *venue) *cancels {
	c := &cancels{venue: v, broken: v.newVictim(3)}
	v.write()
	v.operate("reload-keys", "")
	c.broken.watch()
	return c
}

func (c *cancels) begin(round int) {
	c.broken.stolen, c.breaks, c.breaksStalled, c.stalled = auth.NewKey(), round%2 == 1, round%4 == 3, nil
	c.unread = 70 + 90*(round/stalledEvery%2)
	if round%stalledEvery == 0 {
		c.stalled = c.venue.newVictim(engine.Account(1000 + round)) // each its own: it goes on for many rounds
		c.stalled.stolen = auth.NewKey()
	}
}

// stolen returns the lines of the keys that this round removes.
func (c *cancels) stolen() []string {
	lines := []string{auth.Line(c.broken.account, c.broken.stolen)}
	if c.stalled != nil {
		lines = append(lines, auth.Line(c.stalled.account, c.stalled.stolen))
	}
	return lines
}

// open opens the streams of the stolen keys.
func (c *cancels) open() {
	if c.breaks {
		c.broken.place(20)
		if err := c.broken.ask(); err != nil {
			log.Fatal(err)
		}
		if c.breaksStalled {
			c.broken.stall(70) // or it has broken already, which is as good
		}
		c.answer = make(chan struct{})
		for range 32 {
			c.placing.Go(func() {
				for over := 0; over < 3; { // three after the answer
					select {
					case <-c.answer:
						over++
						c.since[c.kind()].Add(1)
					default:
					}
					c.broken.place(1)
				}
			})
		}
	}
	if c.stalled != nil {
		c.stalled.watch()
		if c.stalled.dial(context.Background()) != nil || !c.stalled.stall(c.unread) {
			c.stalled = nil
		}
	}
}

// ask opens a stream of the stolen key that asks for the cancels, and returns
// once that is in force.
func (c *victim) ask() error {
	if err := c.dial(context.Background()); err != nil {
		return err
	}
	c.conn.SetReadLimit(1 << 20)
	if err := c.conn.Write(context.Background(), websocket.MessageText, []byte(ask)); err != nil {
		return err
	}
	_, _, err := c.conn.Read(context.Background())
	return err
}

// stall sends the stream of the stolen key messages whose answers nobody reads,
// so that the engine cannot write. After 70 of them it goes on as before, and
// after 160 the engine has begun to close it as one that is too slow. How many
// it takes depends on the machine, so main prints why the engine closed. At times
// the network then takes nothing from the client either: with so small a buffer
// it drops the acknowledgements that come with the answers. Such a stream
// cannot attack, and stall returns false.
func (c *victim) stall(unread int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for range unread {
		if c.conn.Write(ctx, websocket.MessageText, []byte(`{"op":"`+strings.Repeat("x", 60_000)+`"}`)) != nil {
			return false
		}
	}
	return true
}

// dial opens a stream with the stolen key and with little room for what is not
// read.
func (c *victim) dial(ctx context.Context) (err error) {
	c.conn, _, err = websocket.Dial(ctx, "ws://"+c.web+"/v1/stream", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err == nil {
				err = conn.(*net.TCPConn).SetReadBuffer(4096)
			}
			return conn, err
		}}},
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.stolen.String()}},
	})
	return err
}

// removed goes on after the reload has answered.
func (c *cancels) removed(answered time.Time) {
	if c.breaks {
		c.answered[c.kind()] = append(c.answered[c.kind()], answered)
		close(c.answer)
		c.placing.Wait()
	}
	if c.stalled != nil {
		c.stalled.place(5)
		stalled := c.stalled
		c.wg.Go(func() { c.attack(stalled, answered) })
	}
}

// attack asks and unsubscribes on the stalled stream of v until its connection
// ends.
func (c *cancels) attack(v *victim, answered time.Time) {
	tries, outlived := 0, time.Duration(0)
	ctx, cancel := context.WithDeadline(context.Background(), answered.Add(stalledFor))
	defer cancel()
	for time.Since(answered) < stalledFor {
		for _, msg := range []string{ask, leave} {
			if v.conn.Write(ctx, websocket.MessageText, []byte(msg)) == nil {
				tries, outlived = tries+1, time.Since(answered)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if n, _ := v.after(answered); n > 0 && n%5 == 0 {
			v.place(5) // for the next try
		}
	}
	_ = v.conn.CloseNow()
	done, late := v.after(answered)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stalls++
	c.tries += tries
	c.done += done
	c.late, c.outlived = max(c.late, late), max(c.outlived, outlived)
}

func (c *cancels) wait() { c.wg.Wait() }

func (c *cancels) kind() int {
	if c.breaksStalled {
		return 1
	}
	return 0
}

func (c *cancels) print() {
	c.broken.mu.Lock()
	for kind, name := range []string{"", ", and that nobody read,"} {
		done, late, taken := 0, time.Duration(0), 0
		for _, o := range c.broken.canceled {
			for _, answered := range c.answered[kind] {
				if d := time.Unix(0, o.at).Sub(answered); d > 0 && d < after {
					done, late = done+1, max(late, d)
					if o.placed > answered.UnixNano() {
						taken++
					}
				}
			}
		}
		fmt.Printf("%d streams that had asked for cancel_on_disconnect%s: %d orders canceled after the answer, the last one %.2f ms, and with them %d of %d that were placed after it\n",
			len(c.answered[kind]), name, done, ms(late), taken, c.since[kind].Load())
	}
	c.broken.mu.Unlock()
	fmt.Printf("%d stalled streams that asked %d times after the answer, for up to %.1f s: %d orders canceled, the last one %.2f ms after it\n",
		c.stalls, c.tries, c.outlived.Seconds(), c.done, ms(c.late))
}

// timeReloads prints how long a reload takes that ends a stream and with it
// cancels the open orders of its account.
func timeReloads(binary string) {
	for _, symbols := range []int{1, 256} {
		names := make([]string, symbols)
		for i := range names {
			names[i] = fmt.Sprintf("S%d", i)
		}
		v, stop := start(binary, strings.Join(names, ","))
		c := v.newVictim(3)
		for _, open := range []int{0, 1000, 100_000} {
			var took []string
			for range 5 {
				c.stolen = auth.NewKey()
				v.write(auth.Line(c.account, c.stolen))
				v.operate("reload-keys", "")
				c.rest(open, symbols)
				if err := c.ask(); err != nil {
					log.Fatal(err)
				}
				v.write()
				begin := time.Now()
				v.operate("reload-keys", "")
				took = append(took, fmt.Sprintf("%.1f", ms(time.Since(begin))))
				_ = c.conn.CloseNow()
			}
			fmt.Printf("%d symbols, %d open orders: the reload answered after %s ms\n", symbols, open, strings.Join(took, ", "))
		}
		stop()
	}
}

// rest has n orders of the account rest, on the first symbols in turns.
func (c *victim) rest(n, symbols int) {
	conn, in, _, _ := (&round{venue: c.venue, key: c.owner}).login(0, 0)
	_ = conn.SetReadDeadline(time.Time{})
	go func() {
		out := bufio.NewWriter(conn)
		for i := range n {
			_, _ = out.Write(oe.NewOrder{ClientSeq: uint64(i + 1), Symbol: uint8(i % symbols), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}.Append(nil))
		}
		_ = out.Flush()
	}()
	for done := 0; done < n; {
		typ, _, err := frame(in)
		if err != nil {
			log.Fatal(err)
		}
		if oe.Type(typ) == oe.TypeDone {
			done++
		}
	}
	_ = conn.Close()
}
