package engine

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/spin"
)

type reqKind uint8

const (
	reqCommand  reqKind = iota + 1 // log cmd, then apply it to the book
	reqRetry                       // a new order whose client_id another order holds: answer with that one
	reqReused                      // the same, but the two ask for different things: refuse it
	reqAsAsked                     // an amend whose order has the price and quantity it asks for: answer with the order
	reqHalted                      // a new order or an amend while the symbol is halted: refuse it
	reqBadPrice                    // one with a price outside the symbol's limits: refuse it
	reqBadStop                     // the same for its stop price
	reqBadQty                      // the same for its quantity
	reqTooMany                     // a stop order of an account that has the most it can have: refuse it
	reqRead                        // run read
)

// request is one unit of work for a market's goroutine, passed by value, so
// what only queries need is behind read. A command is answered through sink,
// with tag, if it has one, and through reply otherwise. reply is buffered
// (capacity 1), so the goroutine never blocks on a caller that stopped
// waiting.
type request struct {
	kind     reqKind
	account  Account
	amend    uint32 // the number of an amend
	cmd      book.Command
	clientID string
	name     *name // the client_id's: the order's own, or for a retry the one that holds it
	read     func()
	reply    chan response
	sink     Sink
	tag      uint64
}

type response struct {
	id     book.OrderID // of the order a retry's client_id names
	events []book.Event
	// firstTrade is the ID of the first trade among events, 0 if there is
	// none.
	firstTrade uint64
	trades     int // of the command, as in Result
	status     OrderStatus
	err        error
}

// market is one symbol: its book, its command log and the goroutine that
// owns both. Every field below in is touched only by that goroutine once
// run has started.
type market struct {
	symbol string
	index  int
	layout idLayout // of the engine's order IDs
	in     chan request

	maxBatch   int
	clock      func() int64
	book       *book.Book
	log        *cmdLog
	batch      []request
	touched    []Sink // sinks that got a reply in this batch, in order, without repeats of the last
	logBuf     []byte
	recEnds    []int        // end offset in logBuf of each command's record
	out        []book.Event // reused output buffer for book.Apply
	firstTrade uint64       // the ID of the first trade in out, 0 if there is none
	subs       []*Subscription
	orders     *orderTracker
	tape       tradeTape
	traded     chan struct{} // closed at the next trade, nil while nobody waits for one
	names      symbolNames
	halted     atomic.Bool // takes no new orders (D093); written by the goroutine only
	limits     Limits
	maxStops   int
	counter    uint64       // highest order-ID counter of a new order replayed on startup
	snaps      *snapshotter // told of every sealed segment
	openOrders atomic.Int64 // how many orders rested after the last batch, for other goroutines
	followers  *followers   // the engine's
	feeder     *feeder      // the engine's
	fed        position     // up to where copies has the trades and finished orders
	copies     struct {
		sync.Mutex
		fed
	}

	closeErr error // set by shutdown, read by Engine.Close after run returns
}

// newMarket returns the market of symbol, at index, with an empty book and
// order history, and no log.
func newMarket(symbol string, index int, layout idLayout, cfg Config, names *clientIDs) *market {
	limits, ok := cfg.Limits[symbol]
	if !ok {
		limits = NoLimits
	}
	return &market{
		symbol:   symbol,
		limits:   limits,
		maxStops: cfg.MaxStops,
		index:    index,
		layout:   layout,
		in:       make(chan request, cfg.QueueSize),
		maxBatch: cfg.MaxBatch,
		clock:    cfg.Clock,
		book:     book.New(),
		orders:   newOrderTracker(symbol, cfg.History, firstHistory(len(cfg.Symbols))),
		tape:     tradeTape{recent: recent[Trade]{limit: cfg.Trades}},
		names:    symbolNames{table: names},
	}
}

// openMarket restores symbol's newest snapshot in dir, if files holds one,
// and replays the segments of its log after the records the snapshot
// covers; without a snapshot it replays every segment. It then removes the
// older snapshots and the segments the snapshot covers, which a crash left
// (D074). It returns the market, the records the snapshot covers and the
// first records of the segments it replayed.
func openMarket(dir, symbol string, index int, layout idLayout, files symbolFiles, cfg Config, places syncPlaces, names *clientIDs) (*market, uint64, []uint64, error) {
	m := newMarket(symbol, index, layout, cfg, names)
	segs := files.segs
	var covered uint64
	var covers []string // the files the snapshot covers
	if n := len(files.snaps); n > 0 {
		covered = files.snaps[n-1]
		path := snapPath(dir, symbol, covered)
		b, err := os.ReadFile(path)
		if err == nil {
			var got uint64
			if got, err = m.restore(b); err == nil && got != covered {
				err = fmt.Errorf("%w: the snapshot covers %d records, its name %d", ErrCorruptLog, got, covered)
			}
		}
		if err != nil {
			return nil, 0, nil, fmt.Errorf("%s: %w", path, err)
		}
		k := slices.Index(segs, covered+1)
		if k < 0 {
			return nil, 0, nil, fmt.Errorf("%s: %w: the snapshot covers %d records, and no segment starts at record %d", path, ErrCorruptLog, covered, covered+1)
		}
		covers = segPaths(dir, symbol, segs[:k])
		for _, c := range files.snaps[:n-1] {
			covers = append(covers, snapPath(dir, symbol, c))
		}
		segs = segs[k:]
	}
	log, segs, err := openLog(dir, symbol, index, layout, covered, segs, files.next, cfg, places, func(rec logRecord) error {
		return m.replay(rec, cfg.onReplay)
	})
	if err != nil {
		return nil, 0, nil, err
	}
	log.notify = func(first, next uint64) {
		if m.snaps != nil {
			m.snaps.sealed(m.index, first, next)
		}
	}
	m.log = log
	if len(covers) > 0 {
		// The snapshot is durable before the records it covers go.
		err := cfg.trace.step("syncdir", dir, syncDir(dir))
		for _, path := range covers {
			if err == nil {
				err = cfg.trace.step("remove", path, cfg.remove(path))
			}
		}
		if err != nil {
			_ = log.close() // err is the one to report
			return nil, 0, nil, err
		}
		cfg.Logger.Info("removed the files a snapshot covers", "symbol", symbol, "files", len(covers), "records", covered)
	}
	return m, covered, segs, nil
}

func segPaths(dir, symbol string, segs []uint64) []string {
	var paths []string
	for _, first := range segs {
		paths = append(paths, segPath(dir, symbol, first))
	}
	return paths
}

// replay applies one logged record on startup, as it was applied live, and
// hands its events to onReplay if set. A new order takes its client_id
// again without a check: the engine that logged it made it. A log written
// before D063 can hold the same name twice, and then the later order answers
// to it.
func (m *market) replay(rec logRecord, onReplay func(symbol string, evs []book.Event)) error {
	c := rec.cmd
	if r := c.Validate(); r != book.ReasonNone && !changesTrading(c.Kind) {
		return fmt.Errorf("logged command is invalid: %v", r) // the engine never logs one
	}
	var n *name
	if c.Kind == book.CommandNewOrder {
		// Only new orders consume IDs; a cancel may name any ID.
		if i := m.layout.symbol(c.OrderID); i != m.index {
			return fmt.Errorf("order %d was issued for another symbol: index %d, this log is %q at index %d", c.OrderID, i, m.symbol, m.index)
		}
		m.counter = max(m.counter, m.layout.counter(c.OrderID))
		if rec.clientID != "" {
			n = m.names.table.take(rec.account, rec.clientID, c)
		}
	}
	if _, err := m.apply(rec, n); onReplay != nil && (err == nil || len(m.out) > 0) {
		onReplay(m.symbol, slices.Clone(m.out))
	}
	return nil
}

// run is the market's event loop. It takes the next request, then up to
// maxBatch-1 more that are already queued, and processes the batch in
// arrival order. It returns once the queue is closed and drained. If it can
// pin itself to core it spins, polling for requests instead of blocking, and
// it gives the core back when it returns.
func (m *market) run(core *spin.Lease) {
	defer core.Release()
	defer m.shutdown()
	m.log.start()
	m.fed = m.newest()
	spinning := core.Pin()
	for {
		r, open := m.next(spinning)
		if !open {
			return
		}
		m.batch = append(m.batch[:0], r)
		open = m.drain()
		m.process(m.batch)
		m.countOpen()
		clear(m.batch) // drop references to finished requests
		if !open {
			return
		}
	}
}

// countOpen tells the other goroutines how many orders rest. Everybody can
// read that number, so it says nothing of the parked ones (D138).
func (m *market) countOpen() { m.openOrders.Store(int64(len(m.orders.open) - m.orders.parked)) }

// next waits for the next request. It reports open false when the queue is
// closed and empty. A spinning market polls for one instead of blocking.
func (m *market) next(spinning bool) (r request, open bool) {
	for spinning {
		select {
		case r, open = <-m.in:
			return r, open
		default:
		}
	}
	r, open = <-m.in
	return r, open
}

// drain appends requests that are already queued to m.batch without
// waiting, up to maxBatch, and reports whether the queue is still open.
func (m *market) drain() bool {
	for len(m.batch) < m.maxBatch {
		select {
		case r, ok := <-m.in:
			if !ok {
				return false
			}
			m.batch = append(m.batch, r)
		default:
			return true
		}
	}
	return true
}

// process handles one batch. The batch's commands are stamped and written to
// the log with one write before any of them is applied (write-ahead); then
// every request is handled in arrival order, so a query sees the book as the
// commands before it left it. A new order whose client_id another order of
// the account holds at that time is not logged (D063, D079), nor is any other
// while the symbol is halted (D093) or outside its limits (D094). Nor is an
// amend that asks for what its order has (D126). Once every
// reply is out, a full segment is sealed (D072); the snapshotter is told once
// the seal is durable.
//
// Only commands whose records are wholly in the log reach the book, and
// apply decides which of them do from the logged command alone, so the book
// always equals what replaying the log gives. After a failed or
// short write, the commands that did not reach the log, and every command
// after them, fail with ErrLogFailed and are never applied. A failed fsync
// leaves the batch in the file, so the batch is applied. When every batch
// is fsynced, the commands applied after a failed write or fsync get the
// error too, with their events: durability was promised and is unknown.
func (m *market) process(batch []request) {
	m.logBuf, m.recEnds = m.logBuf[:0], m.recEnds[:0]
	halted := m.halted.Load() // after the records so far
	for i := range batch {
		r := &batch[i]
		if r.kind != reqCommand {
			continue
		}
		r.cmd.Timestamp = m.clock()
		if r.cmd.Kind == book.CommandNewOrder {
			r.kind = m.admit(r.cmd, halted)
			if r.kind == reqCommand && r.cmd.StopPrice != 0 && m.stopsFull(r.account, batch[:i]) {
				r.kind = reqTooMany
			}
			// Also for one refused: a retry must find the order that was
			// placed before the halt or under other limits.
			if r.clientID != "" {
				var held bool
				if r.name, held = m.names.table.claim(r.account, r.clientID, r.cmd, r.kind == reqCommand); held {
					r.kind = reqRetry
					if !r.name.asks(m.layout, r.cmd) {
						r.kind = reqReused
					}
				}
			}
		}
		if r.cmd.Kind == book.CommandAmend {
			if r.kind = m.admit(r.cmd, halted); r.kind == reqCommand && m.asAsked(r, batch[:i]) {
				r.kind = reqAsAsked
			}
		}
		if r.kind != reqCommand {
			continue
		}
		if changesTrading(r.cmd.Kind) {
			halted = r.cmd.Kind == commandHalt
		}
		m.logBuf = appendRecord(m.logBuf, logRecord{r.cmd, r.account, r.clientID, r.amend})
		m.recEnds = append(m.recEnds, len(m.logBuf))
	}
	logged, unsynced := m.log.write(m.logBuf, m.recEnds)

	cmd := 0
	for i := range batch {
		r := &batch[i]
		var resp response
		switch r.kind {
		case reqCommand:
			cmd++
			if cmd > logged {
				resp.err = m.log.err()
				if r.name != nil && !m.log.unread { // surely not placed, so its client_id is free
					m.names.table.release(r.name)
				}
				break
			}
			was := m.halted.Load()
			resp.status, resp.err = m.apply(logRecord{r.cmd, r.account, r.clientID, r.amend}, r.name)
			if changesTrading(r.cmd.Kind) {
				resp.err = unsynced
				if now := m.halted.Load(); now != was {
					m.publish(Update{Symbol: m.symbol, Halted: now, Resumed: !now})
					m.wakeFollowers()
				}
				break
			}
			if resp.err == nil {
				resp.err = unsynced
			}
			if len(m.out) == 0 {
				break // a cancel or an amend that did not reach the book
			}
			resp.firstTrade, resp.trades = m.firstTrade, len(m.orders.sides)
			if m.firstTrade != 0 && m.traded != nil {
				close(m.traded)
				m.traded = nil
			}
			resp.events = m.out
			if r.sink == nil || len(m.subs) > 0 {
				// One copy, since m.out is overwritten by the next Apply,
				// shared read-only by the caller and every subscriber. A
				// sink uses the events before it returns.
				resp.events = slices.Clone(m.out)
			}
			m.publish(Update{Symbol: m.symbol, Events: resp.events, FirstTrade: resp.firstTrade})
			resp.events = resp.events[:m.orders.own]
		case reqAsAsked, reqHalted, reqBadPrice, reqBadStop, reqBadQty, reqTooMany:
			resp = m.notLogged(r)
		case reqRetry, reqReused:
			resp = m.retry(r)
		case reqRead:
			r.read()
		}
		if r.sink != nil {
			id := r.cmd.OrderID
			if resp.id != 0 {
				id = resp.id
			}
			r.sink.Reply(r.tag, Reply{Kind: r.cmd.Kind, OrderID: id, Events: resp.events, Trades: resp.trades, Status: resp.status, Err: resp.err})
			if n := len(m.touched); n == 0 || m.touched[n-1] != r.sink {
				m.touched = append(m.touched, r.sink)
			}
			continue
		}
		r.reply <- resp
	}
	for i, s := range m.touched {
		s.Flush()
		m.touched[i] = nil
	}
	m.touched = m.touched[:0]
	m.feedFollowers()
	m.log.rotate()
}

// retry answers r, a new order whose client_id the order of r.name holds,
// without logging it: with that order's status if r asks for the same, and
// an error otherwise. The status comes with the log's failure, if any, as the
// order may not last (D123).
func (m *market) retry(r *request) response {
	id := r.name.order
	st, found := m.orders.lookup(id)
	switch {
	case !found && m.log.err() != nil && m.layout.symbol(id) == m.index && r.name.open:
		// It came before r in the batch, and the write that failed left it out.
		return response{err: m.log.err()}
	case r.kind == reqReused:
		return response{id: id, err: fmt.Errorf("%w: order %d", ErrClientIDReused, id)}
	case !found: // finished, and no longer in the history
		return response{id: id, err: fmt.Errorf("%w: order %d", ErrOrderFinished, id)}
	}
	return response{id: id, status: st, err: m.log.err()}
}

// asAsked reports whether r, an amend, asks for what its order has, so that
// there is nothing to do and to log. An amend of the same order in before,
// the requests before r in the batch, can change that, and then apply finds
// out.
func (m *market) asAsked(r *request, before []request) bool {
	if _, todo, err := m.orders.amendable(r.cmd, r.account, r.amend); todo || err != nil {
		return false
	}
	for i := range before {
		if b := &before[i]; b.kind == reqCommand && b.cmd.Kind == book.CommandAmend && b.cmd.OrderID == r.cmd.OrderID {
			return false
		}
	}
	return true
}

// notLogged answers r, a new order that is refused, or an amend that is
// refused or asks for what its order has. An amend that was done or refused
// by the book before is no new one, and gets the answer it got. The status
// comes with the log's failure, if any, as for a retry (D123).
func (m *market) notLogged(r *request) response {
	if r.cmd.Kind == book.CommandAmend {
		st, todo, err := m.orders.amendable(r.cmd, r.account, r.amend)
		if !todo && err == nil {
			return response{status: st, err: m.log.err()}
		}
		if r.kind == reqAsAsked { // it finished within the batch
			return response{status: st, err: err}
		}
		if errors.Is(err, ErrWouldTrade) || errors.Is(err, ErrStopReached) || errors.Is(err, ErrAmendMismatch) {
			return response{err: cmp.Or(m.log.err(), err)}
		}
	}
	return response{err: m.refusal(r.kind)}
}

// depth returns up to n levels of each side, none if n is 0, with the last
// event and trade.
func (m *market) depth(n int) Depth {
	d := Depth{LastSeq: m.book.LastSeq(), LastTrade: m.tape.last, Halted: m.halted.Load()}
	if n > 0 {
		d.Bids, d.Asks = m.book.Depth(book.Buy, n, nil), m.book.Depth(book.Sell, n, nil)
	}
	return d
}

// apply applies one logged command to the book, the order statuses, the
// trades and the names; n is the name of a new order with a client_id. It
// leaves the events in m.out and returns the status of the order the command
// concerns. A cancel reaches the book only if its order rests and the
// record's account placed it or the operator asks; any other cancel changes
// nothing, leaves m.out empty and returns the error from
// orderTracker.cancelable (D061). So does an amend that is not to be done,
// with what orderTracker.amendable returns. One that the book refuses returns
// the error of its reason with its event. Commands are applied here both live
// and on replay, so replay makes the same decisions from the records and the
// book alone.
func (m *market) apply(rec logRecord, n *name) (OrderStatus, error) {
	c := rec.cmd
	m.out, m.firstTrade = m.out[:0], 0
	m.names.advance(c.Timestamp)
	switch c.Kind {
	case commandHalt, commandResume:
		m.halted.Store(c.Kind == commandHalt)
		return OrderStatus{}, nil
	case book.CommandNewOrder:
	case book.CommandAmend:
		if st, todo, err := m.orders.amendable(c, rec.account, rec.amend); !todo {
			return st, err
		}
	default:
		if st, err := m.orders.cancelable(c, rec.account); err != nil {
			return st, err
		}
	}
	m.out = m.book.Apply(c, m.out)
	st := m.orders.track(c, rec.account, rec.clientID, n, m.out)
	m.firstTrade = m.tape.record(m.out, m.orders.sides)
	if len(m.orders.ended) > 0 {
		m.names.end(m.orders.ended)
		clear(m.orders.ended)
		m.orders.ended = m.orders.ended[:0]
	}
	if c.Kind == book.CommandAmend && m.out[0].Kind == book.EventRejected {
		return st, m.orders.refusedAmend(st)
	}
	return st, nil
}

// shutdown runs when the loop ends: it ends every subscription, then has
// the log flushed and closed.
func (m *market) shutdown() {
	for _, s := range m.subs {
		m.end(s, ErrClosed)
	}
	m.subs = nil
	m.closeErr = m.log.close()
}
