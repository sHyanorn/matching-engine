package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// clockAt is a clock that a test sets.
type clockAt struct{ now atomic.Int64 }

func (c *clockAt) set(d time.Duration) { c.now.Store(int64(d)) }

func named(symbol string, side book.Side, price book.Price, id string) NewOrder {
	o := limitOrder(symbol, side, price, 1)
	o.Account, o.ClientID = 1, id
	return o
}

// placed sends o and reports its order's ID and whether it was placed now.
func placed(t *testing.T, e *Engine, o NewOrder) (book.OrderID, bool) {
	t.Helper()
	r, err := e.PlaceOrder(context.Background(), o)
	if err != nil && !errors.Is(err, ErrOrderFinished) {
		t.Fatal(err)
	}
	return r.OrderID, len(r.Events) > 0
}

// TestClientIDHeldForTheRetention: a retry gets the order while it is open,
// however long, and until the retention after its end; from then on it
// places a new order. It does so also once the history has forgotten the
// order, and after a restart.
func TestClientIDHeldForTheRetention(t *testing.T) {
	const day = 24 * time.Hour
	var clock clockAt
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), History: 1, Clock: clock.now.Load, ClientIDRetention: day}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	restart := func() {
		mustClose(t, e)
		if e, err = New(cfg); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { mustClose(t, e) }()

	o := named("A", book.Buy, 100, "c-1")
	first, _ := placed(t, e, o)
	clock.set(10 * day)
	if id, now := placed(t, e, o); id != first || now {
		t.Fatalf("a retry of an order open for 10 days: order %d, placed %v; want %d", id, now, first)
	}
	if _, err := e.CancelOrder(context.Background(), 1, first); err != nil {
		t.Fatal(err)
	}
	next, _ := placed(t, e, named("A", book.Buy, 100, ""))
	if _, err := e.CancelOrder(context.Background(), 1, next); err != nil { // the history of one forgets the first
		t.Fatal(err)
	}
	for range 2 {
		clock.set(11*day - 1)
		if id, now := placed(t, e, o); id != first || now {
			t.Fatalf("a retry just within the retention: order %d, placed %v; want %d", id, now, first)
		}
		restart()
	}
	clock.set(11 * day)
	second, now := placed(t, e, o)
	if second == first || !now {
		t.Fatalf("a retry a day after the end: order %d, placed %v; want a new order", second, now)
	}
	for range 2 {
		if id, now := placed(t, e, o); id != second || now {
			t.Fatalf("a retry of the second order: order %d, placed %v; want %d", id, now, second)
		}
		restart()
	}
}

// TestNamesStayBounded runs orders named by client_ids on two symbols for
// ten days of a logical clock. The table never holds more than the open
// orders and those of the last day, where it would hold all of them without
// a retention, and a replay and a start from snapshots give the same table.
func TestNamesStayBounded(t *testing.T) {
	const (
		every = 2 * time.Minute
		day   = 24 * time.Hour
		days  = 10
	)
	ctx := context.Background()
	symbols := []string{"A", "B"}
	var clock clockAt
	twin := t.TempDir()
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 16 << 10, sealAtSize: true, Clock: clock.now.Load, ClientIDRetention: day}
	keepIn(&cfg, twin)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		e.names.mu.Lock()
		defer e.names.mu.Unlock()
		for _, o := range e.names.names {
			for ; o != nil; o = o.other {
				n++
			}
		}
		return n
	}
	r := rand.New(rand.NewPCG(4, 4))
	var open []book.OrderID // each symbol's oldest first, 10 at most
	orders, most := 0, 0
	for now := time.Duration(0); now < days*day; now += every {
		clock.set(now)
		orders++
		o := named(symbols[orders%2], book.Buy, book.Price(1+r.IntN(100)), fmt.Sprintf("c-%d", orders))
		id, _ := placed(t, e, o)
		open = append(open, id)
		if len(open) > 20 {
			if _, err := e.CancelOrder(ctx, 1, open[0]); err != nil {
				t.Fatal(err)
			}
			open = open[1:]
		}
		if again, now := placed(t, e, o); again != id || now {
			t.Fatalf("a retry of %d: order %d, placed %v", id, again, now)
		}
		most = max(most, count())
	}
	// A name goes with a record after its time has come, so one more of each
	// symbol can be there.
	if limit := int(day/every) + 20 + len(symbols); most > limit || most < limit-10 {
		t.Errorf("up to %d names were held, want about and at most %d of %d", most, limit, orders)
	}
	waitSnapshots(t, e)
	mustClose(t, e)

	full, snap := cfg, cfg
	full.DataDir, full.remove = wholeLog(t, cfg.DataDir, twin), nil
	snap.DataDir, snap.remove = copyDir(t, cfg.DataDir), nil
	fs, ss := startAndClose(t, full), startAndClose(t, snap)
	for i, s := range symbols {
		live := namesOf(e.markets[i])
		if !slices.Equal(namesOf(fs.e.markets[i]), live) || !slices.Equal(namesOf(ss.e.markets[i]), live) {
			t.Errorf("%s: %d names in the run, %d after a replay, %d from the snapshot, or others", s, len(live), len(namesOf(fs.e.markets[i])), len(namesOf(ss.e.markets[i])))
		}
		if files, err := scanDir(snap.DataDir, symbols); err != nil || len(files[i].snaps) != 1 {
			t.Errorf("%s: no snapshot was taken, %v", s, err)
		}
	}
}

// TestCrashDuringExpiry copies the data directory, as a crash would leave
// it, after every command while a long pause's names are being dropped, and
// around it. A start from each copy, from the snapshots in it, has the table
// the engine had.
func TestCrashDuringExpiry(t *testing.T) {
	ctx := context.Background()
	const day = 24 * time.Hour
	var clock clockAt
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 2 << 10, sealAtSize: true, SyncInterval: -1, Clock: clock.now.Load, ClientIDRetention: day}
	e := newTestEngine(t, cfg)
	const orders = 10 * maxExpired
	for i := range orders {
		clock.set(time.Duration(i) * time.Second)
		id, _ := placed(t, e, named("A", book.Buy, 100, fmt.Sprintf("c-%d", i)))
		if i%7 == 0 {
			continue // rests on
		}
		if _, err := e.CancelOrder(ctx, 1, id); err != nil {
			t.Fatal(err)
		}
	}
	clock.set(2 * day) // every ended name's time has come
	during := 0
	for i := range 14 {
		placed(t, e, named("A", book.Buy, 90, fmt.Sprintf("d-%d", i)))
		waitSnapshots(t, e)
		live, err := read(ctx, e, e.markets[0], func() []heldName { return namesOf(e.markets[0]) })
		if err != nil {
			t.Fatal(err)
		}
		if ended := slices.IndexFunc(live, func(n heldName) bool { return !n.open }) >= 0; ended {
			during++
		}
		c := cfg
		c.DataDir = copyDir(t, cfg.DataDir)
		if s := startAndClose(t, c); !slices.Equal(namesOf(s.e.markets[0]), live) {
			t.Fatalf("after %d commands: %d names after a crash, %d before it, or others", i+1, len(namesOf(s.e.markets[0])), len(live))
		}
	}
	if during < 5 {
		t.Fatalf("the names were gone after %d commands, want the crashes in the middle", during)
	}
}

// TestNameUsedAgainOnAnotherSymbol: an order's name runs out while its
// symbol is idle, and an order on another symbol takes it. The later order
// answers to the name after a replay and after a start from snapshots,
// whichever symbol is loaded first, and after a start with a longer
// retention; the idle symbol dropping its own names later changes nothing.
func TestNameUsedAgainOnAnotherSymbol(t *testing.T) {
	const day = 24 * time.Hour
	ctx := context.Background()
	for _, tc := range []struct{ idle, other string }{{"A", "B"}, {"B", "A"}} {
		for _, snapshots := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s idle, snapshots %v", tc.idle, snapshots), func(t *testing.T) {
				var clock clockAt
				cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), Clock: clock.now.Load, ClientIDRetention: day}
				if snapshots {
					cfg.SegmentSize, cfg.sealAtSize, cfg.SyncInterval = minSegmentSize(cfg.Symbols), true, -1 // one after each record
				}
				e, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { mustClose(t, e) }()
				first, _ := placed(t, e, named(tc.idle, book.Buy, 100, "c-1"))
				if _, err := e.CancelOrder(ctx, 1, first); err != nil {
					t.Fatal(err)
				}
				clock.set(day - 1)
				if _, err := e.PlaceOrder(ctx, named(tc.other, book.Buy, 100, "c-1")); !errors.Is(err, ErrClientIDReused) {
					t.Fatalf("the name on another symbol within the retention: %v, want ErrClientIDReused", err)
				}
				clock.set(day)
				o := named(tc.other, book.Buy, 100, "c-1")
				second, now := placed(t, e, o)
				if !now {
					t.Fatal("the name on another symbol after the retention placed nothing")
				}
				check := func(when string) {
					t.Helper()
					if id, now := placed(t, e, o); id != second || now {
						t.Fatalf("%s: a retry gets order %d, placed %v; want %d", when, id, now, second)
					}
				}
				check("in the same run")
				for _, retention := range []time.Duration{day, 3 * day, day} {
					waitSnapshots(t, e)
					mustClose(t, e)
					cfg.ClientIDRetention = retention
					if e, err = New(cfg); err != nil {
						t.Fatal(err)
					}
					check(fmt.Sprintf("after a restart with a retention of %v", retention))
				}
				files, err := scanDir(cfg.DataDir, cfg.Symbols)
				if err != nil {
					t.Fatal(err)
				}
				for i, f := range files {
					if (len(f.snaps) > 0) != snapshots {
						t.Fatalf("snapshots of %s: %v, want some: %v", cfg.Symbols[i], f.snaps, snapshots)
					}
				}
				clock.set(day + day/2)
				placed(t, e, named(tc.idle, book.Buy, 50, "")) // the idle symbol drops its name
				if n := len(namesOf(e.bySymbol[tc.idle])); n != 0 {
					t.Fatalf("%s still has %d names", tc.idle, n)
				}
				check("after the idle symbol dropped its own")
			})
		}
	}
}

// TestRetryAfterTheClockWentBack: an order ends on B, the clock jumps ahead
// past its retention, A takes a command there, and the clock goes back. A
// retry of the order is judged by its own timestamp: it gets the order until
// the retention after its end and places a new one from then on, in the
// running engine, after a replay of the whole log and after a start from
// snapshots alike, whatever moved the time of A's log.
func TestRetryAfterTheClockWentBack(t *testing.T) {
	const day = 24 * time.Hour
	ctx := context.Background()
	for _, ahead := range []string{"cancel", "named order"} {
		t.Run(ahead, func(t *testing.T) {
			var clock clockAt
			twin := t.TempDir()
			cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SyncInterval: -1, sealAtSize: true, Clock: clock.now.Load, ClientIDRetention: day}
			cfg.SegmentSize = minSegmentSize(cfg.Symbols) // a snapshot after each record
			keepIn(&cfg, twin)
			e, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			a1, _ := placed(t, e, named("A", book.Buy, 100, "a1"))
			o := named("B", book.Buy, 100, "b1")
			o.TIF = book.IOC // ends at once
			b1, _ := placed(t, e, o)
			clock.set(day + time.Hour)
			if ahead == "cancel" {
				_, err = e.CancelOrder(ctx, 1, a1)
			} else {
				_, err = e.PlaceOrder(ctx, named("A", book.Buy, 100, "a2"))
			}
			if err != nil {
				t.Fatal(err)
			}
			check := func(when string, e *Engine) {
				t.Helper()
				for _, at := range []time.Duration{time.Minute, day - 1} {
					clock.set(at)
					if id, now := placed(t, e, o); id != b1 || now {
						t.Errorf("%s: a retry %v after the end gets order %d, placed %v; want %d", when, at, id, now, b1)
					}
				}
			}
			check("in the same run", e)
			waitSnapshots(t, e)
			mustClose(t, e)

			full, snap := cfg, cfg
			full.DataDir, full.remove = wholeLog(t, cfg.DataDir, twin), nil
			snap.DataDir, snap.remove = copyDir(t, cfg.DataDir), nil
			if files, err := scanDir(snap.DataDir, cfg.Symbols); err != nil || len(files[0].snaps) != 1 || len(files[1].snaps) != 1 {
				t.Fatalf("want a snapshot of each symbol: %+v, %v", files, err)
			}
			for _, start := range []struct {
				when string
				cfg  Config
			}{{"after a replay", full}, {"after a start from snapshots", snap}} {
				e := newTestEngine(t, start.cfg)
				check(start.when, e)
				clock.set(day)
				if id, now := placed(t, e, o); id == b1 || !now {
					t.Errorf("%s: a retry a day after the end gets order %d, placed %v; want a new order", start.when, id, now)
				}
			}
		})
	}
}

// TestRetryBehindAnOlderOrderOfTheName: X used a name on A, which is idle
// since, and Y used it on B once X's had run out. The clock jumps ahead, so
// that B drops Y's name, and goes back to before X's ran out. A retry of Y
// is then refused because of X and places nothing, in the running engine,
// after a replay of the whole log and after a start from snapshots alike.
func TestRetryBehindAnOlderOrderOfTheName(t *testing.T) {
	const day = 24 * time.Hour
	ctx := context.Background()
	var clock clockAt
	twin := t.TempDir()
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SyncInterval: -1, sealAtSize: true, Clock: clock.now.Load, ClientIDRetention: day}
	cfg.SegmentSize = minSegmentSize(cfg.Symbols) // a snapshot after each record
	keepIn(&cfg, twin)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	x, y := named("A", book.Buy, 100, "k"), named("B", book.Buy, 100, "k")
	x.TIF, y.TIF = book.IOC, book.IOC // each ends at once
	idX, _ := placed(t, e, x)
	clock.set(day)
	if _, now := placed(t, e, y); !now {
		t.Fatal("Y was not placed once X's name had run out")
	}
	clock.set(2*day + time.Hour)
	placed(t, e, named("B", book.Buy, 90, "")) // B's time moves on
	clock.set(time.Hour)
	check := func(when string, e *Engine) {
		t.Helper()
		before, err := e.Depth(ctx, "B", 1)
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.PlaceOrder(ctx, y)
		if want := fmt.Sprintf("order %d", idX); !errors.Is(err, ErrClientIDReused) || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: a retry of Y: %v, want ErrClientIDReused naming %s", when, err, want)
		}
		if after, err := e.Depth(ctx, "B", 1); err != nil || after.LastSeq != before.LastSeq {
			t.Errorf("%s: B went from seq %d to %d, %v; want nothing placed", when, before.LastSeq, after.LastSeq, err)
		}
	}
	check("in the same run", e)
	waitSnapshots(t, e)
	mustClose(t, e)
	if names := namesOf(e.markets[1]); len(names) != 0 {
		t.Fatalf("B still holds %+v, want Y's name dropped", names)
	}
	full, snap := cfg, cfg
	full.DataDir, full.remove = wholeLog(t, cfg.DataDir, twin), nil
	snap.DataDir, snap.remove = copyDir(t, cfg.DataDir), nil
	check("after a replay", newTestEngine(t, full))
	check("after a start from snapshots", newTestEngine(t, snap))
}

// TestHeldNamesAgree sends random orders under a few names to three symbols
// while the clock jumps ahead and back by days. A replay of the whole log and
// a start from snapshots then hold the names the run held, and a retry of
// any name, at any time, gets the same order from all three.
func TestHeldNamesAgree(t *testing.T) {
	const day = 24 * time.Hour
	ctx := context.Background()
	symbols := []string{"A", "B", "C"}
	for seed := range uint64(6) {
		r := rand.New(rand.NewPCG(seed, 0xc10c))
		var clock clockAt
		twin := t.TempDir()
		cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 512, sealAtSize: true, SyncInterval: -1, Clock: clock.now.Load, ClientIDRetention: day}
		keepIn(&cfg, twin)
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		now := 10 * day
		var ids []book.OrderID
		for range 600 {
			if now += time.Duration(r.Int64N(int64(2 * time.Hour))); r.IntN(40) == 0 {
				now = max(0, now+time.Duration(r.Int64N(int64(6*day)))-3*day)
			}
			clock.set(now)
			if len(ids) > 0 && r.IntN(3) == 0 {
				if _, err := e.CancelOrder(ctx, 1, ids[r.IntN(len(ids))]); err != nil && !errors.Is(err, ErrOrderFinished) {
					t.Fatal(err)
				}
				continue
			}
			// One in four has no name, so that a symbol's time moves without one.
			id := []string{"", "x", "y", "z"}[r.IntN(4)]
			o := named(symbols[r.IntN(3)], book.Buy, 100, id)
			if r.IntN(2) == 0 {
				o.TIF = book.IOC
			}
			res, err := e.PlaceOrder(ctx, o)
			if err != nil && !errors.Is(err, ErrClientIDReused) && !errors.Is(err, ErrOrderFinished) {
				t.Fatal(err)
			}
			if len(res.Events) > 0 {
				ids = append(ids, res.OrderID)
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
		full, snap := cfg, cfg
		full.DataDir, full.remove = wholeLog(t, cfg.DataDir, twin), nil
		snap.DataDir, snap.remove = copyDir(t, cfg.DataDir), nil
		starts := map[string]*Engine{"a replay": startAndClose(t, full).e, "a start from snapshots": startAndClose(t, snap).e}

		// holder is the order a retry of name id at time at gets, 0 for none.
		holder := func(e *Engine, id string, at time.Duration) book.OrderID {
			n, held := e.names.claim(1, id, book.Command{Timestamp: int64(at)}, true)
			if !held {
				e.names.drop(n)
				return 0
			}
			return n.order
		}
		held := 0
		for when, s := range starts {
			for i, symbol := range symbols {
				if got, want := namesOf(s.markets[i]), namesOf(e.markets[i]); !slices.Equal(got, want) {
					t.Fatalf("seed %d, %s: %s holds %v, in the run %v", seed, when, symbol, got, want)
				}
			}
			for _, id := range []string{"x", "y", "z"} {
				for at := time.Duration(0); at < now+3*day; at += 5 * time.Hour {
					want := holder(e, id, at)
					if got := holder(s, id, at); got != want {
						t.Fatalf("seed %d, %s: at %v name %s is order %d's, in the run %d's", seed, when, at, id, got, want)
					}
					if want != 0 {
						held++
					}
				}
			}
		}
		if held == 0 {
			t.Fatalf("seed %d: no name is held at any time", seed)
		}
	}
}

// TestSameNameAtOnceOnTwoSymbols sends an order with one name to two
// symbols at the same time, again and again. One of the two is placed and
// the other refused, and a restart keeps the one that was placed.
func TestSameNameAtOnceOnTwoSymbols(t *testing.T) {
	const names = 200
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), ClientIDRetention: time.Hour}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	winner := make([]NewOrder, names)
	ids := make([]book.OrderID, names)
	for i := range names {
		orders := []NewOrder{named("A", book.Buy, 100, fmt.Sprint(i)), named("B", book.Buy, 100, fmt.Sprint(i))}
		var res [2]Result
		var errs [2]error
		forEachSymbol(2, func(j int) { res[j], errs[j] = e.PlaceOrder(context.Background(), orders[j]) })
		w := 0
		if errs[0] != nil {
			w = 1
		}
		if errs[w] != nil || len(res[w].Events) == 0 || !errors.Is(errs[1-w], ErrClientIDReused) {
			t.Fatalf("name %d: %v and %v, want one order placed and one refused", i, errs[0], errs[1])
		}
		winner[i], ids[i] = orders[w], res[w].OrderID
	}
	mustClose(t, e)
	e = newTestEngine(t, cfg)
	for i, o := range winner {
		if id, now := placed(t, e, o); id != ids[i] || now {
			t.Fatalf("name %d after a restart: order %d, placed %v; want %d", i, id, now, ids[i])
		}
	}
}

// TestNameLoggedTwice replays a log written before D063, in which orders
// share a name: every order is there, and the later one answers to it until
// its name runs out, then the one that is still open.
func TestNameLoggedTwice(t *testing.T) {
	m := testMarketNaming(10, 100)
	order := func(counter uint64, ts int64) logRecord {
		return logRecord{cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(counter, 3), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1, Timestamp: ts}, account: 1, clientID: "c-1"}
	}
	for _, rec := range []logRecord{
		order(1, 1), order(2, 2), order(3, 3),
		{cmd: book.Command{Kind: book.CommandCancel, OrderID: makeOrderID(3, 3), Timestamp: 4}, account: 1},
		{cmd: book.Command{Kind: book.CommandCancel, OrderID: makeOrderID(1, 3), Timestamp: 5}, account: 1},
	} {
		if err := m.replay(rec, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		ts   int64
		want uint64
	}{{103, 3}, {104, 2}, {10_000, 2}} {
		n, held := m.names.table.claim(1, "c-1", order(9, tc.ts).cmd, true)
		if !held || n.order != makeOrderID(tc.want, 3) {
			t.Errorf("at %d: held %v by order %d, want %d", tc.ts, held, n.order, makeOrderID(tc.want, 3))
		}
	}
	m.names.advance(105) // drops 3 and 1, from behind and before 2
	if held := namesOf(m); len(held) != 1 || held[0].order != makeOrderID(2, 3) {
		t.Errorf("names left: %+v, want that of order 2", held)
	}
}

// TestNamesOfSnapshotVersion1: a snapshot of version 1 does not say when an
// order ended, so its names are held for the retention after the first
// record behind it, which is no earlier, and longer than the time asked for
// rather than shorter.
func TestNamesOfSnapshotVersion1(t *testing.T) {
	const hour = time.Hour
	for _, tc := range []struct {
		name string
		o    NewOrder
		at   time.Duration
		want book.OrderID // 0 for a new order
	}{
		{"canceled in hour 30, dated 31", named("BTC-USD", book.Sell, 101, "gone-1"), 55*hour - 1, 131072},
		{"canceled in hour 30, dated 31", named("BTC-USD", book.Sell, 101, "gone-1"), 55 * hour, 0},
		{"open since hour 1", named("BTC-USD", book.Sell, 100, "open-1"), 1000 * hour, 65536},
		{"filled in hour 31", named("BTC-USD", book.Buy, 100, "fill-2"), 55*hour - 1, 262144},
		{"filled in hour 31", named("BTC-USD", book.Buy, 100, "fill-2"), 55 * hour, 0},
	} {
		var clock clockAt
		clock.set(tc.at)
		e := newTestEngine(t, Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: snapshot1Dir(t), Clock: clock.now.Load, ClientIDRetention: 24 * hour})
		switch tc.o.ClientID {
		case "gone-1":
			tc.o.Qty = 3
		case "open-1":
			tc.o.Qty = 5
		case "fill-2":
			tc.o.Account = 2
		}
		id, now := placed(t, e, tc.o)
		if now != (tc.want == 0) || (tc.want != 0 && id != tc.want) {
			t.Errorf("%s, retried after %v: order %d, placed %v; want %d", tc.name, tc.at, id, now, tc.want)
		}
	}
	// A start that adds no record leaves the names undated and held.
	dir := snapshot1Dir(t)
	if err := os.Truncate(filepath.Join(dir, "BTC-USD.0000000000000005.seg"), 29); err != nil {
		t.Fatal(err)
	}
	var clock clockAt
	clock.set(1000 * hour)
	e := newTestEngine(t, Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir, Clock: clock.now.Load, ClientIDRetention: 24 * hour})
	o := named("BTC-USD", book.Sell, 101, "gone-1")
	o.Qty = 3
	if id, now := placed(t, e, o); id != 131072 || now {
		t.Errorf("retry of an undated name: order %d, placed %v; want 131072", id, now)
	}
	mustClose(t, e)
	// Nor is such an order taken for one that was never placed, once the
	// history has forgotten it.
	e = newTestEngine(t, Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir, History: 1, Clock: clock.now.Load, ClientIDRetention: 24 * hour})
	o = named("BTC-USD", book.Buy, 100, "fill-1")
	o.Account, o.Qty = 2, 2
	if r, err := e.PlaceOrder(context.Background(), o); !errors.Is(err, ErrOrderFinished) || r.OrderID != 196608 {
		t.Errorf("retry of an undated name that the history has forgotten: order %d, %v; want ErrOrderFinished of 196608", r.OrderID, err)
	}
}

func TestNegativeRetentionRefused(t *testing.T) {
	if e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), ClientIDRetention: -1}); err == nil {
		mustClose(t, e)
		t.Error("a negative ClientIDRetention is accepted")
	}
}
