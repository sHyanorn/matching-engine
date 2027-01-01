package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// ownModel makes each account's events on one symbol out of what the
// commands were answered, without the trades and the finished orders that
// the engine reads them from.
type ownModel struct {
	resting map[book.OrderID]*OrderStatus
	events  map[Account][]AccountEvent
	seqs    map[Account][]uint64 // of the book's events they come from
	trades  uint64
}

func newOwnModel() *ownModel {
	return &ownModel{resting: map[book.OrderID]*OrderStatus{}, events: map[Account][]AccountEvent{}, seqs: map[Account][]uint64{}}
}

// clone returns a copy that goes its own way.
func (o *ownModel) clone() *ownModel {
	c := newOwnModel()
	c.trades = o.trades
	for id, st := range o.resting {
		r := *st
		c.resting[id] = &r
	}
	for a := range o.events {
		c.events[a], c.seqs[a] = slices.Clone(o.events[a]), slices.Clone(o.seqs[a])
	}
	return c
}

// now returns the place of a's last event.
func (o *ownModel) now(a Account) Place {
	if n := len(o.events[a]); n > 0 {
		return o.events[a][n-1].Place
	}
	return Place{}
}

// add takes the events of one command and the status it left its order in.
func (o *ownModel) add(evs []book.Event, st OrderStatus) {
	tell := func(a Account, e book.Event, ev AccountEvent, bought book.Qty) {
		last := o.now(a)
		ev.Timestamp = e.Timestamp
		ev.Place = Place{last.N + 1, last.Sum + uint64(e.Timestamp), last.Position + int64(bought)}
		o.events[a], o.seqs[a] = append(o.events[a], ev), append(o.seqs[a], e.Seq)
	}
	filled := book.Qty(0)
	if r := o.resting[st.ID]; r != nil { // an amend of it can trade, or have no event
		filled = r.Filled
		if len(evs) == 0 {
			r.Amends, r.AmendRefused = st.Amends, st.AmendRefused
		}
	}
	for _, e := range evs {
		switch e.Kind {
		case book.EventTrade:
			o.trades++
			filled += e.Qty
			m := o.resting[e.MakerID]
			bought := map[book.Side]book.Qty{book.Buy: e.Qty, book.Sell: -e.Qty}
			if m.Account == st.Account {
				bought = nil
			}
			tell(st.Account, e, AccountEvent{Fill: Fill{o.trades, e.OrderID, e.Side, e.Price, e.Qty, filled, false}}, bought[e.Side])
			m.Filled += e.Qty
			m.Remaining -= e.Qty
			tell(m.Account, e, AccountEvent{Fill: Fill{o.trades, e.MakerID, m.Side, e.Price, e.Qty, m.Filled, true}}, bought[m.Side])
			if m.Remaining == 0 {
				m.State = StateFilled
				tell(m.Account, e, AccountEvent{Order: *m}, 0)
				delete(o.resting, e.MakerID)
			}
		case book.EventRested:
			o.resting[e.OrderID] = &st
		case book.EventAmended:
			r := *o.resting[e.OrderID]
			r.Price, r.Qty, r.Remaining = e.Price, e.Qty, e.Remaining()
			r.Amends, r.AmendRefused = r.Amends+1, false
			o.resting[e.OrderID] = &r
		case book.EventDequeued:
			delete(o.resting, e.OrderID)
		case book.EventCanceled, book.EventRejected:
			if st.State == StateOpen { // an amend was refused, and its order stays
				r := *o.resting[e.OrderID]
				r.Amends, r.AmendRefused = r.Amends+1, true
				o.resting[e.OrderID] = &r
				continue
			}
			tell(st.Account, e, AccountEvent{Order: st}, 0)
			delete(o.resting, e.OrderID)
		case book.EventAccepted:
		}
	}
	if len(evs) > 0 && st.State == StateFilled {
		tell(st.Account, evs[len(evs)-1], AccountEvent{Order: st}, 0)
	}
}

// TestWalk follows accounts from random places through a random stream of
// orders that also trade with those of their own account, in looks at a few
// entries each with commands between them. A symbol that holds little loses
// events, and snapshots under other limits lose more. Whoever comes back gets
// the events after their place, each once and in order, or is told that some
// are no longer held, and only if that is so.
func TestWalk(t *testing.T) {
	defer func(n int) { lookEntries = n }(lookEntries)
	lookEntries = 7
	whole, dropped := 0, 0
	for seed := range uint64(30) {
		r := rand.New(rand.NewPCG(seed, 0xf0))
		m, model := testMarket(20+int(seed)*30), newOwnModel()
		m.tape.limit = 20 + r.IntN(1000) // so that trades are dropped first, or finished orders
		recs := marketStream(seed, 6_000)
		next := 0
		run := func(n int) {
			for ; n > 0 && next < len(recs); n, next = n-1, next+1 {
				if got, applied := step(m, recs[next]); applied {
					model.add(got.events, got.status)
				}
			}
		}
		for next < len(recs) {
			run(r.IntN(100))
			if r.IntN(10) == 0 {
				snap, trades := snapshotOf(t, m, 1), m.tape.limit
				m = testMarket(20 + r.IntN(1000))
				m.tape.limit = trades
				if _, err := m.restore(snap); err != nil {
					t.Fatal(err)
				}
			}
			a := Account(1 + r.IntN(4)) // the last has no orders
			from := Place{}
			if all := model.events[a]; len(all) > 0 {
				if back := r.IntN(min(len(all), 1<<r.IntN(12)) + 1); back < len(all) {
					from = all[len(all)-1-back].Place
				}
			}
			start := from
			w := walk{m: m}
			var got []AccountEvent
			var err error
			for w.m != nil && err == nil {
				var evs []AccountEvent
				if evs, err = w.look(a, from, make([]AccountEvent, 0, 5)); len(evs) > 0 {
					from = evs[len(evs)-1].Place
				}
				got = append(got, evs...)
				if err == nil && w.m != nil {
					run(r.IntN(3))
					if r.IntN(30) == 0 {
						run(40) // the place of the walk can be gone after that
					}
				}
			}
			want := model.events[a][start.N:]
			switch {
			case err == nil:
				whole++
				if !slices.Equal(got, want) {
					t.Fatalf("seed %d, account %d from %+v: %s", seed, a, start, firstDifference(got, want))
				}
				if p := m.orders.place(a); p != from {
					t.Fatalf("seed %d, account %d: all told up to %+v, the last is %+v", seed, a, from, p)
				}
			case errors.Is(err, ErrEventsDropped):
				dropped++
				if !slices.Equal(got, want[:len(got)]) {
					t.Fatalf("seed %d, account %d from %+v, before the gap: %s", seed, a, start, firstDifference(got, want))
				}
				if gone := max(m.orders.gone, m.tape.gone); model.seqs[a][from.N] > gone {
					t.Fatalf("seed %d, account %d: the event after %+v at Seq %d was called dropped; those up to Seq %d are", seed, a, from, model.seqs[a][from.N], gone)
				}
			default:
				t.Fatalf("seed %d, account %d from %+v: %v", seed, a, start, err)
			}
		}
	}
	if whole < 500 || dropped < 100 {
		t.Fatalf("%d walks got everything and %d met a gap, want many of both", whole, dropped)
	}
}

func firstDifference(got, want []AccountEvent) string {
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			return fmt.Sprintf("event %d is\n%+v, want\n%+v", i, got[i], want[i])
		}
	}
	return fmt.Sprintf("%d events, want %d", len(got), len(want))
}

// follow returns a Follower that breaks when the test ends.
func follow(t *testing.T, e *Engine, a Account, after map[string]Place, cancel bool) *Follower {
	t.Helper()
	f, err := e.Follow(t.Context(), a, after, cancel)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// next returns f's next news, and fails t if none comes soon.
func next(t *testing.T, f *Follower) News {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	n, err := f.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// nothing fails t if f has news.
func nothing(t *testing.T, f *Follower) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if n, err := f.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("news %+v, %v; want none", n, err)
	}
}

// TestFollowAcrossRestarts: random traffic on two symbols, with a restart
// from snapshots after each part. Two followers of each account read while
// it runs, or some time later, and come back after each restart with the
// places they had. In the end each has every event of its account once.
func TestFollowAcrossRestarts(t *testing.T) {
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SegmentSize: 8 << 10, AllowSelfTrade: true}
	gens := []*traffic{newTraffic("A", 0, layout16, 1), newTraffic("B", 1, layout16, 2)}
	models := []*ownModel{newOwnModel(), newOwnModel()}
	type reader struct {
		account Account
		places  map[string]Place
		got     map[string][]AccountEvent
	}
	var readers []*reader
	for i := range 6 {
		readers = append(readers, &reader{Account(1 + i%3), map[string]Place{}, map[string][]AccountEvent{}})
	}
	for part := range 5 {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var followers []*Follower
		for _, r := range readers {
			followers = append(followers, follow(t, e, r.account, r.places, false))
		}
		read := func(i int) {
			r := readers[i]
			for done := false; !done; {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				n, err := followers[i].Next(ctx)
				cancel()
				if done = errors.Is(err, context.DeadlineExceeded); done {
					break
				}
				if err != nil || n.Lost != nil {
					t.Fatalf("part %d, account %d: %+v, %v", part, r.account, n, err)
				}
				r.got[n.Symbol] = append(r.got[n.Symbol], n.Events...)
				r.places[n.Symbol] = n.Events[len(n.Events)-1].Place
			}
		}
		for range 5 {
			for i, g := range gens {
				results, err := g.send(e, 400)
				if err != nil {
					t.Fatal(err)
				}
				for _, res := range results {
					models[i].add(res.Events, res.Status)
				}
			}
			for i := range 3 { // the others only read after the last part
				read(i)
			}
		}
		if part == 4 {
			for i := range readers {
				read(i)
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
	for _, r := range readers {
		for i, s := range cfg.Symbols {
			if want := models[i].events[r.account]; !slices.Equal(r.got[s], want) || len(want) < 1000 {
				t.Errorf("account %d on %s: %s", r.account, s, firstDifference(r.got[s], want))
			}
		}
	}
}

// TestPositions adds up the trades of random histories beside the engine: two
// symbols that hold few trades and finished orders, and three accounts that
// trade with themselves too. After each part of a history the engine starts
// again, from its log and snapshots or from an earlier copy of its directory.
// Then the position of every account on both symbols is what the trades make.
// So say a stream that begins now, one that comes back with an old place at
// every event on its way, and the news that this place is gone.
func TestPositions(t *testing.T) {
	type world struct {
		dir    string
		gens   []*traffic
		models []*ownModel
	}
	copied := func(w world, dir string, seed uint64) world {
		c := world{dir: dir}
		for i := range w.gens {
			g := w.gens[i].clone()
			g.src = rand.NewPCG(seed, uint64(i)) // not what the first history went on with
			g.r = rand.New(g.src)
			c.gens, c.models = append(c.gens, g), append(c.models, w.models[i].clone())
		}
		return c
	}
	symbols := []string{"A", "B"}
	told, gone, unknown := 0, 0, 0
	for seed := range uint64(20) {
		r := rand.New(rand.NewPCG(seed, 0x905))
		w := world{t.TempDir(), []*traffic{newTraffic("A", 0, layout16, seed), newTraffic("B", 1, layout16, seed+100)}, []*ownModel{newOwnModel(), newOwnModel()}}
		var backup *world
		old := map[Account][]map[string]Place{} // the places that a stream had after each part, of every history
		for part := range 12 {
			e, err := New(Config{Symbols: symbols, DataDir: w.dir, SegmentSize: 4 << 10, Trades: 300, History: 200, AllowSelfTrade: true})
			if err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				for a := Account(1); a <= 3; a++ {
					want := map[string]Place{}
					for i, s := range symbols {
						if p := w.models[i].now(a); p.N > 0 {
							want[s] = p
						}
					}
					f := follow(t, e, a, nil, false)
					if now, _ := f.Places(); !maps.Equal(now, want) {
						t.Fatalf("seed %d, part %d, account %d is at %+v, and the trades make %+v", seed, part, a, now, want)
					}
					f.Broke()
					if len(old[a]) > 0 {
						at := old[a][r.IntN(len(old[a]))]
						f, open := follow(t, e, a, at, false), maps.Clone(want)
						for s, p := range at {
							if p == want[s] {
								delete(open, s)
							}
						}
						for len(open) > 0 {
							n := next(t, f)
							m := w.models[slices.Index(symbols, n.Symbol)]
							last := n.Place
							for _, ev := range n.Events {
								if last = ev.Place; last.N > want[n.Symbol].N || ev != m.events[a][last.N-1] {
									t.Fatalf("seed %d, part %d, account %d from %+v: %+v on %s is not in the trades", seed, part, a, at, ev, n.Symbol)
								}
								told++
							}
							switch {
							case errors.Is(n.Lost, ErrEventsDropped):
								gone++
							case errors.Is(n.Lost, ErrUnknownPlace):
								unknown++
							}
							if n.Lost != nil && last != want[n.Symbol] {
								t.Fatalf("seed %d, part %d, account %d: %+v, and the trades make %+v", seed, part, a, n, want[n.Symbol])
							}
							if last == want[n.Symbol] {
								delete(open, n.Symbol)
							}
						}
						f.Broke()
					}
					old[a] = append(old[a], want)
				}
			}
			check()
			for i := range symbols {
				results, err := w.gens[i].send(e, r.IntN(400))
				if err != nil {
					t.Fatal(err)
				}
				for _, res := range results {
					w.models[i].add(res.Events, res.Status)
				}
			}
			check()
			if r.IntN(2) == 0 {
				waitSnapshots(t, e)
			}
			if r.IntN(3) == 0 {
				b := copied(w, filepath.Join(t.TempDir(), "copy"), r.Uint64())
				if _, err := Backup(w.dir, b.dir); err != nil {
					t.Fatal(err)
				}
				backup = &b
			}
			mustClose(t, e)
			if backup != nil && r.IntN(3) == 0 {
				w, backup = *backup, nil
			}
		}
	}
	if told < 1000 || gone < 10 || unknown < 10 {
		t.Errorf("%d events told, %d places whose events are gone and %d of a lost history; want many of each", told, gone, unknown)
	}
}

// TestFollowWhileItTrades: an event that comes while a stream begins, after it
// has read the account's place on that symbol, is told on the stream.
func TestFollowWhileItTrades(t *testing.T) {
	clock := testclock.New(nil)
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}, Clock: clock.Now})
	t.Cleanup(clock.ReleaseAll) // before the engine's cleanup, which waits for B
	place1(t, e, 1, "A", book.Sell, 100, 2)
	stalled, release := clock.Stall()
	var stalling sync.WaitGroup
	stalling.Go(func() { place1(t, e, 2, "B", book.Buy, 10, 1) })
	<-stalled
	begun := make(chan *Follower, 1)
	go func() { begun <- follow(t, e, 1, nil, false) }()
	waitFor(t, "the stream to have read the place on A and ask B", func() bool { return len(e.markets[1].in) == 1 })
	place1(t, e, 2, "A", book.Buy, 100, 1)
	release()
	stalling.Wait()
	if n := next(t, <-begun); n.Symbol != "A" || len(n.Events) != 1 || n.Events[0].Place.N != 1 {
		t.Errorf("told %+v, want the fill on A", n)
	}
}

// TestFollowAfterNobodyDid: the only follower ends, an event comes, and another
// follower begins, all before the feeder takes what was copied for the first.
// The second is told of the event after that.
func TestFollowAfterNobodyDid(t *testing.T) {
	e := newTestEngine(t, Config{Symbols: []string{"A"}})
	place1(t, e, 1, "A", book.Sell, 100, 10)
	buy := func() { place1(t, e, 2, "A", book.Buy, 100, 1) }
	first := follow(t, e, 1, nil, false)
	first.mu.Lock() // holds the feeder up as it brings the first event
	buy()
	m := e.markets[0]
	waitFor(t, "the feeder to take the first event", func() bool {
		m.copies.Lock()
		defer m.copies.Unlock()
		return len(m.copies.order) == 0
	})
	buy()
	first.Broke()
	buy()
	second := follow(t, e, 1, nil, false)
	buy()
	first.mu.Unlock()
	if n := next(t, second); len(n.Events) != 1 || n.Events[0].Place.N != 4 || n.Events[0].Place.Position != -4 {
		t.Errorf("told %+v, want the fourth fill", n)
	}
}

// TestFollowersComeAndGo: followers of three accounts on three symbols begin,
// come back, read and end at random, while the accounts trade, the symbols are
// halted and resumed, and the feeder stands still now and then. Each is told of
// what the commands made, every event once and in order, or that the symbol no
// longer holds some, and then it goes on from where the account is.
func TestFollowersComeAndGo(t *testing.T) {
	was := maxFed
	t.Cleanup(func() { maxFed = was }) // once the engines are closed
	maxFed = 16                        // so that the feeder often has to ask for more
	type reader struct {
		*Follower
		a      Account
		at     map[string]Place // of the last events that it was told of
		halted map[string]bool
	}
	symbols, told, gaps, alone := []string{"A", "B", "C"}, 0, 0, 0
	steps := 10_000
	if testing.Short() {
		steps = 2000
	}
	for seed := range uint64(6) {
		r, held := rand.New(rand.NewPCG(seed, 0xc0e)), []int{10, 100_000}[seed%2]
		e := newTestEngine(t, Config{Symbols: symbols, Trades: held, History: held, AllowSelfTrade: true})
		var gens []*traffic
		var models []*ownModel
		for i, s := range symbols {
			gens, models = append(gens, newTraffic(s, i, layout16, 10*seed+uint64(i))), append(models, newOwnModel())
		}
		halted := map[string]bool{}
		left := map[Account]map[string]Place{} // the places of the last follower of an account that ended
		var readers []reader
		var stalled *Follower // the feeder stands still as soon as it has something for this one
		goOn := func() {
			if stalled != nil {
				stalled.mu.Unlock()
				stalled = nil
			}
		}
		// read has rd told of all there is.
		read := func(rd reader) {
			t.Helper()
			for {
				open := !maps.Equal(rd.halted, halted)
				for i, s := range symbols {
					open = open || rd.at[s] != models[i].now(rd.a)
				}
				if !open {
					return
				}
				n := next(t, rd.Follower)
				m := models[slices.Index(symbols, n.Symbol)]
				for _, ev := range n.Events {
					if last := rd.at[n.Symbol].N; ev.Place.N != last+1 || last == uint64(len(m.events[rd.a])) || ev != m.events[rd.a][last] {
						t.Fatalf("seed %d, account %d, after event %d on %s: told %+v, which is not the next", seed, rd.a, last, n.Symbol, ev)
					}
					rd.at[n.Symbol] = ev.Place
					told++
				}
				if n.Lost != nil {
					if rd.at[n.Symbol] = n.Place; held > 10 || !errors.Is(n.Lost, ErrEventsDropped) || n.Place != m.now(rd.a) {
						t.Fatalf("seed %d, account %d is at %+v on %s, holding %d: %+v", seed, rd.a, m.now(rd.a), n.Symbol, held, n)
					}
					gaps++
				}
				if n.Halted {
					rd.halted[n.Symbol] = true
				} else if n.Resumed {
					delete(rd.halted, n.Symbol)
				}
			}
		}
		for range steps {
			switch k := r.IntN(100); {
			case k < 40:
				i := r.IntN(len(symbols))
				if halted[symbols[i]] {
					continue
				}
				results, err := gens[i].send(e, 1+r.IntN(5))
				if err != nil {
					t.Fatal(err)
				}
				for _, res := range results {
					models[i].add(res.Events, res.Status)
				}
			case k < 55 && len(readers) < 3:
				rd := reader{a: Account(1 + r.IntN(3)), at: map[string]Place{}, halted: map[string]bool{}}
				if after := left[rd.a]; after != nil && r.IntN(2) == 0 {
					rd.at, rd.Follower = maps.Clone(after), follow(t, e, rd.a, after, false)
				} else {
					rd.Follower = follow(t, e, rd.a, nil, false)
					rd.at, _ = rd.Places()
				}
				_, now := rd.Places()
				for _, s := range now {
					rd.halted[s] = true
				}
				readers = append(readers, rd)
			case k < 68 && len(readers) > 0:
				i := r.IntN(len(readers))
				readers[i].Broke()
				left[readers[i].a] = readers[i].at
				if readers = slices.Delete(readers, i, i+1); len(readers) == 0 && stalled != nil {
					alone++
				}
			case k < 78 && len(readers) > 0 && stalled == nil:
				stalled = readers[r.IntN(len(readers))].Follower
				stalled.mu.Lock()
			case k == 78:
				goOn() // a halt wakes all followers itself
				s := symbols[r.IntN(len(symbols))]
				if err := e.Halt(t.Context(), s, !halted[s]); err != nil {
					t.Fatal(err)
				}
				if halted[s] = !halted[s]; !halted[s] {
					delete(halted, s)
				}
			case k < 93 && len(readers) > 0:
				goOn()
				read(readers[r.IntN(len(readers))])
			case k >= 93:
				goOn()
			}
		}
		goOn()
		for _, rd := range readers {
			read(rd)
		}
	}
	if told < steps || gaps < 20 || alone < 50 {
		t.Errorf("%d events told, %d gaps, and %d times nobody followed while the feeder stood still; want many of each", told, gaps, alone)
	}
}

// place1 places a limit order of account a on symbol and returns the result.
func place1(t *testing.T, e *Engine, a Account, symbol string, side book.Side, price book.Price, qty book.Qty) Result {
	t.Helper()
	o := limitOrder(symbol, side, price, qty)
	o.Account = a
	r, err := e.PlaceOrder(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// TestPlaceOfALostHistory: an account comes back with a place from events
// that the engine lost, as after a power cut or in a restored backup, and
// that others have taken the numbers of since. It is told so, whether it has
// seen fewer events than there are now, as many or more. A place before the
// loss still holds.
func TestPlaceOfALostHistory(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir()}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	fill := func(e *Engine, n int) (places []Place) {
		f := follow(t, e, 1, nil, false)
		for range n {
			place1(t, e, 2, "A", book.Buy, 100, 1)
			places = append(places, next(t, f).Events[0].Place)
		}
		return places
	}
	place1(t, e, 1, "A", book.Sell, 100, 1000)
	kept := fill(e, 3)
	backup := t.TempDir() + "/b"
	if _, err := Backup(cfg.DataDir, backup); err != nil {
		t.Fatal(err)
	}
	lost := fill(e, 5) // events 4 to 8
	mustClose(t, e)

	cfg.DataDir = backup
	if e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	now := fill(e, 3) // events 4 to 6
	if lost[2].N != now[2].N {
		t.Fatalf("places %+v and %+v, want the same numbers", lost, now)
	}
	for _, p := range lost {
		f := follow(t, e, 1, map[string]Place{"A": p}, false)
		if n := next(t, f); !errors.Is(n.Lost, ErrUnknownPlace) || n.Place != now[2] || len(n.Events) > 0 {
			t.Errorf("from the lost place %+v: %+v, want it unknown, and to go on from %+v", p, n, now[2])
		}
		nothing(t, f)
		f.Broke()
	}
	f := follow(t, e, 1, map[string]Place{"A": kept[2]}, false)
	if n := next(t, f); n.Lost != nil || len(n.Events) != 3 || n.Events[2].Place != now[2] {
		t.Errorf("from the place before the loss: %+v, want the 3 events after it", n)
	}
	// A symbol that is not served, as one moved out of the directory.
	f = follow(t, e, 1, map[string]Place{"A": now[2], "OLD": now[2]}, false)
	if n := next(t, f); n.Symbol != "OLD" || !errors.Is(n.Lost, ErrUnknownSymbol) {
		t.Errorf("a place on a symbol that is gone: %+v", n)
	}
	nothing(t, f)
}

// TestFollowerThatDoesNotRead: 20,000 trades go on while a follower of their
// maker does not read, and one of their taker gets them all. Then the first
// gets what the symbol still holds, or is told that some are gone.
func TestFollowerThatDoesNotRead(t *testing.T) {
	for _, held := range []int{100, 50_000} {
		e := newTestEngine(t, Config{Symbols: []string{"A"}, Trades: held, History: held})
		place1(t, e, 1, "A", book.Sell, 100, 1_000_000)
		f, reads := follow(t, e, 1, nil, false), follow(t, e, 2, nil, false)
		const trades = 20_000
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range trades {
				o := limitOrder("A", book.Buy, 100, 1)
				o.Account = 2
				if _, err := e.PlaceOrder(context.Background(), o); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("the symbol waits for a follower that does not read")
		}
		for last := uint64(0); held > trades && last < 2*trades; { // each order trades and ends
			evs := next(t, reads).Events
			last = evs[len(evs)-1].Place.N
		}
		if held < trades {
			if n := next(t, f); !errors.Is(n.Lost, ErrEventsDropped) || n.Place.N != trades {
				t.Errorf("holding %d: %+v, want a gap, and to go on from event %d", held, n, trades)
			}
		} else {
			for got := uint64(0); got < trades; {
				for _, ev := range next(t, f).Events {
					if got++; ev.Place.N != got || ev.Fill.Filled != book.Qty(got) {
						t.Fatalf("event %d is %+v", got, ev)
					}
				}
			}
		}
		nothing(t, f)
		place1(t, e, 2, "A", book.Buy, 100, 1)
		if n := next(t, f); n.Lost != nil || len(n.Events) != 1 || n.Events[0].Fill.Filled != trades+1 {
			t.Errorf("holding %d, the trade after that: %+v", held, n)
		}
	}
}

// TestFollowerHearsOfHalts: a follower is told which symbols are halted, and
// of each change after that.
func TestFollowerHearsOfHalts(t *testing.T) {
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}})
	halt := func(symbol string, on bool) {
		if err := e.Halt(t.Context(), symbol, on); err != nil {
			t.Fatal(err)
		}
	}
	halt("B", true)
	f := follow(t, e, 1, nil, false)
	if places, halted := f.Places(); len(places) != 0 || !slices.Equal(halted, []string{"B"}) {
		t.Fatalf("places %v and halted %v at the start, want none and B", places, halted)
	}
	nothing(t, f)
	halt("A", true)
	if n := next(t, f); n.Symbol != "A" || !n.Halted || n.Resumed {
		t.Fatalf("after a halt of A: %+v", n)
	}
	halt("B", false)
	if n := next(t, f); n.Symbol != "B" || n.Halted || !n.Resumed {
		t.Fatalf("after B was resumed: %+v", n)
	}
	halt("A", true) // it is already
	nothing(t, f)

	// Halts while followers begin are for the race detector.
	var halting sync.WaitGroup
	defer halting.Wait()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	halting.Go(func() {
		for on := false; ctx.Err() == nil; on = !on {
			if err := e.Halt(t.Context(), "A", on); err != nil {
				t.Error(err)
			}
		}
	})
	for range 200 {
		follow(t, e, 1, map[string]Place{}, false).Broke()
	}
}

// TestFollowV040: in a data directory of v0.4.0 an account can follow its
// events since the snapshot of version 3. They have the same places on every
// start, also from the snapshots of this version, which the traffic between
// the starts brings.
func TestFollowV040(t *testing.T) {
	dir, _ := sampleDir(t, "v040")
	gen := newTraffic("BTC-USD", 0, layout16, 9)
	var first [4][]AccountEvent
	for start := range 3 {
		e, err := New(Config{Symbols: v021Symbols, DataDir: dir, SegmentSize: 6000, sealAtSize: true})
		if err != nil {
			t.Fatal(err)
		}
		for a := Account(1); a <= 3; a++ {
			n := next(t, follow(t, e, a, map[string]Place{}, false))
			for n.Symbol != "BTC-USD" {
				n = next(t, follow(t, e, a, map[string]Place{}, false))
			}
			if start == 0 {
				first[a] = slices.Clone(n.Events)
			}
			if len(first[a]) < 3 || len(n.Events) < len(first[a]) || !slices.Equal(n.Events[:len(first[a])], first[a]) || n.Events[0].Place.N != 1 {
				t.Errorf("start %d: account %d's events %+v, want to begin with the first start's %+v", start, a, n.Events, first[a])
			}
		}
		if _, err := gen.send(e, 300); err != nil {
			t.Fatal(err)
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
	if snaps, err := filepath.Glob(filepath.Join(dir, "BTC-USD.*.snap")); err != nil || len(snaps) != 1 || filepath.Base(snaps[0]) == "BTC-USD.00000000000000ee.snap" {
		t.Errorf("snapshots %v, %v; want a new one", snaps, err)
	}
}

// TestPositionAfterUpgrade does what docs/API.md has an account do that traded
// before v0.5.0, in a directory of v0.4.0. Without open orders the account
// compares the position that the engine tells with its trades, as the operator
// has stored them. The position counts those that v0.4.0 logged after its last
// snapshot, and the difference does too. So with the difference the position
// is right ever after, also from the snapshots of this version.
func TestPositionAfterUpgrade(t *testing.T) {
	dir, _ := sampleDir(t, "v040")
	gen := newTraffic("BTC-USD", 0, layout16, 9)
	accounts := []Account{1, 2, 3}
	differences := map[Account]map[string]int64{}
	for start := range 3 {
		e, err := New(Config{Symbols: v021Symbols, DataDir: dir, SegmentSize: 6000, sealAtSize: true, AllowSelfTrade: true})
		if err != nil {
			t.Fatal(err)
		}
		told := func(a Account) map[string]Place {
			f := follow(t, e, a, nil, false)
			defer f.Broke()
			places, _ := f.Places()
			return places
		}
		stored := func(a Account, symbol string) (position int64) {
			page, err := e.SettledTrades(t.Context(), symbol, 0, 10_000, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, tr := range page.Trades {
				bought := int64(tr.Qty)
				if tr.TakerSide == book.Sell {
					bought = -bought
				}
				if tr.TakerAccount == a {
					position += bought
				}
				if tr.MakerAccount == a {
					position -= bought
				}
			}
			return position
		}
		if start == 0 {
			before, counted := 0, 0
			for _, a := range accounts {
				if _, err := e.CancelOpen(t.Context(), a, ""); err != nil {
					t.Fatal(err)
				}
				differences[a] = map[string]int64{}
				now := told(a)
				for _, s := range v021Symbols {
					differences[a][s] = stored(a, s) - now[s].Position
					before += int(max(differences[a][s], -differences[a][s]))
					counted += int(max(now[s].Position, -now[s].Position))
				}
			}
			if before == 0 || counted == 0 {
				t.Fatalf("the sum of all differences is %d and that of all positions %d: want trades before the snapshot and after it", before, counted)
			}
		}
		if _, err := gen.send(e, 300); err != nil {
			t.Fatal(err)
		}
		for _, a := range accounts {
			now := told(a)
			for _, s := range v021Symbols {
				if got, want := now[s].Position+differences[a][s], stored(a, s); got != want {
					t.Errorf("start %d, account %d on %s: the position %d and the difference %d make %d, the trades %d", start, a, s, now[s].Position, differences[a][s], got, want)
				}
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
}

// TestFollowSweep: one order trades with 5,000 of ten accounts, which is more
// than a symbol copies for the feeder at once, and nothing comes after it.
// The follower of each account is told of every fill and every end. If the
// symbol holds fewer, it is told that they are gone.
func TestFollowSweep(t *testing.T) {
	const makers, each = 10, 500
	for _, held := range []int{100, 50_000} {
		e := newTestEngine(t, Config{Symbols: []string{"A"}, Trades: held, History: held})
		var followers []*Follower
		for i := range makers {
			followers = append(followers, follow(t, e, Account(1+i), nil, false))
		}
		for i := range makers * each {
			place1(t, e, Account(1+i/each), "A", book.Sell, 100, 1)
		}
		place1(t, e, 100, "A", book.Buy, 100, makers*each)
		for i, f := range followers {
			for got := uint64(0); got < 2*each; {
				n := next(t, f)
				if held < each {
					if !errors.Is(n.Lost, ErrEventsDropped) || n.Place.N != 2*each {
						t.Fatalf("holding %d, account %d: %+v, want a gap up to event %d", held, i+1, n, 2*each)
					}
					break
				}
				for _, ev := range n.Events {
					if got++; ev.Place.N != got || (ev.Fill.TradeID != 0) == (got%2 == 0) {
						t.Fatalf("account %d: event %d is %+v, want fills and ends in turn", i+1, got, ev)
					}
				}
			}
		}
		for i, f := range followers { // only now, as every request has the symbol copy more
			nothing(t, f)
			if places, _ := follow(t, e, Account(1+i), nil, false).Places(); places["A"] != f.told[e.markets[0]].place {
				t.Errorf("holding %d, account %d is told up to %+v, the engine is at %+v", held, i+1, f.told[e.markets[0]].place, places["A"])
			}
		}
	}
}
