package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/flow"
)

// config is one measurement: the flow offered to the engine at addr at a
// fixed rate.
type config struct {
	key      auth.Key // presented with every order and cancel, and at the OE1 Login
	addr     string
	symbol   string
	symbols  []string // over REST, new orders go to these in turn; symbol alone if empty
	rate     float64  // requests per second
	warmup   time.Duration
	duration time.Duration
	conns    int
	seed     uint64
	sd       float64
	pushWait time.Duration // tests: how long to wait for pushes still missing at the end; 0 means 5 s

	// The OE1 mode, measureOE. At most one of orders, ioc and ackCancel is
	// set; none means Pings.
	oeAddr     string
	orders     bool   // flow R3: the order flow of SPEC §9
	ioc        bool   // flow R1: IOC orders that cancel at once
	ackCancel  bool   // flow R2: each order is canceled once its Done is in
	httpAddr   string // with an order flow: the engine's HTTP address, for the trades counter and the stream
	push       bool   // flow T: time and check the trade pushes of the R3 run
	spin       bool
	maxSendLag time.Duration            // of a valid run, at p99.9
	replyWait  time.Duration            // tests: how long to wait for replies still missing at the end; 0 means 5 s
	oeDial     func() (net.Conn, error) // tests: instead of dialing oeAddr
	beforeSend func(i int)              // tests: called before each write that carries an order, with its first
}

// orderFlow reports whether the OE1 mode sends orders rather than Pings.
func (c config) orderFlow() bool { return c.orders || c.ioc || c.ackCancel }

// pushTimeout is how long a run waits at its end for the pushes still
// missing.
func (c config) pushTimeout() time.Duration {
	if c.pushWait == 0 {
		return 5 * time.Second
	}
	return c.pushWait
}

// replyTimeout is how long the OE1 mode waits at its end for the replies
// still missing.
func (c config) replyTimeout() time.Duration {
	if c.replyWait == 0 {
		return 5 * time.Second
	}
	return c.replyWait
}

// report is the result of a measurement, written as JSON.
type report struct {
	Mode       string             `json:"mode,omitempty"` // OE1: "oe" for Pings, "oe_orders", "oe_ioc" or "oe_ack_cancel" for a flow; REST otherwise
	Spin       bool               `json:"spin,omitempty"`
	SpinRead   bool               `json:"spin_read,omitempty"`   // the reader spun on the socket
	Pinned     []int              `json:"pinned_cpus,omitempty"` // of the pacer and the reader; -1: not pinned
	Symbol     string             `json:"symbol,omitempty"`
	Symbols    int                `json:"symbols,omitempty"` // with -symbols-file: how many, and Symbol is empty
	TargetRate float64            `json:"target_rate"`
	Achieved   float64            `json:"achieved_rate"`
	Warmup     float64            `json:"warmup_s"`
	Duration   float64            `json:"duration_s"`
	Conns      int                `json:"conns"`
	Seed       uint64             `json:"seed"`
	SD         float64            `json:"sd"`
	Go         string             `json:"go"`
	CPUs       int                `json:"cpus"`
	Valid      bool               `json:"valid"`
	Problems   []string           `json:"problems,omitempty"`
	Outcomes   map[string]int     `json:"outcomes"`
	Cancels    int                `json:"cancels_sent,omitempty"` // oe_ack_cancel: Cancels sent for the orders of the window
	Trades     tradeCounts        `json:"trades"`
	Latency    map[string]summary `json:"latency_us"`

	CounterRead bool `json:"counter_read,omitempty"` // OE1 with -http: the engine's trades counter was read before and after the run

	// Series is the main latency row and the send lag per second of the
	// measured part (series.go). Only the OE1 mode has one: the REST workers
	// keep no due time with their samples.
	Series *series `json:"series,omitempty"`
}

// tradeCounts are the trades of the whole run, warmup included, as each
// source counts them; a valid run has them equal.
type tradeCounts struct {
	Replies int `json:"replies"`
	Pushes  int `json:"pushes"`
	Metric  int `json:"metric"` // the rise of matching_engine_trades_total
}

// job is one request of the flow, due at planned.
type job struct {
	op       flow.Op
	planned  time.Time
	measured bool // planned inside the measurement window
}

// loader is the state the workers and the stream reader share.
type loader struct {
	cfg           config
	base          string
	authorization string          // the Authorization header of every request
	end           time.Time       // of the measurement window
	ids           []atomic.Uint64 // order ID by flow order number, once its reply is in
	join          tradeJoin
	tape          tape
}

// measure offers cfg's flow and measures it. Every request is due at a
// fixed time, t0 + i/rate, whether or not earlier requests have been
// answered, and its latency counts from that time, as in wrk2: a server
// that stalls is charged for every request it delayed, not only for those
// in flight (D030). Requests due during the warmup are sent but not
// counted.
func measure(ctx context.Context, cfg config) (report, error) {
	cfg.symbols = cfg.restSymbols()
	l := &loader{cfg: cfg, base: "http://" + cfg.addr, authorization: "Bearer " + cfg.key.String()}
	l.join.init()

	tradesBefore, metricsErr := l.tradesTotal(ctx)
	stream, err := l.subscribe(ctx)
	if err != nil {
		return report{}, fmt.Errorf("subscribing to trades: %w", err)
	}
	var closing atomic.Bool
	streamErr := make(chan error, 1)
	go func() { streamErr <- l.readTrades(stream, &closing) }()
	defer func() { _ = stream.CloseNow() }() // after a failure below

	// One connection per worker, each opened before the load starts and
	// one at a time: Windows refuses connections beyond its listen
	// backlog.
	workers := make([]*worker, cfg.conns)
	for i := range workers {
		if workers[i], err = l.newWorker(ctx); err != nil {
			return report{}, fmt.Errorf("opening connection %d: %w", i+1, err)
		}
	}

	total := int(cfg.rate * (cfg.warmup + cfg.duration).Seconds())
	l.ids = make([]atomic.Uint64, total+1)
	period := float64(time.Second) / cfg.rate
	t0 := time.Now()
	due := func(i int) time.Time { return t0.Add(time.Duration(float64(i) * period)) }
	start := t0.Add(cfg.warmup)
	l.end = start.Add(cfg.duration)
	hiccups := make(chan []int64, 1)
	go func() { hiccups <- sampleHiccups(start, l.end) }()

	jobs := make(chan job, cfg.conns)
	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				w.handle(ctx, j)
			}
		}()
	}

	// Pace in small steps, sending every request that is due: at 50k/s
	// one arrives every 20 µs, finer than a sleep can resolve. If every
	// worker is busy, sends wait, and the delay shows in the latency.
	gen := flow.New(cfg.seed, cfg.sd)
send:
	for i := 0; i < total; {
		for n := min(total, int(float64(time.Since(t0))/period)+1); i < n; i++ {
			select {
			case jobs <- job{op: gen.Next(), planned: due(i), measured: !due(i).Before(start)}:
			case <-ctx.Done():
				break send
			}
		}
		if i < total {
			time.Sleep(time.Until(due(i)))
		}
	}
	close(jobs)
	wg.Wait()
	for _, w := range workers {
		w.client.CloseIdleConnections()
	}
	if err := ctx.Err(); err != nil {
		return report{}, err
	}
	var replied tradeSum
	for _, w := range workers {
		replied = replied.plus(w.trades)
	}
	missing := l.join.wait(cfg.pushTimeout(), &l.tape.pushed, replied.n)
	closing.Store(true)
	_ = stream.Close(websocket.StatusNormalClosure, "")
	err = <-streamErr // the reader has stopped: l.tape is final
	tradesAfter, metricsErrAfter := l.tradesTotal(ctx)
	r := l.report(workers, replied, missing, err, tradesAfter-tradesBefore, errors.Join(metricsErr, metricsErrAfter))
	r.Latency["hiccup"] = summarize(<-hiccups)
	return r, nil
}

// sampleHiccups records, from start to end, how late each 1 ms sleep
// wakes up: a pause of loadgen or of the machine, which adds to every
// latency measured meanwhile.
func sampleHiccups(start, end time.Time) []int64 {
	var late []int64
	time.Sleep(time.Until(start))
	for now := time.Now(); now.Before(end); {
		time.Sleep(hiccupTick)
		t := time.Now()
		late = wokeLate(late, t.Sub(now)-hiccupTick)
		now = t
	}
	return late
}

const hiccupTick = time.Millisecond

// wokeLate appends a wakeup that came d late and, as jHiccup does, the
// wakeups the pause swallowed, each one tick less late, down to one tick:
// so the percentiles weigh a pause by how long it lasted.
func wokeLate(late []int64, d time.Duration) []int64 {
	late = append(late, int64(d))
	for m := d - hiccupTick; m >= hiccupTick; m -= hiccupTick {
		late = append(late, int64(m))
	}
	return late
}

// restSymbols returns the symbols new orders go to over REST, in turn.
func (c config) restSymbols() []string {
	if len(c.symbols) > 0 {
		return c.symbols
	}
	return []string{c.symbol}
}

// subscribeBatch is how many channels one subscribe names, so that the
// message stays under the server's 4 KiB and the acknowledgements under
// its queue of 256 messages.
const subscribeBatch = 100

// subscribe opens the stream and subscribes to the trades of every symbol
// the orders go to, a batch at a time, reading each channel's
// acknowledgement before the next batch.
func (l *loader) subscribe(ctx context.Context) (*websocket.Conn, error) {
	c, _, err := websocket.Dial(ctx, "ws://"+l.cfg.addr+"/v1/stream", nil)
	if err != nil {
		return nil, err
	}
	for batch := range slices.Chunk(l.cfg.restSymbols(), subscribeBatch) {
		channels := make([]string, len(batch))
		for i, s := range batch {
			channels[i] = "trades:" + s
		}
		if err := subscribeTo(ctx, c, channels); err != nil {
			_ = c.CloseNow()
			return nil, err
		}
	}
	return c, nil
}

// subscribeTo subscribes c to channels and reads their acknowledgements.
func subscribeTo(ctx context.Context, c *websocket.Conn, channels []string) error {
	msg, _ := json.Marshal(map[string]any{"op": "subscribe", "channels": channels})
	if err := c.Write(ctx, websocket.MessageText, msg); err != nil {
		return err
	}
	for range channels {
		_, data, err := c.Read(ctx)
		if err != nil {
			return err
		}
		var m struct{ Type string }
		if err := json.Unmarshal(data, &m); err != nil || m.Type != "subscribed" {
			return fmt.Errorf("got %s, want subscribed", data)
		}
	}
	return nil
}

// readTrades checks every trade push on l.tape and notes when the first
// push for each taker order arrives, until the stream ends. It returns nil
// if the stream ended because the run closed it.
func (l *loader) readTrades(c *websocket.Conn, closing *atomic.Bool) error {
	var last uint64
	for {
		_, data, err := c.Read(context.Background())
		at := time.Now()
		if err != nil {
			if closing.Load() {
				return nil
			}
			return err
		}
		var m struct {
			Type          string
			Channel       string
			Seq           uint64
			BookSeq       uint64 `json:"book_seq"`
			Price, Qty    int64
			TakerOrderID  uint64 `json:"taker_order_id"`
			MakerOrderID  uint64 `json:"maker_order_id"`
			Code, Message string
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return err
		}
		switch m.Type {
		case "trade":
			l.tape.push(m.Channel, m.Seq, trade{bookSeq: m.BookSeq, taker: m.TakerOrderID, maker: m.MakerOrderID, price: m.Price, qty: m.Qty})
			if m.TakerOrderID != last { // one order's trades come together
				last = m.TakerOrderID
				l.join.push(m.TakerOrderID, at)
			}
		case "error":
			return fmt.Errorf("stream error %s: %s", m.Code, m.Message)
		}
	}
}
