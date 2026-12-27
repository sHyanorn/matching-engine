package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sHyanorn/matching-engine/book"
)

// An account's own events are the fills of its orders and the ends of them.
// Each symbol numbers them for each account from 1, without gaps, and a
// Follower reads them from the trades and the finished orders that the
// symbol holds anyway (D130, D131).

// Place is how far an account's events on one symbol go: how many there
// were, and the sum of their timestamps, modulo 2^64. After a crash or in a
// restored backup, events that were lost give their numbers to later ones.
// Those have later timestamps, so the sum tells a place in the lost history
// from one in this.
type Place struct {
	N   uint64
	Sum uint64
}

func (p Place) next(ts int64) Place { return Place{p.N + 1, p.Sum + uint64(ts)} }
func (p Place) prev(ts int64) Place { return Place{p.N - 1, p.Sum - uint64(ts)} }

// AccountEvent is one event of an account: the fill of one of its orders,
// or the end of the order Order, canceled, rejected or filled.
type AccountEvent struct {
	Place     Place // with this event
	Timestamp int64
	Fill      Fill        // TradeID is 0 if this is no fill
	Order     OrderStatus // the zero OrderStatus for a fill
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
// each. It holds none of them: the symbols do, and it asks a symbol that has
// new ones. One that is read slowly therefore costs a symbol nothing, and
// loses events once the symbol no longer holds them. Next is for one
// goroutine at a time.
type Follower struct {
	e       *Engine
	account Account
	places  map[*market]Place // of the last event told; absent before the first
	halted  map[*market]bool  // as last told
	unknown []string          // symbols of after that the engine does not serve
	walk    walk
	room    []AccountEvent

	mu   sync.Mutex
	due  map[*market]struct{} // that may have something new
	wake chan struct{}        // holds a token once due is no longer empty

	guarded bool // its account's orders are canceled if it breaks (D132)
	end     sync.Mutex
	ended   bool
}

// followPage is how many events Next returns at most.
const followPage = 64

// lookEntries is how many trades and finished orders a symbol looks at in one
// go. Tests change it.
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
		places: map[*market]Place{}, halted: map[*market]bool{}, due: map[*market]struct{}{},
	}
	e.followers.add(f) // first, so that nothing after the places read here is missed
	for symbol, p := range after {
		if m, ok := e.bySymbol[symbol]; ok {
			f.places[m] = p
		} else {
			f.unknown = append(f.unknown, symbol)
		}
	}
	for _, m := range e.markets {
		if m.halted.Load() {
			f.halted[m] = true
		}
		if after != nil {
			f.notify(m)
			continue
		}
		p, err := read(ctx, e, m, func() Place { return m.orders.place(a) })
		if err != nil {
			e.followers.remove(f)
			return nil, err
		}
		if p.N > 0 {
			f.places[m] = p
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
	places = make(map[string]Place, len(f.places))
	for m, p := range f.places {
		places[m.symbol] = p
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

// notify has the next call of Next look at m. It never waits for a reader.
func (f *Follower) notify(m *market) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.due) == 0 {
		select {
		case f.wake <- struct{}{}:
		default:
		}
	}
	f.due[m] = struct{}{}
}

// pick returns a symbol that may have something new, or nil.
func (f *Follower) pick() *market {
	f.mu.Lock()
	defer f.mu.Unlock()
	for m := range f.due {
		delete(f.due, m)
		return m
	}
	return nil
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
		if f.walk.m == nil {
			if f.walk = (walk{m: f.pick()}); f.walk.m == nil {
				select {
				case <-f.wake:
				case <-f.e.stopClock:
					return News{}, ErrClosed
				case <-ctx.Done():
					return News{}, ctx.Err()
				}
				continue
			}
		}
		type look struct {
			walk   walk
			events []AccountEvent
			lost   error
			last   Place
			halted bool
		}
		w, a, from, room := f.walk, f.account, f.places[f.walk.m], f.room[:0]
		l, err := read(ctx, f.e, w.m, func() (l look) {
			l.last, l.halted, l.walk = w.m.orders.place(a), w.m.halted.Load(), w
			l.events, l.lost = l.walk.look(a, from, room)
			return l
		})
		if err != nil {
			return News{}, err
		}
		m := w.m
		n := News{Symbol: m.symbol, Events: l.events}
		f.walk = l.walk
		switch {
		case l.lost != nil:
			n.Lost, n.Place = l.lost, l.last
			f.places[m] = l.last
			f.walk = walk{}
		case len(l.events) > 0:
			f.places[m] = l.events[len(l.events)-1].Place
		}
		if f.walk.m == nil && l.halted != f.halted[m] {
			n.Halted, n.Resumed = l.halted, !l.halted
			f.halted[m] = l.halted
			if !l.halted {
				delete(f.halted, m)
			}
		}
		if len(n.Events) > 0 || n.Lost != nil || n.Halted || n.Resumed {
			return n, nil
		}
	}
}

// walk finds an account's events after a place in the trades and finished
// orders that m holds. It first goes back from the newest until it has
// passed as many of the account's as are new, and then forward. Trades and
// finished orders stand by the Seq of their events, and a trade comes before
// the ends that it brought. A walk keeps its position between two looks, so
// that none holds the symbol up for long.
type walk struct {
	m       *market // nil once the walk is over
	started bool
	forward bool
	half    bool   // trade was between two orders of the account, and its first fill is told
	trade   uint64 // the ID of the trade after the position
	end     uint64 // the number of the finished order after it
	at      Place  // of the account's event before it
}

// look goes on with w, for account a after place from. It appends to room,
// up to its capacity, the events it finds. It runs on the symbol's
// goroutine.
func (w *walk) look(a Account, from Place, room []AccountEvent) ([]AccountEvent, error) {
	t, tape := w.m.orders, &w.m.tape
	if !w.started {
		last := t.place(a)
		if from == last {
			w.m = nil
			return nil, nil
		}
		if from.N >= last.N {
			return nil, ErrUnknownPlace
		}
		w.started, w.trade, w.end, w.at = true, tape.last+1, t.finished+1, last
	}
	budget := lookEntries
	for gone := max(tape.gone, t.gone); !w.forward; budget-- {
		if w.at.N == from.N {
			if w.at != from {
				return nil, ErrUnknownPlace
			}
			w.forward = true
			break
		}
		if budget == 0 {
			return nil, nil
		}
		tr, end := tape.at(w.trade-1), t.endAt(w.end-1)
		switch {
		case end != nil && end.seq > gone && (tr == nil || end.seq >= tr.Seq):
			w.end--
			if t.ring[t.slot(w.end)].Account == a {
				w.at = w.at.prev(end.ts)
			}
		case tr != nil && tr.Seq > gone:
			w.trade--
			if tr.MakerAccount == a {
				w.at = w.at.prev(tr.Timestamp)
			}
			if tr.TakerAccount == a {
				if w.at.N == from.N {
					w.half = true
				} else {
					w.at = w.at.prev(tr.Timestamp)
				}
			}
		default:
			return nil, ErrEventsDropped
		}
	}
	if w.trade < tape.oldest() || w.end+uint64(len(t.ring)) <= t.finished {
		// The position was dropped since the last look, but perhaps none of
		// the account's events with it.
		*w = walk{m: w.m}
		return nil, nil
	}
	tell := func(ts int64) *AccountEvent {
		w.at = w.at.next(ts)
		room = append(room, AccountEvent{Place: w.at, Timestamp: ts})
		return &room[len(room)-1]
	}
	for ; budget > 0 && len(room)+1 < cap(room); budget-- { // a trade can be two events
		tr, end := tape.at(w.trade), t.endAt(w.end)
		switch {
		case tr != nil && (end == nil || tr.Seq <= end.seq):
			w.trade++
			if tr.TakerAccount == a && !w.half {
				tell(tr.Timestamp).Fill = Fill{TradeID: tr.ID, Order: tr.Taker, Side: tr.TakerSide, Price: tr.Price, Qty: tr.Qty, Filled: tr.TakerFilled}
			}
			w.half = false
			if tr.MakerAccount == a {
				tell(tr.Timestamp).Fill = Fill{TradeID: tr.ID, Order: tr.Maker, Side: tr.TakerSide.Opposite(), Price: tr.Price, Qty: tr.Qty, Filled: tr.MakerFilled, Maker: true}
			}
		case end != nil:
			w.end++
			if o := &t.ring[t.slot(w.end-1)]; o.Account == a {
				tell(end.ts).Order = *o
			}
		default: // both are read to their ends
			w.m = nil
			return room, nil
		}
	}
	return room, nil
}

// at returns the trade with ID id, or nil if it is not held.
func (t *tradeTape) at(id uint64) *Trade {
	if id > t.last || id < t.oldest() {
		return nil
	}
	n := len(t.ring)
	return &t.ring[(t.next+n-1-int(t.last-id))%n]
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

// followers are the Followers of an engine by account. The symbols read them
// with every command that makes an event, so a change replaces the map.
type followers struct {
	mu sync.Mutex
	by atomic.Pointer[map[Account][]*Follower] // nil while there are none
}

func (fs *followers) add(f *Follower) {
	fs.change(f.account, func(list []*Follower) []*Follower { return append(slices.Clone(list), f) })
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

// tellFollowers wakes the followers of each account that the command just
// applied gave an event: the makers of its trades, and the owner of the
// order it concerns, whose status is st.
func (m *market) tellFollowers(st OrderStatus) {
	by := m.followers.by.Load()
	if by == nil {
		return
	}
	if m.firstTrade != 0 || st.Finished() {
		for _, f := range (*by)[st.Account] {
			f.notify(m)
		}
	}
	for i := range m.orders.makers {
		for _, f := range (*by)[m.orders.makers[i].account] {
			f.notify(m)
		}
	}
}

// tellAllFollowers wakes every follower, for a halt or its end.
func (m *market) tellAllFollowers() {
	if by := m.followers.by.Load(); by != nil {
		for _, list := range *by {
			for _, f := range list {
				f.notify(m)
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
}

// appendOwn appends the section to dst.
func (m *market) appendOwn(dst []byte) []byte {
	le := binary.LittleEndian
	t := m.orders
	dst = le.AppendUint64(dst, max(t.gone, m.tape.gone))
	accounts := slices.DeleteFunc(slices.Sorted(maps.Keys(t.accounts)), func(a Account) bool { return t.place(a).N == 0 })
	dst = le.AppendUint32(dst, uint32(len(accounts)))
	for _, a := range accounts {
		dst = le.AppendUint32(dst, uint32(a))
		dst = le.AppendUint64(dst, t.place(a).N)
		dst = le.AppendUint64(dst, t.place(a).Sum)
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
	return dst
}

// readOwn reads the section of a snapshot with so many finished orders and
// trades, whose last event has the Seq lastSeq.
func readOwn(r *snapReader, finished, trades int, lastSeq uint64) (o ownState, err error) {
	if o.gone = r.u64(); o.gone > lastSeq {
		return o, fmt.Errorf("events up to Seq %d are gone, and the last is %d", o.gone, lastSeq)
	}
	n, err := r.count(4 + 2*8)
	if err != nil {
		return o, fmt.Errorf("accounts: %w", err)
	}
	o.places = make(map[Account]Place, n)
	for range n {
		a := Account(r.u32())
		if o.places[a] = (Place{r.u64(), r.u64()}); o.places[a].N == 0 {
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
}
