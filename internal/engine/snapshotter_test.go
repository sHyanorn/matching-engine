package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// orderer is what traffic sends its requests to.
type orderer interface {
	PlaceOrder(ctx context.Context, o NewOrder) (Result, error)
	CancelOrder(ctx context.Context, account Account, id book.OrderID) (Result, error)
	AmendOrder(ctx context.Context, a Amend) (Result, error)
}

// traffic makes random requests for one symbol: orders of every type from
// three accounts, a few invalid, some with a stop price, some named by a
// client_id and some sent again under their name with the same or another
// quantity, cancels by the owner, by another account and of orders the symbol
// does not have, and amends, each sent again. It does not know whether an order
// with a stop price is still parked, so some of its amends do not fit.
type traffic struct {
	symbol string
	index  int
	layout idLayout
	src    *rand.PCG
	r      *rand.Rand
	placed []NewOrder
	ids    []book.OrderID
	amends map[book.OrderID]uint32 // how often an order was amended
	sub    *Subscription           // of watch, or nil
}

func newTraffic(symbol string, index int, layout idLayout, seed uint64) *traffic {
	src := rand.NewPCG(seed, 0x51a9)
	return &traffic{symbol: symbol, index: index, layout: layout, src: src, r: rand.New(src), amends: map[book.OrderID]uint32{}}
}

// watch has send return with each command all of its events, those of the
// orders that it triggers too, as a subscriber to e sees them.
func (g *traffic) watch(e *Engine) error {
	var err error
	g.sub, err = e.Subscribe(context.Background(), g.symbol, 0, 0)
	return err
}

// whole returns res with all events of its command.
func (g *traffic) whole(res Result) (Result, error) {
	if g.sub == nil || len(res.Events) == 0 {
		return res, nil
	}
	u := <-g.sub.C
	if n := len(res.Events); n > len(u.Events) || !slices.Equal(u.Events[:n], res.Events) || (n < len(u.Events) && u.Events[n].Kind != book.EventTriggered) {
		return res, fmt.Errorf("answered with the events %+v of %+v", res.Events, u.Events)
	}
	res.Events, res.FirstTrade = u.Events, u.FirstTrade
	return res, nil
}

// clone returns a copy of g that makes the requests g would make next.
func (g *traffic) clone() *traffic {
	c := *g
	src := *g.src
	c.src, c.r = &src, rand.New(&src)
	c.placed, c.ids, c.amends = slices.Clone(g.placed), slices.Clone(g.ids), maps.Clone(g.amends)
	c.sub = nil
	return &c
}

// send makes n requests to e and returns the results of those that were done,
// of which only an amend that changes nothing has no events.
func (g *traffic) send(e orderer, n int) ([]Result, error) {
	ctx := context.Background()
	r := g.r
	var results []Result
	for range n {
		var res Result
		var err error
		amended := false
		acct := Account(1 + r.IntN(3))
		switch k := r.IntN(100); {
		case k < 25 && len(g.ids) > 0:
			j := r.IntN(len(g.ids))
			acct = g.placed[j].Account
			if r.IntN(4) == 0 {
				acct += 10 // a stranger
			}
			res, err = e.CancelOrder(ctx, acct, g.ids[j])
		case k < 28 && len(g.ids) > 0:
			c := g.layout.counter(g.ids[len(g.ids)-1])
			res, err = e.CancelOrder(ctx, acct, g.layout.orderID(c-uint64(r.IntN(int(c))), g.index))
		case k < 36 && len(g.ids) > 0:
			o := g.placed[r.IntN(len(g.placed))]
			if r.IntN(3) == 0 {
				o.Qty++
			}
			res, err = e.PlaceOrder(ctx, o)
		case k < 46 && len(g.ids) > 0:
			// Of a late order, as few of the others are still open.
			j := len(g.ids) - 1 - r.IntN(min(len(g.ids), 30))
			o := &g.placed[j]
			a := Amend{o.Account, g.ids[j], max(1, o.Price), o.Qty, g.amends[g.ids[j]] + 1, 0}
			if r.IntN(2) == 0 {
				a.Price = book.Price(995 + r.IntN(11))
			}
			if r.IntN(4) > 0 {
				a.Qty = book.Qty(1 + r.IntN(12))
			}
			if o.StopPrice != 0 && r.IntN(3) > 0 {
				if a.StopPrice = o.StopPrice + book.Price(r.IntN(3)-1); o.Type == book.Market {
					a.Price = 0
				}
			}
			if r.IntN(12) == 0 {
				a.Account += 10 // a stranger
			}
			res, err = e.AmendOrder(ctx, a)
			if err == nil || len(res.Events) > 0 { // done, or refused by the book
				g.amends[a.OrderID]++
				amended = true
				again, errAgain := e.AmendOrder(ctx, a)
				if fmt.Sprint(errAgain) != fmt.Sprint(err) || len(again.Events) > 0 || (err == nil && again.Status != res.Status) {
					return results, fmt.Errorf("%s: amend %+v sent again: %+v, %w; the first time %+v, %w", g.symbol, a, again, errAgain, res, err)
				}
			}
		default:
			o := NewOrder{Account: acct, Symbol: g.symbol, Side: book.Side(1 + r.IntN(2)), Type: book.Limit, TIF: book.GTC,
				Price: book.Price(995 + r.IntN(11)), Qty: book.Qty(1 + r.IntN(9))}
			switch r.IntN(12) {
			case 6, 7:
				off := book.Price(r.IntN(8) - 1)
				if o.StopPrice = 1000 + off; o.Side == book.Sell {
					o.StopPrice = 1000 - off
				}
				if r.IntN(3) == 0 {
					o.Type, o.TIF, o.Price = book.Market, book.IOC, 0
				}
			case 0:
				o.TIF = book.IOC
			case 1:
				o.TIF = book.FOK
			case 2:
				o.Type, o.TIF, o.Price = book.Market, book.IOC, 0
			case 3:
				o.Type, o.TIF, o.Price = book.Market, book.FOK, 0
			case 4:
				o.Qty = 0 // invalid
			case 5:
				o.TIF = book.PostOnly
			}
			if r.IntN(3) == 0 {
				o.ClientID = fmt.Sprintf("%s-%d", g.symbol, r.IntN(40))
			}
			res, err = e.PlaceOrder(ctx, o)
			if err == nil && len(res.Events) > 0 {
				g.placed, g.ids = append(g.placed, o), append(g.ids, res.OrderID)
			}
		}
		var inv *InvalidError
		switch {
		case errors.As(err, &inv), errors.Is(err, ErrOrderFinished), errors.Is(err, ErrUnknownOrder), errors.Is(err, ErrClientIDReused):
		case err != nil && !errors.Is(err, ErrWouldTrade) && !errors.Is(err, ErrStopReached) && !errors.Is(err, ErrAmendMismatch):
			return results, fmt.Errorf("%s: %w", g.symbol, err)
		case amended || len(res.Events) > 0:
			if res, err = g.whole(res); err != nil {
				return results, err
			}
			results = append(results, res)
		}
	}
	return results, nil
}

// replyLog sends requests to an engine and records its replies, or, given
// the replies of another engine, the first request whose reply differs.
type replyLog struct {
	e    *Engine
	got  []string
	want []string
	diff string
}

func (r *replyLog) record(res Result, err error) (Result, error) {
	s := fmt.Sprintf("%#v %v", res, err)
	if i := len(r.got); r.want != nil && r.diff == "" && (i >= len(r.want) || r.want[i] != s) {
		r.diff = fmt.Sprintf("request %d: %s", i+1, s)
		if i < len(r.want) {
			r.diff += ", the start from the snapshot " + r.want[i]
		}
	}
	r.got = append(r.got, s)
	return res, err
}

func (r *replyLog) PlaceOrder(ctx context.Context, o NewOrder) (Result, error) {
	return r.record(r.e.PlaceOrder(ctx, o))
}

func (r *replyLog) CancelOrder(ctx context.Context, account Account, id book.OrderID) (Result, error) {
	return r.record(r.e.CancelOrder(ctx, account, id))
}

func (r *replyLog) AmendOrder(ctx context.Context, a Amend) (Result, error) {
	return r.record(r.e.AmendOrder(ctx, a))
}

// waitSnapshots waits until e's snapshotter has covered every segment its
// symbols sealed.
func waitSnapshots(t testing.TB, e *Engine) {
	t.Helper()
	// A depth query returns after the batches before it, and after the
	// seals they began; a turn finishes a seal and tells the
	// snapshotter before it clears pending.
	for _, s := range e.Symbols() {
		if _, err := e.Depth(context.Background(), s, 1); err != nil {
			t.Fatal(err)
		}
	}
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		busy := slices.ContainsFunc(e.markets, func(m *market) bool { return m.log.pending.Load() != nil })
		e.snaps.mu.Lock()
		busy = busy || len(e.snaps.queue) > 0 || e.snaps.running
		e.snaps.mu.Unlock()
		if !busy {
			return
		}
		if time.Since(start) > 5*time.Minute {
			t.Fatal("the snapshots are not done after 5 minutes")
		}
	}
}

// keepIn has the engine of cfg move the segments and snapshots its
// snapshots cover into twin instead of removing them.
func keepIn(cfg *Config, twin string) {
	cfg.remove = func(path string) error { return os.Rename(path, filepath.Join(twin, filepath.Base(path))) }
}

// wholeLog writes into a new directory the logs of dir and every segment
// in dir and twin, with the ids file of dir and no snapshot, so that a
// start replays every record.
func wholeLog(t *testing.T, dir, twin string) string {
	t.Helper()
	out := t.TempDir()
	for _, d := range []string{twin, dir} {
		for name, b := range dirContents(t, d) {
			if strings.HasSuffix(name, ".snap") || (d == twin && !strings.HasSuffix(name, ".seg")) {
				continue
			}
			if err := os.WriteFile(filepath.Join(out, name), []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out
}

// started is an engine started on a data directory and closed again, with
// the events it replayed.
type started struct {
	e      *Engine
	events [][]book.Event
	dumps  [][]byte
}

func startAndClose(t *testing.T, cfg Config) started {
	t.Helper()
	index := make(map[string]int, len(cfg.Symbols))
	for i, s := range cfg.Symbols {
		index[s] = i
	}
	var mu sync.Mutex
	st := started{events: make([][]book.Event, len(cfg.Symbols))}
	cfg.onReplay = func(s string, evs []book.Event) {
		mu.Lock()
		st.events[index[s]] = append(st.events[index[s]], evs...)
		mu.Unlock()
	}
	var err error
	if st.e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	mustClose(t, st.e)
	for _, m := range st.e.markets {
		if err := m.book.CheckInvariants(); err != nil {
			t.Fatalf("%s: %v", m.symbol, err)
		}
		st.dumps = append(st.dumps, dumpMarket(m))
	}
	return st
}

// TestSnapshotEqualsFullReplay runs random traffic on 1 and on
// -scale-symbols symbols with small segments, restarting the engine twice
// on the way, and keeps every file the snapshots cover. A start from the
// snapshots must equal a start that replays the whole log: every symbol's
// state, client_id names, order counter and snapshot, byte for byte, and
// the events it replays the last of those of the whole log. The two must
// then give the same replies to 1,000 more requests.
func TestSnapshotEqualsFullReplay(t *testing.T) {
	for _, n := range []int{1, *scaleSymbols} {
		t.Run(fmt.Sprintf("%d symbols", n), func(t *testing.T) { snapshotEqualsFullReplay(t, n) })
	}
}

func snapshotEqualsFullReplay(t *testing.T, n int) {
	symbols := make([]string, n)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%05d", i)
	}
	twin := t.TempDir()
	per := max(60, min(3000, 60000/n)) // requests per symbol
	// Every request moves the time by 1, and names run out on the way. Now
	// and then the clock jumps ahead by more than the retention, and back.
	var now atomic.Int64
	retention := int64(per * n / 20)
	clock := func() int64 {
		c := now.Add(1)
		if c%(3*retention) < retention/10 {
			c += 2 * retention
		}
		return c
	}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 4096, sealAtSize: true, Clock: clock, ClientIDRetention: time.Duration(retention)}
	if n > 300 {
		cfg.SegmentSize = 1024
	}
	keepIn(&cfg, twin)
	gens := make([]*traffic, n)
	for i, s := range symbols {
		gens[i] = newTraffic(s, i, layout16, uint64(i))
	}
	results := make([][]Result, n)
	var e *Engine
	for phase := range 3 {
		var err error
		if e, err = New(cfg); err != nil {
			t.Fatal(err)
		}
		forEachSymbol(n, func(i int) {
			if err := gens[i].watch(e); err != nil {
				t.Error(err)
			}
			res, err := gens[i].send(e, per/3)
			if err != nil {
				t.Error(err)
			}
			results[i] = append(results[i], res...)
		})
		if t.Failed() {
			mustClose(t, e)
			t.FailNow()
		}
		if phase < 2 {
			mustClose(t, e)
		}
	}
	waitSnapshots(t, e)
	events := make([][]book.Event, n)
	for i := range n {
		events[i] = stream(t, results[i])
	}
	live := closeAndDump(t, e, cfg.DataDir, events)
	files, err := scanDir(cfg.DataDir, symbols)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range symbols {
		if len(files[i].snaps) != 1 || len(files[i].segs) != 1 || files[i].segs[0] != files[i].snaps[0]+1 {
			t.Fatalf("%s: snapshots %v and segments %v, want one snapshot and the segment after it", s, files[i].snaps, files[i].segs)
		}
	}

	full := cfg
	full.DataDir, full.remove = wholeLog(t, cfg.DataDir, twin), nil
	snap := cfg
	snap.DataDir, snap.remove = copyDir(t, cfg.DataDir), nil
	fs, ss := startAndClose(t, full), startAndClose(t, snap)
	for i, s := range symbols {
		fm, sm := fs.e.markets[i], ss.e.markets[i]
		covered := files[i].snaps[0]
		fSnap, err1 := fm.appendSnapshot(nil, covered)
		sSnap, err2 := sm.appendSnapshot(nil, covered)
		switch {
		case err1 != nil || err2 != nil:
			t.Fatalf("%s: %v, %v", s, err1, err2)
		case !bytes.Equal(fs.dumps[i], live.dumps[i]) || !slices.Equal(fs.events[i], events[i]):
			t.Fatalf("%s: the whole log replays to another state than the run's", s)
		case !bytes.Equal(ss.dumps[i], fs.dumps[i]):
			t.Fatalf("%s: the start from the snapshot differs from the whole log", s)
		case !slices.Equal(namesOf(sm), namesOf(fm)) || sm.counter != fm.counter || !bytes.Equal(sSnap, fSnap):
			t.Fatalf("%s: names, counter %d and %d, or snapshot differ", s, sm.counter, fm.counter)
		case len(ss.events[i]) >= len(fs.events[i]) || !slices.Equal(ss.events[i], fs.events[i][len(fs.events[i])-len(ss.events[i]):]):
			t.Fatalf("%s: the start from the snapshot replayed %d events, not the last of the whole log's %d", s, len(ss.events[i]), len(fs.events[i]))
		}
	}

	// 1,000 more requests, on random symbols in turn, to each, started on
	// fresh copies: every start reserves more order IDs.
	var first []string
	restarted := now.Load()
	for _, c := range []Config{snap, full} {
		now.Store(restarted)
		if c.DataDir == snap.DataDir {
			c.DataDir = copyDir(t, cfg.DataDir)
		} else {
			c.DataDir = wholeLog(t, cfg.DataDir, twin)
		}
		e, err := New(c)
		if err != nil {
			t.Fatal(err)
		}
		rec := &replyLog{e: e, want: first}
		g := make([]*traffic, n)
		for i := range gens {
			g[i] = gens[i].clone()
		}
		r := rand.New(rand.NewPCG(uint64(n), 1))
		for range 1000 {
			if _, err := g[r.IntN(n)].send(rec, 1); err != nil {
				t.Fatal(err)
			}
		}
		mustClose(t, e)
		if rec.diff != "" {
			t.Fatalf("after the start from the whole log, %s", rec.diff)
		}
		first = rec.got
	}
}

// TestHistoryChangeAtRestart starts from a snapshot taken with a History of
// 50 under 20 and 200. Every order the start knows has the status a whole
// replay under the new History gives. Under 20 it knows every order that
// replay knows; under 200 it knows every open order and the 50 newest
// finished ones, as the run did.
func TestHistoryChangeAtRestart(t *testing.T) {
	twin := t.TempDir()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, History: 50, sealAtSize: true}
	keepIn(&cfg, twin)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newTraffic("A", 0, layout16, 3).send(e, 1500); err != nil {
		t.Fatal(err)
	}
	waitSnapshots(t, e)
	mustClose(t, e)
	whole := wholeLog(t, cfg.DataDir, twin)
	at := func(dir string, history int) *market {
		c := Config{Symbols: cfg.Symbols, DataDir: copyDir(t, dir), History: history}
		return startAndClose(t, c).e.markets[0]
	}
	old := at(whole, 50)
	for _, h := range []int{20, 200} {
		s, f := at(cfg.DataDir, h), at(whole, h)
		if s.book.LastSeq() != f.book.LastSeq() {
			t.Fatalf("History %d: last seq %d, the whole log %d", h, s.book.LastSeq(), f.book.LastSeq())
		}
		for c := uint64(1); c <= f.counter; c++ {
			id := layout16.orderID(c, 0)
			ss, sFound := s.orders.lookup(id)
			fs, fFound := f.orders.lookup(id)
			_, known := old.orders.lookup(id)
			switch {
			case sFound && (!fFound || ss != fs):
				t.Fatalf("History %d: order %d is %+v, the whole log gives %+v, %v", h, id, ss, fs, fFound)
			case !sFound && fFound && (h < 50 || fs.State == StateOpen || known):
				t.Fatalf("History %d: order %d unknown, the whole log knows it", h, id)
			}
		}
	}
}

// TestRestartReplaysOnlyTail: after 2 and after 20 sealed segments of 100
// records each and 37 records more, a start replays those 37 records.
func TestRestartReplaysOnlyTail(t *testing.T) {
	header := len(appendSegHeader(nil, "A", 0, layout16, 1))
	record := len(appendRecord(nil, logRecord{cmd: book.Command{Kind: book.CommandNewOrder}}))
	for _, segs := range []int{2, 20} {
		cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: int64(header + 100*record), sealAtSize: true}
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for i := range segs*100 + 37 {
			// One request at a time, so that every batch holds one record.
			if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, book.Price(1+i%500), 1)); err != nil {
				t.Fatal(err)
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
		files, err := scanDir(cfg.DataDir, cfg.Symbols)
		if err != nil {
			t.Fatal(err)
		}
		if want := uint64(segs * 100); !slices.Equal(files[0].snaps, []uint64{want}) || !slices.Equal(files[0].segs, []uint64{want + 1}) {
			t.Fatalf("%d segments: snapshots %v and segments %v, want %d and %d", segs, files[0].snaps, files[0].segs, want, want+1)
		}
		replayed := 0
		cfg.onReplay = func(string, []book.Event) { replayed++ }
		if e, err = New(cfg); err != nil {
			t.Fatal(err)
		}
		mustClose(t, e)
		if replayed != 37 {
			t.Errorf("%d segments: the start replayed %d records, want 37", segs, replayed)
		}
	}
}

// TestFailedSnapshotKeepsSegments: a snapshot whose file cannot be written
// is reported, keeps every segment and leaves no file behind; the next
// sealed segment brings a snapshot that covers both.
func TestFailedSnapshotKeepsSegments(t *testing.T) {
	type done struct {
		covered uint64
		err     error
	}
	snaps := make(chan done, 10)
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true,
		onSnapshot: func(_ string, covered uint64, err error) { snaps <- done{covered, err} }}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	e.snaps.writeFile = func(string, []byte) error { return errInjected }
	g := newTraffic("A", 0, layout16, 5)
	files := func() symbolFiles {
		t.Helper()
		f, err := scanDir(cfg.DataDir, cfg.Symbols)
		if err != nil {
			t.Fatal(err)
		}
		return f[0]
	}
	for len(files().segs) < 2 {
		if _, err := g.send(e, 1); err != nil {
			t.Fatal(err)
		}
	}
	d := <-snaps
	f := files()
	if !errors.Is(d.err, errInjected) || !errors.Is(e.SnapshotErr("A"), errInjected) || len(f.snaps)+len(f.temps) > 0 || f.segs[0] != 1 {
		t.Fatalf("snapshot %v, SnapshotErr %v, files %+v; want the failure, and the segments only", d.err, e.SnapshotErr("A"), f)
	}
	kept := d.covered // the records of the segments the failure kept

	e.snaps.mu.Lock()
	e.snaps.writeFile = writeFileSync
	e.snaps.mu.Unlock()
	// A snapshot begun before the restore fails once more; the first seal
	// after it brings one that succeeds.
	for start := time.Now(); d.err != nil; {
		if time.Since(start) > 30*time.Second {
			t.Fatalf("no snapshot succeeded in 30s after the restore; the last: %v", d.err)
		}
		if _, err := g.send(e, 1); err != nil {
			t.Fatal(err)
		}
		select {
		case d = <-snaps:
		default:
		}
	}
	waitSnapshots(t, e)
	f = files()
	if e.SnapshotErr("A") != nil || d.covered <= kept || len(f.snaps) != 1 || f.snaps[0] < d.covered || f.segs[0] != f.snaps[0]+1 {
		t.Fatalf("SnapshotErr %v, files %+v, covered %d; want a snapshot past the %d records the failure kept, one snapshot and the segments after it", e.SnapshotErr("A"), f, d.covered, kept)
	}
}

// TestSnapshotCoversMoreRecords: the snapshotter refuses a snapshot that
// covers no more records than the symbol's newest, which would take that
// snapshot's name and then remove it, and changes no file.
func TestSnapshotCoversMoreRecords(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	g := newTraffic("A", 0, layout16, 3)
	covered := func() uint64 {
		e.snaps.mu.Lock()
		defer e.snaps.mu.Unlock()
		return e.snaps.state[0].covered
	}
	for covered() == 0 {
		if _, err := g.send(e, 1); err != nil {
			t.Fatal(err)
		}
		waitSnapshots(t, e)
	}
	c := covered()
	before := dirContents(t, cfg.DataDir)
	if err := e.snaps.take(0, c, nil, c); err == nil {
		t.Errorf("a snapshot of %d records after one of %d was taken, want it refused", c, c)
	}
	if !maps.Equal(before, dirContents(t, cfg.DataDir)) {
		t.Error("the refused snapshot changed the data directory")
	}
}

// steps keeps the steps Config.trace reports, in order.
type steps struct {
	mu   sync.Mutex
	list []string
}

func (s *steps) trace(op, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, op+" "+name)
}

// has says whether op was reported since the last take.
func (s *steps) has(op string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.list, func(step string) bool { return strings.HasPrefix(step, op+" ") })
}

// take returns the steps reported since the last take.
func (s *steps) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.list
	s.list = nil
	return l
}

// TestDurableOrder checks the order of the steps D072 and D074 state: a
// seal fsyncs the sealed segment and the next one before it names the
// next one and fsyncs the directory; the snapshotter fsyncs a snapshot,
// renames it into place and fsyncs the directory before it removes the
// files the snapshot covers; and a start fsyncs the directory before it
// removes the files a failed removal left.
func TestDurableOrder(t *testing.T) {
	var st steps
	var keep atomic.Bool
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Hour, SegmentSize: 1024, sealAtSize: true, trace: st.trace,
		remove: func(path string) error {
			if keep.Load() {
				return errInjected
			}
			return os.Remove(path)
		}}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.take() // the creation of the log and first segment
	dir := filepath.Base(cfg.DataDir)
	seg := func(first uint64) string { return filepath.Base(segPath("", "A", first)) }
	snap := func(covered uint64) string { return filepath.Base(snapPath("", "A", covered)) }
	g := newTraffic("A", 0, layout16, 11)
	// In round 4 the removals fail.
	var sealed, covered uint64
	for round, first := 1, uint64(1); round <= 4; round++ {
		keep.Store(round == 4)
		for !st.has("seal") {
			if _, err := g.send(e, 1); err != nil {
				t.Fatal(err)
			}
		}
		waitSnapshots(t, e)
		got := st.take()
		var next uint64
		for _, step := range got {
			if _, err := fmt.Sscanf(step, "rename A.%016x.seg", &next); err == nil {
				break
			}
		}
		want := []string{"seal " + seg(first), "fsync " + seg(first), "fsync A.next", "rename " + seg(next), "syncdir " + dir,
			"fsync " + snap(next-1) + ".tmp", "rename " + snap(next-1), "syncdir " + dir}
		if round < 4 {
			if covered > 0 {
				want = append(want, "remove "+snap(covered))
			}
			want = append(want, "remove "+seg(first))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("round %d: steps\n%s\nwant\n%s", round, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if round < 4 {
			covered = next - 1
		}
		sealed, first = first, next
	}
	mustClose(t, e)

	// The last snapshot is durable and the files it covers are left.
	keep.Store(false)
	e, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	if got, want := st.take(), []string{"syncdir " + dir, "remove " + seg(sealed), "remove " + snap(covered)}; !slices.Equal(got, want) {
		t.Fatalf("start: steps\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestRemovalTriedAgain: the files a durable snapshot covers that could not
// be removed are tried again at the symbol's next snapshot, and RemovalErr
// shows them while any remain: after a snapshot that removed its own files
// and after one that failed. A snapshot once removals succeed removes them
// (D074).
func TestRemovalTriedAgain(t *testing.T) {
	var st steps
	var mu sync.Mutex
	failing := map[string]bool{} // paths whose removal fails
	failAll := false
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: time.Hour, SegmentSize: 1024, sealAtSize: true, trace: st.trace,
		remove: func(path string) error {
			mu.Lock()
			defer mu.Unlock()
			if failAll || failing[path] {
				failing[path] = true
				return errInjected
			}
			return os.Remove(path)
		}}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	g := newTraffic("A", 0, layout16, 13)
	snapshot := func(fail bool) symbolFiles {
		t.Helper()
		mu.Lock()
		failAll = fail
		mu.Unlock()
		st.take()
		for !st.has("seal") {
			if _, err := g.send(e, 1); err != nil {
				t.Fatal(err)
			}
		}
		waitSnapshots(t, e)
		f, err := scanDir(cfg.DataDir, cfg.Symbols)
		if err != nil {
			t.Fatal(err)
		}
		return f[0]
	}

	snapshot(false)
	if f := snapshot(true); !errors.Is(e.RemovalErr("A"), errInjected) || len(f.snaps) != 2 || len(f.segs) != 2 {
		t.Fatalf("snapshot 2, every removal failing: RemovalErr %v, files %+v; want the failure, two snapshots and two segments", e.RemovalErr("A"), f)
	}
	if f := snapshot(false); e.SnapshotErr("A") != nil || !errors.Is(e.RemovalErr("A"), errInjected) || len(f.snaps) != 2 || len(f.segs) != 2 {
		t.Errorf("snapshot 3, its own files removed: SnapshotErr %v, RemovalErr %v, files %+v; want the failure shown while snapshot 1 and segment 2 remain",
			e.SnapshotErr("A"), e.RemovalErr("A"), f)
	}
	e.snaps.mu.Lock()
	e.snaps.writeFile = func(string, []byte) error { return errInjected }
	e.snaps.mu.Unlock()
	if snapshot(false); !errors.Is(e.SnapshotErr("A"), errInjected) || !errors.Is(e.RemovalErr("A"), errInjected) {
		t.Errorf("snapshot 4, failed: SnapshotErr %v, RemovalErr %v; want both failures", e.SnapshotErr("A"), e.RemovalErr("A"))
	}
	e.snaps.mu.Lock()
	e.snaps.writeFile = writeFileSync
	e.snaps.mu.Unlock()
	mu.Lock()
	clear(failing)
	mu.Unlock()
	if f := snapshot(false); e.SnapshotErr("A") != nil || e.RemovalErr("A") != nil || len(f.snaps) != 1 || len(f.segs) != 1 {
		t.Errorf("snapshot 5, removals succeeding: SnapshotErr %v, RemovalErr %v, files %+v; want one snapshot and the segment after it",
			e.SnapshotErr("A"), e.RemovalErr("A"), f)
	}
}

// writeDir writes files into a new directory and returns it.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestCrashPoints starts the engine on each state a crash can leave while
// it seals a segment, takes a snapshot or upgrades a data directory, and on
// damaged logs. Each start must equal a start that replays every record
// the state holds, and remove the files the crash left, or be refused.
func TestCrashPoints(t *testing.T) {
	// The reference run, which keeps every file its snapshots cover.
	twin := t.TempDir()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true, Clock: func() int64 { return 7 }}
	keepIn(&cfg, twin)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := newTraffic("A", 0, layout16, 9)
	if _, err := g.send(e, 300); err != nil {
		t.Fatal(err)
	}
	waitSnapshots(t, e)
	mustClose(t, e)
	all := dirContents(t, twin)
	for name, b := range dirContents(t, cfg.DataDir) {
		all[name] = b
	}
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	old, err := scanDir(twin, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	segs := slices.Sorted(slices.Values(append(old[0].segs, files[0].segs...)))
	if len(files[0].snaps) != 1 {
		t.Fatalf("snapshots %v, want one", files[0].snaps)
	}
	// The newest snapshot, and an older one with two sealed segments or
	// more between them.
	last := files[0].snaps[0]
	var prev uint64
	var after []uint64 // the segments after the older snapshot
	for _, c := range slices.Backward(old[0].snaps) {
		if k := slices.Index(segs, c+1); k >= 0 && k+2 < len(segs) && segs[k+2] <= last+1 {
			prev, after = c, segs[k:]
			break
		}
	}
	if after == nil {
		t.Fatalf("segments %v, snapshots %v and %d; want an older snapshot two sealed segments before the newest", segs, old[0].snaps, last)
	}
	seg := func(first uint64) string { return segPath("", "A", first) }
	snap := func(covered uint64) string { return snapPath("", "A", covered) }
	// state returns the marker and ids file with the named files.
	state := func(names ...string) map[string]string {
		m := map[string]string{"A.log": all["A.log"], "ids": all["ids"]}
		for _, n := range names {
			m[n] = all[n]
		}
		return m
	}
	segsFrom := func(from []uint64) []string {
		var names []string
		for _, f := range from {
			names = append(names, seg(f))
		}
		return names
	}
	// whole returns every segment up to the one of record upTo, with the
	// marker and ids file and no snapshot.
	whole := func(upTo uint64) map[string]string {
		return state(segsFrom(segs[:slices.Index(segs, upTo)+1])...)
	}
	with := func(m map[string]string, name, b string) map[string]string {
		m = maps.Clone(m)
		m[name] = b
		return m
	}
	cut := func(m map[string]string, name string, n int) map[string]string {
		return with(m, name, m[name][:len(m[name])-n])
	}
	sealed := after[len(after)-2] // the last sealed segment
	full := after[len(after)-1]
	header := string(appendSegHeader(nil, "A", 0, layout16, full))
	beforeRotation := state(append(segsFrom(after[:len(after)-1]), snap(prev))...)
	beforeSnapshot := state(append(segsFrom(after), snap(prev))...)
	end := state(snap(last), seg(full))

	// A data directory whose version 2 logs were renamed to segment 1,
	// before the version 4 logs were written.
	v2 := dirContents(t, filepath.Join("testdata", "logv2"))
	coins := []string{"BTC-USD", "ETH-USD"}
	renamed := maps.Clone(v2)
	for _, s := range coins {
		renamed[segPath("", s, 1)] = renamed[s+".log"]
		delete(renamed, s+".log")
	}
	// The same, linked where the file system makes hard links, and with
	// the first coin's version 4 log written.
	links := map[string]string{segPath("", coins[0], 1): coins[0] + ".log", segPath("", coins[1], 1): coins[1] + ".log"}
	v4 := string(appendHeader(nil, coins[0], 0, layout8))
	oneDone := with(with(v2, coins[0]+".log", v4), segPath("", coins[0], 1), v2[coins[0]+".log"])

	const tmpLog, coveredLog = "removed a temporary file a crash left", "removed the files a snapshot covers"
	const nextNamed, nextRemoved = "named the next segment a crash left", "removed a next segment a crash left"
	next := filepath.Base(nextPath("", "A"))
	for _, tc := range []struct {
		name    string
		symbols []string
		files   map[string]string
		links   map[string]string // hard links to make, to the file named
		want    map[string]string // what a whole replay starts from, nil if refused
		refusal string
		log     string
	}{
		{name: "rotation: crash before the next segment", files: beforeRotation, want: whole(sealed)},
		{name: "rotation: next segment's temporary file partial", files: with(beforeRotation, seg(full)+".tmp", header[:10]), want: whole(sealed), log: tmpLog},
		{name: "rotation: next segment's temporary file whole", files: with(beforeRotation, seg(full)+".tmp", header), want: whole(sealed), log: tmpLog},
		{name: "rotation: next segment renamed, the directory not synced, kept", files: with(beforeRotation, seg(full), header), want: whole(sealed)},
		{name: "rotation: next segment created ahead, empty", files: with(beforeRotation, next, ""), want: whole(sealed), log: nextRemoved},
		{name: "rotation: next segment's header partial", files: with(beforeRotation, next, header[:10]), want: whole(sealed), log: nextRemoved},
		{name: "rotation: next segment's header whole, not named", files: with(beforeRotation, next, header), want: with(whole(sealed), seg(full), header), log: nextNamed},
		{name: "rotation: records in the next segment, not named", files: with(beforeRotation, next, all[seg(full)]), want: whole(full), log: nextNamed},
		{name: "rotation: next segment after a sealed segment's lost tail", files: with(cut(beforeRotation, seg(sealed), recordSize), next, all[seg(full)]), want: cut(whole(sealed), seg(sealed), recordSize), log: nextRemoved},
		{name: "snapshot: temporary file partial", files: with(beforeSnapshot, snap(last)+".tmp", all[snap(last)][:40]), want: whole(full), log: tmpLog},
		{name: "snapshot: temporary file whole", files: with(beforeSnapshot, snap(last)+".tmp", all[snap(last)]), want: whole(full), log: tmpLog},
		{name: "snapshot: renamed, the directory not synced, lost", files: beforeSnapshot, want: whole(full)},
		{name: "snapshot: renamed, the directory not synced, kept", files: with(beforeSnapshot, snap(last), all[snap(last)]), want: whole(full), log: coveredLog},
		{name: "snapshot: covered segments left", files: state(append(segsFrom(after), snap(last))...), want: whole(full), log: coveredLog},
		{name: "snapshot: older snapshot left", files: with(end, snap(prev), all[snap(prev)]), want: whole(full), log: coveredLog},
		{name: "upgrade: first segments linked", symbols: coins, files: v2, links: links, want: v2},
		{name: "upgrade: linked, a version 4 log's temporary file partial", symbols: coins, files: with(v2, "BTC-USD.log.tmp", v4[:5]), links: links, want: v2, log: tmpLog},
		{name: "upgrade: linked, a version 4 log's temporary file whole", symbols: coins, files: with(v2, "BTC-USD.log.tmp", v4), links: links, want: v2, log: tmpLog},
		{name: "upgrade: one version 4 log written, the other linked", symbols: coins, files: oneDone, links: map[string]string{segPath("", coins[1], 1): coins[1] + ".log"}, want: v2},
		{name: "upgrade, no hard links: segment 1 renamed, no version 4 log", symbols: coins, files: renamed, want: v2},
		{name: "upgrade, no hard links: the version 4 log's temporary file left", symbols: coins, files: with(renamed, "BTC-USD.log.tmp", "MECMD"), want: v2, log: tmpLog},
		{name: "log: torn last record", files: cut(end, seg(full), 3), want: cut(whole(full), seg(full), 3)},
		{name: "log: zero tail", files: with(end, seg(full), all[seg(full)]+strings.Repeat("\x00", 30)), want: whole(full)},
		{name: "log: torn sealed segment", files: cut(beforeSnapshot, seg(after[0]), 3), refusal: "another follows"},
		{name: "log: missing middle segment", files: state(append(segsFrom(slices.Delete(slices.Clone(after), 1, 2)), snap(prev))...), refusal: "starts at record"},
		{name: "log: damaged snapshot", files: with(end, snap(last), all[snap(last)][:50]+"\xff"+all[snap(last)][51:]), refusal: "snapshot"},
		{name: "log: no segment after the snapshot", files: state(snap(last)), refusal: "no segment"},
	} {
		symbols := tc.symbols
		if symbols == nil {
			symbols = cfg.Symbols
		}
		var logs lockedBuffer
		got := Config{Symbols: symbols, DataDir: writeDir(t, tc.files), SegmentSize: 1024, Logger: slog.New(slog.NewJSONHandler(&logs, nil))}
		for name, to := range tc.links {
			if err := os.Link(filepath.Join(got.DataDir, to), filepath.Join(got.DataDir, name)); err != nil {
				t.Fatal(err)
			}
		}
		if tc.want == nil {
			e, err := New(got)
			if err == nil {
				mustClose(t, e)
			}
			if !errors.Is(err, ErrCorruptLog) || !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("%s: New err = %v, want ErrCorruptLog mentioning %q", tc.name, err, tc.refusal)
			}
			continue
		}
		s := startAndClose(t, got)
		w := startAndClose(t, Config{Symbols: symbols, DataDir: writeDir(t, tc.want), SegmentSize: 1024})
		if !slices.EqualFunc(s.dumps, w.dumps, bytes.Equal) {
			t.Errorf("%s: the start differs from a whole replay", tc.name)
		}
		for i := range symbols {
			if a, b := namesOf(s.e.markets[i]), namesOf(w.e.markets[i]); !slices.Equal(a, b) {
				t.Errorf("%s: client_id names %v, a whole replay %v", tc.name, a, b)
			}
		}
		left, err := scanDir(got.DataDir, symbols)
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range left {
			if len(f.temps) > 0 || f.next || len(f.snaps) > 1 || (len(f.snaps) == 1 && f.segs[0] != f.snaps[0]+1) {
				t.Errorf("%s: left %+v, want no temporary or next file and nothing a snapshot covers", tc.name, f)
			}
			if h, err := readHeaderFile(logPath(got.DataDir, symbols[i]), symbols[i], i); err != nil || h.version != logVersion || linked(got.DataDir, symbols[i], f) {
				t.Errorf("%s: %s's log: version %d, %v, the same file as segment 1 %v; want version %d and a file of its own", tc.name, symbols[i], h.version, err, linked(got.DataDir, symbols[i], f), logVersion)
			}
		}
		if tc.log != "" && !strings.Contains(logs.String(), tc.log) {
			t.Errorf("%s: logs %s, want %q", tc.name, logs.String(), tc.log)
		}
	}
}
