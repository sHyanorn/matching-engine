package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sHyanorn/matching-engine/book"
)

// An account's own events are the fills of its orders, the ends of them, and
// the triggers of those that were parked. Each symbol numbers them for each
// account from 1, without gaps, and a Follower reads them from the trades and
// the finished orders that the symbol holds anyway, and from its last triggers
// (D130, D131, D138).

// Place is how far an account's events on one symbol go: how many there
// were, and the sum of their timestamps, modulo 2^64. After a crash or in a
// restored backup, events that were lost give their numbers to later ones.
// Those have later timestamps, so the sum tells a place in the lost history
// from one in this.
//
// Position is what the account has bought less what it has sold with these
// events (D157). A client that comes back with a place does not bring it.
type Place struct {
	N        uint64
	Sum      uint64
	Position int64
}

// next returns the place after one more event, which adds net to the
// position, and prev the place before it.
func (p Place) next(ts, net int64) Place {
	return Place{p.N + 1, p.Sum + uint64(ts), p.Position + net}
}

func (p Place) prev(ts, net int64) Place {
	return Place{p.N - 1, p.Sum - uint64(ts), p.Position - net}
}

func (p Place) same(q Place) bool { return p.N == q.N && p.Sum == q.Sum }

// takerNet is what a trade of qty adds to the position of the taker, whose
// order is on side. The maker's changes by the opposite. A trade of an account
// with itself adds nothing on either side.
func takerNet(side book.Side, qty book.Qty, self bool) int64 {
	switch {
	case self:
		return 0
	case side == book.Sell:
		return -int64(qty)
	}
	return int64(qty)
}

// AccountEvent is one event of an account: the fill of one of its orders,
// the trigger of its parked order Triggered, or the end of the order Order,
// canceled, rejected or filled.
type AccountEvent struct {
	Place     Place // with this event
	Timestamp int64
	Fill      Fill         // TradeID is 0 if this is no fill
	Triggered book.OrderID // 0 if this is no trigger
	Order     OrderStatus  // the zero OrderStatus if this is no end
}

// Fill is one side of a trade.
type Fill struct {
	TradeID uint64
	Order   book.OrderID
	Side    book.Side
	Price   book.Price
	Qty     book.Qty
	Filled  book.Qty // of the order, with this fill
	Maker   bool     // the order rested
}

// Why a Follower cannot tell what follows a place.
var (
	ErrEventsDropped = errors.New("engine: some of the account's events are no longer held")
	ErrUnknownPlace  = errors.New("engine: no such place in the account's events")
)

// maxFollowers is how many Followers an account has at most (D134). Each one
// that is not read holds copies of the account's events.
const maxFollowers = 16

// ErrTooManyStreams is returned by Follow for an account that has
// maxFollowers.
var ErrTooManyStreams = fmt.Errorf("engine: the account has %d streams already", maxFollowers)

// News is what a Follower tells at once about one symbol.
type News struct {
	Symbol string
	// Events follow each other by one. The slice is valid until the next
	// call of Next.
	Events []AccountEvent
	// Lost says why the events after the last one told are not to be had:
	// ErrEventsDropped, ErrUnknownPlace or, for a symbol the engine does not
	// serve, ErrUnknownSymbol. The next event is the one after Place.
	Lost  error
	Place Place
	// The symbol has been halted or resumed, after Events.
	Halted, Resumed bool
}

// Follower tells one account's events, on every symbol, in order within
// each. The feeder brings it the new ones. Those it lacks, as when its reader
// was away or is slow, it looks up in the trades and finished orders that the
// symbol holds, and loses them only once the symbol no longer does. So a slow
// reader costs a symbol no more than that. Next is for one goroutine at a
// time.
type Follower struct {
	e       *Engine
	account Account
	told    map[*market]told // absent before the account's first event there
	halted  map[*market]bool // as last told
	unknown []string         // symbols of after that the engine does not serve
	walk    walk
	taken   []liveEvent // from live, to be told now
	next    int         // of taken
	room    []AccountEvent

	mu   sync.Mutex
	due  map[*market]struct{} // to look up what follows the last event told, or whether it is halted
	live []liveEvent          // new ones; those of a symbol follow each other, but may begin after a gap if it is due
	wake chan struct{}        // holds a token if due or live may not be empty

	batch []liveEvent // the feeder's, for live

	guarded bool // its account's orders are canceled if it breaks (D132)
	end     sync.Mutex
	ended   bool
}

// told is how far a Follower has told the events on one symbol: the place of
// the last one, and up to which trade and finished order it has looked, which
// may be before what the feeder brings.
type told struct {
	place Place
	position
}

// position is a place among the trades, finished orders and triggers of a
// symbol: the ID of the trade after it and the numbers of the finished order and
// the trigger after it.
type position struct{ trade, end, trigger uint64 }

// liveEvent is an event that the feeder brings, without its place.
type liveEvent struct {
	m        *market
	position // of its trade, finished order or trigger; the other fields are 0
	AccountEvent
	net int64 // what it adds to the account's position
}

// maxLive is how many events the feeder leaves with a Follower at most. One
// that falls further behind looks them up.
const maxLive = 1024

// followPage is how many events Next returns at most.
const followPage = 64

// lookEntries is how many trades, finished orders and triggers a symbol looks
// at in one go. Tests change it.
var lookEntries = 4096

// Follow starts to follow a's events after the places given by symbol; a
// symbol without one is followed from the account's first event there. If
// after is nil it starts now, and Places tells where that is. With
// cancelOnBreak all open orders of the account are canceled if the Follower
// ends with Broke, or with the engine (D132); Follow then returns once that
// is on disk.
func (e *Engine) Follow(ctx context.Context, a Account, after map[string]Place, cancelOnBreak bool) (*Follower, error) {
	f := &Follower{
		e: e, account: a, room: make([]AccountEvent, 0, followPage), wake: make(chan struct{}, 1),
		told: map[*market]told{}, halted: map[*market]bool{}, due: map[*market]struct{}{},
	}
	if !e.followers.add(f) { // first, so that nothing after the places read here is missed
		return nil, ErrTooManyStreams
	}
	for symbol, p := range after {
		if m, ok := e.bySymbol[symbol]; ok {
			f.told[m] = told{place: p}
		} else {
			f.unknown = append(f.unknown, symbol)
		}
	}
	for _, m := range e.markets {
		if m.halted.Load() {
			f.halted[m] = true
		}
		if after != nil {
			f.lookUp(m)
			continue
		}
		now, err := read(ctx, e, m, func() told { return told{m.orders.place(a), m.newest()} })
		if err != nil {
			e.followers.remove(f)
			return nil, err
		}
		if now.place.N > 0 {
			f.told[m] = now
		}
	}
	if cancelOnBreak {
		if err := e.guard.add(a); err != nil {
			e.followers.remove(f)
			return nil, err
		}
		f.guarded = true
	}
	return f, nil
}

// Places returns the place of the last event told on each symbol, and the
// symbols last told to be halted. Call it before the first Next.
func (f *Follower) Places() (places map[string]Place, halted []string) {
	places = make(map[string]Place, len(f.told))
	for m, t := range f.told {
		places[m.symbol] = t.place
	}
	for m := range f.halted {
		halted = append(halted, m.symbol)
	}
	slices.Sort(halted)
	return places, halted
}

// Close ends f as its account asked: open orders stay. If the engine cannot
// put on disk that they do, it returns why, and f goes on.
func (f *Follower) Close() error {
	f.end.Lock()
	defer f.end.Unlock()
	if f.ended {
		return nil
	}
	if f.guarded {
		if err := f.e.guard.release(f.account); err != nil {
			return err
		}
	}
	f.ended = true
	f.e.followers.remove(f)
	return nil
}

// Broke ends f because its reader is gone, and returns once the open orders
// of its account are canceled, if they are to be.
func (f *Follower) Broke() {
	f.end.Lock()
	defer f.end.Unlock()
	if f.ended {
		return
	}
	f.ended = true
	f.e.followers.remove(f)
	if f.guarded {
		f.e.guard.broke(f.account)
	}
}

// lookUp has f look up what is new on each of ms. It never waits for a
// reader.
func (f *Follower) lookUp(ms ...*market) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range ms {
		f.due[m] = struct{}{}
	}
	f.signal()
}

// bring gives f new events. It never waits for a reader: one that has not
// taken the last maxLive looks them up instead.
func (f *Follower) bring(evs []liveEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live = append(f.live, evs...); len(f.live) > maxLive {
		for i := range f.live {
			f.due[f.live[i].m] = struct{}{}
		}
		f.live = nil
	}
	f.signal()
}

func (f *Follower) signal() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// work finds something for Next to do: a walk on a symbol that is due, before
// any event that came after the gap there, or live events.
func (f *Follower) work() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for m := range f.due {
		delete(f.due, m)
		f.walk = walk{m: m}
		return true
	}
	clear(f.taken) // for the garbage collector
	f.taken, f.live, f.next = f.live, f.taken[:0], 0
	return len(f.taken) > 0
}

// Next waits for the next news. Once ctx has ended, or the engine has
// closed, it returns that error, and f tells no more.
func (f *Follower) Next(ctx context.Context) (News, error) {
	if n := len(f.unknown); n > 0 {
		symbol := f.unknown[n-1]
		f.unknown = f.unknown[:n-1]
		return News{Symbol: symbol, Lost: ErrUnknownSymbol}, nil
	}
	for {
		var n News
		switch {
		case f.next < len(f.taken):
			n = f.tellLive()
		case f.walk.m != nil:
			var err error
			if n, err = f.goOn(ctx); err != nil {
				return News{}, err
			}
		case !f.work():
			select {
			case <-f.wake:
			case <-f.e.stopClock:
				return News{}, ErrClosed
			case <-ctx.Done():
				return News{}, ctx.Err()
			}
		}
		if len(n.Events) > 0 || n.Lost != nil || n.Halted || n.Resumed {
			return n, nil
		}
	}
}

// tellLive returns the next events of f.taken that are of one symbol, without
// those that a walk has told.
func (f *Follower) tellLive() News {
	m := f.taken[f.next].m
	t := f.told[m]
	evs := f.room[:0]
	for ; f.next < len(f.taken) && f.taken[f.next].m == m && len(evs) < cap(evs); f.next++ {
		ev := &f.taken[f.next]
		if (ev.trade == 0 || ev.trade >= t.trade) && (ev.end == 0 || ev.end >= t.end) && (ev.trigger == 0 || ev.trigger >= t.trigger) {
			t.place = t.place.next(ev.Timestamp, ev.net)
			evs = append(evs, ev.AccountEvent)
			evs[len(evs)-1].Place = t.place
		}
	}
	if len(evs) > 0 {
		f.told[m] = t
	}
	return News{Symbol: m.symbol, Events: evs}
}

// goOn goes on with the walk and returns what it found.
func (f *Follower) goOn(ctx context.Context) (News, error) {
	type look struct {
		walk   walk
		events []AccountEvent
		lost   error
		now    told // of the account's last event
		halted bool
	}
	w, a, from, room := f.walk, f.account, f.told[f.walk.m].place, f.room[:0]
	l, err := read(ctx, f.e, w.m, func() (l look) {
		l.now, l.halted, l.walk = told{w.m.orders.place(a), w.m.newest()}, w.m.halted.Load(), w
		l.events, l.lost = l.walk.look(a, from, room)
		return l
	})
	if err != nil {
		return News{}, err
	}
	m := w.m
	n := News{Symbol: m.symbol, Events: l.events}
	f.walk = l.walk
	if l.lost != nil {
		n.Lost, n.Place = l.lost, l.now.place
		f.walk = walk{}
	} else if len(l.events) > 0 {
		f.told[m] = told{place: l.events[len(l.events)-1].Place}
	}
	if f.walk.m != nil {
		return n, nil
	}
	f.told[m] = l.now // the walk has told everything up to it, or there is a gap up to it
	if l.now.place.N == 0 {
		delete(f.told, m)
	}
	if l.halted != f.halted[m] {
		n.Halted, n.Resumed = l.halted, !l.halted
		f.halted[m] = l.halted
		if !l.halted {
			delete(f.halted, m)
		}
	}
	return n, nil
}

// walk finds an account's events after a place in the trades, finished orders
// and triggers that m holds. It first goes back from the newest until it has
// passed as many of the account's as are new, and then forward. All stand by
// the Seq of their events, and a trade comes before the ends that it brought. A
// walk keeps its position between two looks, so that none holds the symbol up
// for long.
type walk struct {
	m       *market // nil once the walk is over
	started bool
	forward bool
	half    bool  // trade was between two orders of the account, and its first fill is told
	at      Place // of the account's event before the position
	position
}

// look goes on with w, for account a after place from. It appends to room,
// up to its capacity, the events it finds. It runs on the symbol's
// goroutine.
func (w *walk) look(a Account, from Place, room []AccountEvent) ([]AccountEvent, error) {
	t, tape := w.m.orders, &w.m.tape
	if !w.started {
		last := t.place(a)
		if from.same(last) {
			w.m = nil
			return nil, nil
		}
		if from.N >= last.N {
			return nil, ErrUnknownPlace
		}
		w.started, w.position, w.at = true, w.m.newest(), last
	}
	budget := lookEntries
	for gone := max(tape.gone, t.gone, t.triggers.gone); !w.forward; budget-- {
		if w.at.N == from.N {
			if !w.at.same(from) {
				return nil, ErrUnknownPlace
			}
			w.forward = true
			break
		}
		if budget == 0 {
			return nil, nil
		}
		tr, end, tg := tape.at(w.trade-1), t.endAt(w.end-1), t.triggers.at(w.trigger-1)
		trade, ended, triggered := seqs(tr, end, tg, 0)
		switch newest := max(trade, ended, triggered); {
		case newest <= gone:
			return nil, ErrEventsDropped
		case newest == ended:
			w.end--
			if t.ring[t.slot(w.end)].Account() == a {
				w.at = w.at.prev(end.ts, 0)
			}
		case newest == triggered:
			w.trigger--
			if tg.account == a {
				w.at = w.at.prev(tg.ts, 0)
			}
		default:
			w.trade--
			if tr.MakerAccount == a {
				w.at = w.at.prev(tr.Timestamp, -tr.takerNet())
			}
			if tr.TakerAccount == a {
				if w.at.N == from.N {
					w.half = true
				} else {
					w.at = w.at.prev(tr.Timestamp, tr.takerNet())
				}
			}
		}
	}
	if w.trade < tape.oldest() || w.end+uint64(len(t.ring)) <= t.finished || w.trigger < t.triggers.oldest() {
		// The position was dropped since the last look, but perhaps none of
		// the account's events with it.
		*w = walk{m: w.m}
		return nil, nil
	}
	tell := func(ts, net int64) *AccountEvent {
		w.at = w.at.next(ts, net)
		room = append(room, AccountEvent{Place: w.at, Timestamp: ts})
		return &room[len(room)-1]
	}
	for ; budget > 0 && len(room)+1 < cap(room); budget-- { // a trade can be two events
		tr, end, tg := tape.at(w.trade), t.endAt(w.end), t.triggers.at(w.trigger)
		trade, ended, triggered := seqs(tr, end, tg, math.MaxUint64)
		switch oldest := min(trade, ended, triggered); oldest {
		case math.MaxUint64: // all are read to their ends
			w.m = nil
			return room, nil
		case trade:
			w.trade++
			if tr.TakerAccount == a && !w.half {
				tell(tr.Timestamp, tr.takerNet()).Fill = tr.takerFill()
			}
			w.half = false
			if tr.MakerAccount == a {
				tell(tr.Timestamp, -tr.takerNet()).Fill = tr.makerFill()
			}
		case ended:
			w.end++
			if o := &t.ring[t.slot(w.end-1)]; o.Account() == a {
				tell(end.ts, 0).Order = *o
			}
		default:
			w.trigger++
			if tg.account == a {
				tell(tg.ts, 0).Triggered = tg.order
			}
		}
	}
	return room, nil
}

func (t *Trade) takerNet() int64 {
	return takerNet(t.TakerSide, t.Qty, t.TakerAccount == t.MakerAccount)
}

// seqs returns the Seq of each event, or none for one that is nil. Of these
// only a trade and the ends that it brought have the same.
func seqs(tr *Trade, end *ending, tg *trigger, none uint64) (trade, ended, triggered uint64) {
	trade, ended, triggered = none, none, none
	if tr != nil {
		trade = tr.Seq
	}
	if end != nil {
		ended = end.seq
	}
	if tg != nil {
		triggered = tg.seq
	}
	return trade, ended, triggered
}

func (t *Trade) takerFill() Fill {
	return Fill{TradeID: t.ID, Order: t.Taker, Side: t.TakerSide, Price: t.Price, Qty: t.Qty, Filled: t.TakerFilled}
}

func (t *Trade) makerFill() Fill {
	return Fill{TradeID: t.ID, Order: t.Maker, Side: t.TakerSide.Opposite(), Price: t.Price, Qty: t.Qty, Filled: t.MakerFilled, Maker: true}
}

// newest returns the position after everything.
func (m *market) newest() position {
	return position{m.tape.last + 1, m.orders.finished + 1, m.orders.triggers.last + 1}
}

// at returns the trade with ID id, or nil if it is not held.
func (t *tradeTape) at(id uint64) *Trade {
	if id > t.last || id < t.oldest() {
		return nil
	}
	n := len(t.ring)
	return &t.ring[(t.next+n-1-int(t.last-id))%n]
}

// trigger is the event that triggered a parked order.
type trigger struct {
	seq     uint64
	ts      int64
	order   book.OrderID
	account Account
}

// triggerRing holds the most recent triggers of a symbol, as many as finished
// orders at most, numbered from 1.
type triggerRing struct {
	ring  []trigger // oldest overwritten first once full
	next  int       // ring index the next one goes to once full
	last  uint64    // the number of the last one, 0 before the first
	gone  uint64    // the Seq of the newest one no longer held, 0 if none
	limit int
}

func (r *triggerRing) add(t trigger) {
	r.last++
	if len(r.ring) < r.limit {
		r.ring = append(grown(r.ring, r.limit), t)
		return
	}
	r.gone = r.ring[r.next].seq
	r.ring[r.next] = t
	r.next = (r.next + 1) % r.limit
}

// oldest returns the number of the oldest one held, or of the next one if none
// is.
func (r *triggerRing) oldest() uint64 { return r.last - uint64(len(r.ring)) + 1 }

// at returns the one with number n, or nil if it is not held.
func (r *triggerRing) at(n uint64) *trigger {
	if n > r.last || n < r.oldest() {
		return nil
	}
	return &r.ring[(r.next+len(r.ring)-1-int(r.last-n))%len(r.ring)]
}

// ending is the event that ended an order.
type ending struct {
	seq uint64
	ts  int64
}

// slot returns where in the ring the finished order with number n lies,
// which must be held. The last one has the number t.finished.
func (t *orderTracker) slot(n uint64) int {
	return (t.next + len(t.ring) - 1 - int(t.finished-n)) % len(t.ring)
}

// endAt returns how the finished order with number n ended, or nil if it is
// not held.
func (t *orderTracker) endAt(n uint64) *ending {
	if n > t.finished || n+uint64(len(t.ring)) <= t.finished {
		return nil
	}
	return &t.ends[t.slot(n)]
}

// place returns the place of a's last event.
func (t *orderTracker) place(a Account) Place {
	if l := t.accounts[a]; l != nil {
		return l.place
	}
	return Place{}
}

// followers are the Followers of an engine by account. The symbols look with
// every batch whether there are any, so a change replaces the map.
type followers struct {
	mu sync.Mutex
	by atomic.Pointer[map[Account][]*Follower] // nil while there are none
}

// add reports whether f's account had room for it.
func (fs *followers) add(f *Follower) (ok bool) {
	fs.change(f.account, func(list []*Follower) []*Follower {
		if ok = len(list) < maxFollowers; ok {
			list = append(slices.Clone(list), f)
		}
		return list
	})
	return ok
}

func (fs *followers) remove(f *Follower) {
	fs.change(f.account, func(list []*Follower) []*Follower {
		return slices.DeleteFunc(slices.Clone(list), func(g *Follower) bool { return g == f })
	})
}

func (fs *followers) change(a Account, to func([]*Follower) []*Follower) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	by := map[Account][]*Follower{}
	if now := fs.by.Load(); now != nil {
		by = maps.Clone(*now)
	}
	if by[a] = to(by[a]); len(by[a]) == 0 {
		delete(by, a)
	}
	if len(by) == 0 {
		fs.by.Store(nil)
		return
	}
	fs.by.Store(&by)
}

// feeder brings the followers what is new, for all of them at once, so that
// a symbol does the same little work however many there are. While there are
// some, a symbol copies its new trades, finished orders and triggers after each
// batch, and the feeder takes the copies from there.
type feeder struct {
	e    *Engine
	mu   sync.Mutex
	due  []*market     // whose copies are to be taken
	wake chan struct{} // holds a token once due is no longer empty
}

// maxFed is how many copies a symbol keeps for the feeder at most. The rest
// waits among its trades and finished orders. Tests change it.
var maxFed = 4096

// fed are copies of a symbol's new trades, finished orders and triggers.
type fed struct {
	from     position
	trades   []Trade
	ends     []endedOrder
	triggers []trigger
	order    []fedKind // which of the three the next one is among
	gap      bool      // some that came before are no longer held
	more     bool      // some that come after are not copied yet
}

type fedKind uint8

const (
	fedTrade fedKind = iota
	fedEnd
	fedTrigger
)

// reset empties c and keeps its room.
func (c *fed) reset() {
	*c = fed{trades: c.trades[:0], ends: c.ends[:0], triggers: c.triggers[:0], order: c.order[:0]}
}

// next returns the position after what c holds.
func (c *fed) next() position {
	return position{c.from.trade + uint64(len(c.trades)), c.from.end + uint64(len(c.ends)), c.from.trigger + uint64(len(c.triggers))}
}

type endedOrder struct {
	OrderStatus
	ts int64
}

// feedFollowers is called after each batch. What came before the first
// follower did is for nobody.
func (m *market) feedFollowers() {
	newest := m.newest()
	if m.followers.by.Load() == nil {
		m.fed = newest
	}
	if m.fed == newest {
		return
	}
	m.copies.Lock()
	c := &m.copies.fed
	first := len(c.order) == 0
	m.feed(c)
	m.copies.Unlock()
	if first {
		m.feeder.add(m)
	}
}

// feed adds to c what it has room for, and moves m.fed behind it.
func (m *market) feed(c *fed) {
	t, tape := m.orders, &m.tape
	if c.next() != m.fed {
		// It is empty, or there was no follower for a while. Then what it
		// holds is for nobody any more, and what comes now does not follow it.
		c.reset()
		c.from = m.fed
	}
	if m.fed.trade < tape.oldest() || m.fed.end+uint64(len(t.ring)) <= t.finished || m.fed.trigger < t.triggers.oldest() {
		// The feeder has not come for a long time. Whoever follows an account
		// that had events in the gap is told so when it looks them up.
		c.reset()
		c.gap = true
		m.fed = position{max(m.fed.trade, tape.oldest()), max(m.fed.end, t.finished-uint64(len(t.ring))+1), max(m.fed.trigger, t.triggers.oldest())}
		c.from = m.fed
	}
	for len(c.order) < maxFed {
		tr, end, tg := tape.at(m.fed.trade), t.endAt(m.fed.end), t.triggers.at(m.fed.trigger)
		trade, ended, triggered := seqs(tr, end, tg, math.MaxUint64)
		kind := fedTrigger
		switch oldest := min(trade, ended, triggered); oldest {
		case math.MaxUint64:
			c.more = false
			return
		case trade:
			kind = fedTrade
			c.trades = append(c.trades, *tr)
			m.fed.trade++
		case ended:
			kind = fedEnd
			c.ends = append(c.ends, endedOrder{t.ring[t.slot(m.fed.end)], end.ts})
			m.fed.end++
		default:
			c.triggers = append(c.triggers, *tg)
			m.fed.trigger++
		}
		c.order = append(c.order, kind)
	}
	c.more = m.fed != m.newest()
}

func (d *feeder) add(m *market) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.due = append(d.due, m); len(d.due) == 1 {
		d.wake <- struct{}{}
	}
}

// run brings what is new until the engine closes.
func (d *feeder) run() {
	var due []*market
	var c fed
	for {
		select {
		case <-d.wake:
		case <-d.e.stopClock:
			return
		}
		d.mu.Lock()
		due, d.due = d.due, due[:0]
		d.mu.Unlock()
		for _, m := range due {
			c.reset()
			m.copies.Lock()
			c, m.copies.fed = m.copies.fed, c
			m.copies.Unlock()
			d.bring(m, &c)
			if c.more {
				// A request, whatever it is, has the symbol copy the rest.
				if _, err := read(context.Background(), d.e, m, func() struct{} { return struct{}{} }); err != nil {
					return // the engine closes
				}
			}
		}
		clear(due)
	}
}

// bring gives each follower those events in c that are its account's.
func (d *feeder) bring(m *market, c *fed) {
	now := d.e.followers.by.Load()
	if now == nil {
		return
	}
	if c.gap {
		m.wakeFollowers()
	}
	var got []*Follower
	give := func(a Account, ev liveEvent) {
		for _, f := range (*now)[a] {
			if len(f.batch) == 0 {
				got = append(got, f)
			}
			f.batch = append(f.batch, ev)
		}
	}
	at := c.from
	for _, kind := range c.order {
		switch kind {
		case fedTrade:
			tr := &c.trades[at.trade-c.from.trade]
			ev := liveEvent{m: m, position: position{trade: at.trade}, AccountEvent: AccountEvent{Timestamp: tr.Timestamp}}
			ev.Fill, ev.net = tr.takerFill(), tr.takerNet()
			give(tr.TakerAccount, ev)
			ev.Fill, ev.net = tr.makerFill(), -tr.takerNet()
			give(tr.MakerAccount, ev)
			at.trade++
		case fedEnd:
			o := &c.ends[at.end-c.from.end]
			give(o.Account(), liveEvent{m: m, position: position{end: at.end}, AccountEvent: AccountEvent{Timestamp: o.ts, Order: o.OrderStatus}})
			at.end++
		case fedTrigger:
			tg := &c.triggers[at.trigger-c.from.trigger]
			give(tg.account, liveEvent{m: m, position: position{trigger: at.trigger}, AccountEvent: AccountEvent{Timestamp: tg.ts, Triggered: tg.order}})
			at.trigger++
		}
	}
	for _, f := range got {
		f.bring(f.batch)
		clear(f.batch)
		f.batch = f.batch[:0]
	}
}

// wakeFollowers has every follower look at m, for a halt, its end or a gap.
func (m *market) wakeFollowers() {
	if by := m.followers.by.Load(); by != nil {
		for _, list := range *by {
			for _, f := range list {
				f.lookUp(m)
			}
		}
	}
}

// ownState is what the last section of a snapshot, from version 4 on, holds
// for the accounts' events.
type ownState struct {
	gone   uint64 // the Seq of the newest event that is no longer held
	places map[Account]Place
	ends   []ending      // of the finished orders, oldest first
	filled [][2]book.Qty // of each trade, oldest first: TakerFilled and MakerFilled
	// triggers are the most recent ones, oldest first. A snapshot has them from
	// version 5 on.
	triggers []trigger
}

// appendOwn appends the section to dst.
func (m *market) appendOwn(dst []byte) []byte {
	le := binary.LittleEndian
	t := m.orders
	dst = le.AppendUint64(dst, max(t.gone, m.tape.gone, t.triggers.gone))
	accounts := slices.DeleteFunc(slices.Sorted(maps.Keys(t.accounts)), func(a Account) bool { return t.place(a).N == 0 })
	dst = le.AppendUint32(dst, uint32(len(accounts)))
	for _, a := range accounts {
		dst = le.AppendUint32(dst, uint32(a))
		dst = le.AppendUint64(dst, t.place(a).N)
		dst = le.AppendUint64(dst, t.place(a).Sum)
		dst = le.AppendUint64(dst, uint64(t.place(a).Position))
	}
	for i := range t.ends {
		e := t.ends[(t.next+i)%len(t.ends)]
		dst = le.AppendUint64(dst, e.seq)
		dst = le.AppendUint64(dst, uint64(e.ts))
	}
	for i := range m.tape.ring {
		tr := &m.tape.ring[(m.tape.next+i)%len(m.tape.ring)]
		dst = le.AppendUint64(dst, uint64(tr.TakerFilled))
		dst = le.AppendUint64(dst, uint64(tr.MakerFilled))
	}
	dst = le.AppendUint32(dst, uint32(len(t.triggers.ring)))
	for n := t.triggers.oldest(); n <= t.triggers.last; n++ {
		tg := t.triggers.at(n)
		dst = le.AppendUint64(dst, tg.seq)
		dst = le.AppendUint64(dst, uint64(tg.ts))
		dst = le.AppendUint64(dst, uint64(tg.order))
		dst = le.AppendUint32(dst, uint32(tg.account))
	}
	return dst
}

// readOwn reads the section of a snapshot of a version with so many finished
// orders and trades, whose last event has the Seq lastSeq.
func readOwn(r *snapReader, version uint16, finished, trades int, lastSeq uint64) (o ownState, err error) {
	if o.gone = r.u64(); o.gone > lastSeq {
		return o, fmt.Errorf("events up to Seq %d are gone, and the last is %d", o.gone, lastSeq)
	}
	n, err := r.count(4 + 3*8)
	if err != nil {
		return o, fmt.Errorf("accounts: %w", err)
	}
	o.places = make(map[Account]Place, n)
	for range n {
		a := Account(r.u32())
		if o.places[a] = (Place{r.u64(), r.u64(), int64(r.u64())}); o.places[a].N == 0 {
			return o, fmt.Errorf("account %d has no events", a)
		}
	}
	if len(o.places) != n {
		return o, fmt.Errorf("%d accounts with events, %d of them different", n, len(o.places))
	}
	if len(r.b) < 16*(finished+trades) {
		return o, fmt.Errorf("the ends of %d orders and the fills of %d trades in %d bytes", finished, trades, len(r.b))
	}
	o.ends, o.filled = make([]ending, finished), make([][2]book.Qty, trades)
	seq := uint64(0)
	for i := range o.ends {
		o.ends[i] = ending{r.u64(), int64(r.u64())}
		if e := o.ends[i]; e.seq < seq || e.seq > lastSeq {
			return o, fmt.Errorf("an order ended at Seq %d, after one at %d, and the last event is %d", e.seq, seq, lastSeq)
		}
		seq = o.ends[i].seq
	}
	for i := range o.filled {
		o.filled[i] = [2]book.Qty{book.Qty(r.u64()), book.Qty(r.u64())}
	}
	if version < 5 {
		return o, nil
	}
	if n, err = r.count(3*8 + 4); err != nil {
		return o, fmt.Errorf("triggers: %w", err)
	}
	o.triggers = make([]trigger, n)
	seq = 0
	for i := range o.triggers {
		o.triggers[i] = trigger{r.u64(), int64(r.u64()), book.OrderID(r.u64()), Account(r.u32())}
		if tg := o.triggers[i]; tg.seq <= seq || tg.seq > lastSeq {
			return o, fmt.Errorf("order %d was triggered at Seq %d, after one at %d, and the last event is %d", tg.order, tg.seq, seq, lastSeq)
		}
		seq = o.triggers[i].seq
	}
	return o, nil
}

// restoreOwn gives m, whose finished orders are restored, the state o, and
// trades, those of the snapshot, their fills. Of both m may keep only the
// newest.
func (m *market) restoreOwn(o ownState, trades []Trade) {
	t := m.orders
	for a, p := range o.places {
		t.list(a).place = p
	}
	t.finished, t.gone = uint64(len(t.ring)), o.gone
	cut := len(o.ends) - len(t.ring)
	if cut > 0 {
		t.gone = max(t.gone, o.ends[cut-1].seq)
	}
	t.ends = make([]ending, len(t.ring), cap(t.ring))
	for i, e := range o.ends[cut:] {
		t.ends[(t.next+i)%len(t.ends)] = e
	}
	for i, f := range o.filled {
		trades[i].TakerFilled, trades[i].MakerFilled = f[0], f[1]
	}
	if cut := len(trades) - m.tape.limit; cut > 0 {
		m.tape.gone = trades[cut-1].Seq
	}
	for _, tg := range o.triggers {
		t.triggers.add(tg)
	}
}
