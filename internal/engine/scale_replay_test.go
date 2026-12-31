package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

var scaleSymbols = flag.Int("scale-symbols", 300, "symbols in TestScaleReplay")

// namedOrder is the order that scaleTraffic sends symbol sym, at index i,
// last: it rests, named by a client_id of sym's owner.
func namedOrder(sym string, i int) NewOrder {
	return NewOrder{Account: Account(1 + i%5), Symbol: sym, ClientID: fmt.Sprintf("n-%d", i),
		Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 900, Qty: 1}
}

// scaleTraffic sends symbol sym, at index i, a fixed mix of every order
// type, invalid orders, and cancels by the owner and by another account,
// and checks that a cancel by ID reaches sym; then namedOrder. It returns
// the results of the commands that reached the book, namedOrder's last.
func scaleTraffic(e *Engine, sym string, i int) ([]Result, error) {
	ctx := context.Background()
	r := rand.New(rand.NewPCG(uint64(i), 0x5ca1e))
	owner, stranger := Account(1+i%5), Account(100+i%5)
	var results []Result
	var resting []book.OrderID // owner's orders that rested
	var finished []book.OrderID
	place := func(acct Account, o NewOrder) error {
		o.Account, o.Symbol = acct, sym
		res, err := e.PlaceOrder(ctx, o)
		var inv *InvalidError
		switch {
		case errors.As(err, &inv):
			return nil // answered without reaching the book
		case err != nil:
			return fmt.Errorf("%s: order %+v: %w", sym, o, err)
		}
		results = append(results, res)
		if acct == owner && res.Status.State == StateOpen {
			resting = append(resting, res.OrderID)
		} else if acct == owner {
			finished = append(finished, res.OrderID)
		}
		return nil
	}
	limit := func(s book.Side, p, q int, tif book.TIF) NewOrder {
		return NewOrder{Side: s, Type: book.Limit, TIF: tif, Price: book.Price(p), Qty: book.Qty(q)}
	}
	var orders []func() error
	for k := range 12 { // resting levels on both sides, from both accounts
		acct := owner
		if k%3 == 2 {
			acct = stranger
		}
		o := limit(book.Buy, 990-r.IntN(6), 1+r.IntN(9), book.GTC)
		if k%2 == 1 {
			o = limit(book.Sell, 1010+r.IntN(6), 1+r.IntN(9), book.GTC)
		}
		if k%4 == 0 {
			o.ClientID = fmt.Sprintf("c-%d-%d", i, k)
		}
		orders = append(orders, func() error { return place(acct, o) })
	}
	for _, o := range []struct {
		acct Account
		o    NewOrder
	}{
		{stranger, limit(book.Buy, 1012, 4+r.IntN(8), book.GTC)}, // trades, may rest
		{owner, limit(book.Sell, 988, 2+r.IntN(8), book.IOC)},    // trades, the rest canceled
		{stranger, limit(book.Buy, 1015, 1000, book.FOK)},        // unfillable
		{owner, limit(book.Sell, 985, 1, book.FOK)},              // fills
		{stranger, NewOrder{Side: book.Buy, Type: book.Market, TIF: book.IOC, Qty: 3}},
		{owner, NewOrder{Side: book.Sell, Type: book.Market, TIF: book.FOK, Qty: 1}},
		{owner, limit(book.Buy, 990, 0, book.GTC)}, // invalid: no quantity
		{owner, limit(book.Sell, 1011, 5+r.IntN(5), book.GTC)},
	} {
		orders = append(orders, func() error { return place(o.acct, o.o) })
	}
	for _, f := range orders {
		if err := f(); err != nil {
			return results, err
		}
	}
	// Cancels: another account's is refused, the owner's goes through and
	// reaches this symbol by the ID alone, and a finished order's is
	// answered as finished.
	for k, id := range resting {
		if k%2 == 0 {
			if _, err := e.CancelOrder(ctx, stranger, id); !errors.Is(err, ErrUnknownOrder) {
				return results, fmt.Errorf("%s: cancel of order %d by another account: %w, want ErrUnknownOrder", sym, id, err)
			}
		}
		if k%3 == 2 {
			continue // some stay to the end
		}
		res, err := e.CancelOrder(ctx, owner, id)
		if errors.Is(err, ErrOrderFinished) {
			continue // traded away since
		}
		if err != nil || res.Status.Symbol != sym || res.Status.State != StateCanceled {
			return results, fmt.Errorf("%s: owner's cancel of order %d: %+v, %w; want it canceled on %s", sym, id, res.Status, err, sym)
		}
		results = append(results, res)
	}
	if len(finished) > 0 {
		if _, err := e.CancelOrder(ctx, owner, finished[0]); !errors.Is(err, ErrOrderFinished) {
			return results, fmt.Errorf("%s: cancel of finished order %d: %w, want ErrOrderFinished", sym, finished[0], err)
		}
	}
	res, err := e.PlaceOrder(ctx, namedOrder(sym, i))
	if err != nil || res.Status.State != StateOpen {
		return results, fmt.Errorf("%s: named order: %v, %w; want it resting", sym, res.Status.State, err)
	}
	return append(results, res), nil
}

// dumpMarket encodes the state of m in fixed binary: the book's last Seq,
// its levels, its resting orders in queue order, the statuses of the open
// orders, the history of finished ones, the accounts' own events and the recent trades. Call it only while no goroutine
// runs m.
func dumpMarket(m *market) []byte {
	b := binary.LittleEndian.AppendUint64(nil, m.book.LastSeq())
	b = fmt.Append(b, m.book.LastPrice(), m.orders.parked)
	b = fmt.Append(b, m.halted.Load())
	for _, a := range slices.Sorted(maps.Keys(m.orders.accounts)) {
		if n := m.orders.accounts[a].parked; n != 0 {
			b = fmt.Append(b, a, n)
		}
	}
	for _, s := range []book.Side{book.Buy, book.Sell} {
		levels := m.book.Depth(s, 1<<30, nil)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(levels)))
		for _, l := range levels {
			b = binary.LittleEndian.AppendUint64(b, uint64(l.Price))
			b = binary.LittleEndian.AppendUint64(b, uint64(l.Qty))
			b = binary.LittleEndian.AppendUint32(b, l.Orders)
		}
	}
	// Resting and parked orders sorted by side, best price first, then RestedSeq,
	// which CheckInvariants holds to increase from head to tail.
	var resting []book.Order
	for id := range m.orders.open {
		if o, ok := m.book.Order(id); ok {
			resting = append(resting, o)
		}
	}
	slices.SortFunc(resting, func(a, c book.Order) int {
		if a.Side != c.Side {
			return cmp.Compare(a.Side, c.Side)
		}
		if a.Price != c.Price {
			if a.Side == book.Buy {
				return cmp.Compare(c.Price, a.Price)
			}
			return cmp.Compare(a.Price, c.Price)
		}
		return cmp.Compare(a.RestedSeq, c.RestedSeq)
	})
	b = binary.LittleEndian.AppendUint32(b, uint32(len(resting)))
	for _, o := range resting {
		b = appendOrder(b, o)
	}
	open := slices.Sorted(maps.Keys(m.orders.open))
	b = binary.LittleEndian.AppendUint32(b, uint32(len(open)))
	for _, id := range open {
		b = appendStatus(b, m.orders.open[id].OrderStatus)
	}
	t := m.orders
	b = binary.LittleEndian.AppendUint32(b, uint32(len(t.ring)))
	b = binary.LittleEndian.AppendUint32(b, uint32(cap(t.ring)))
	b = binary.LittleEndian.AppendUint32(b, uint32(t.next))
	for _, s := range t.ring {
		b = appendStatus(b, s)
	}
	b = fmt.Append(b, t.refused) // in the order of the keys
	b = binary.LittleEndian.AppendUint64(b, uint64(m.names.now))
	b = binary.LittleEndian.AppendUint64(b, m.tape.last)
	b = binary.LittleEndian.AppendUint32(b, uint32(cap(m.tape.ring)))
	b = m.appendOwn(b)
	return fmt.Append(b, slices.Concat(m.tape.ring[m.tape.next:], m.tape.ring[:m.tape.next]))
}

func appendOrder(b []byte, o book.Order) []byte {
	b = append(b, byte(o.Side), byte(o.Type), byte(o.TIF))
	for _, v := range []uint64{uint64(o.ID), uint64(o.Owner), uint64(o.Price), uint64(o.Qty), uint64(o.Filled), uint64(o.Remaining), uint64(o.Timestamp), o.RestedSeq, uint64(o.StopPrice)} {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	return b
}

func appendStatus(b []byte, s OrderStatus) []byte {
	b = appendOrder(b, s.Order)
	b = binary.LittleEndian.AppendUint32(b, s.Owner)
	b = binary.LittleEndian.AppendUint32(b, s.Amends)
	b = appendBool(b, s.AmendRefused)
	b = appendBool(b, s.Triggered)
	b = append(b, byte(len(s.Symbol)))
	b = append(b, s.Symbol...)
	b = append(b, byte(len(s.ClientID)))
	b = append(b, s.ClientID...)
	return append(b, byte(s.State), byte(s.Reason))
}

// scaleState is what TestScaleReplay compares between a run and a replay.
type scaleState struct {
	dumps  [][]byte
	events [][]book.Event
	logs   [][]byte
}

// closeAndDump closes e and returns every symbol's dump and log, with the
// events given; the book invariants must hold.
func closeAndDump(t *testing.T, e *Engine, dir string, events [][]book.Event) scaleState {
	t.Helper()
	mustClose(t, e)
	st := scaleState{events: events, logs: dirLogs(t, dir, e.Symbols())}
	for _, m := range e.markets {
		if err := m.book.CheckInvariants(); err != nil {
			t.Errorf("%s: %v", m.symbol, err)
		}
		st.dumps = append(st.dumps, dumpMarket(m))
	}
	return st
}

// dirLogs returns the log of each of symbols in dir: its log file, then
// each segment in order.
func dirLogs(t *testing.T, dir string, symbols []string) [][]byte {
	t.Helper()
	files, err := scanDir(dir, symbols)
	if err != nil {
		t.Fatal(err)
	}
	logs := make([][]byte, len(symbols))
	for i, s := range symbols {
		for _, path := range append([]string{logPath(dir, s)}, segPaths(dir, s, files[i].segs)...) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			logs[i] = append(logs[i], b...)
		}
	}
	return logs
}

// replayScale starts an engine on dir, which replays its logs, and closes
// it again without a command.
func replayScale(t *testing.T, cfg Config) scaleState {
	t.Helper()
	index := make(map[string]int, len(cfg.Symbols))
	for i, s := range cfg.Symbols {
		index[s] = i
	}
	events := make([][]book.Event, len(cfg.Symbols))
	cfg.onReplay = func(s string, evs []book.Event) { events[index[s]] = append(events[index[s]], evs...) }
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return closeAndDump(t, e, cfg.DataDir, events)
}

// differing returns the symbols whose dump, events or log differ.
func differing(symbols []string, a, b scaleState) []string {
	var diff []string
	for i, s := range symbols {
		if !bytes.Equal(a.dumps[i], b.dumps[i]) || !slices.Equal(a.events[i], b.events[i]) || !bytes.Equal(a.logs[i], b.logs[i]) {
			diff = append(diff, s)
		}
	}
	return diff
}

// forEachSymbol calls f for each of n symbol indexes, from 32 goroutines.
func forEachSymbol(n int, f func(i int)) {
	var wg sync.WaitGroup
	work := make(chan int)
	for range 32 {
		wg.Go(func() {
			for i := range work {
				f(i)
			}
		})
	}
	for i := range n {
		work <- i
	}
	close(work)
	wg.Wait()
}

// TestScaleReplay runs every order type and cancels by owners and others
// on many symbols (300 by default, -scale-symbols to change), then checks
// that after a restart each symbol's order named by a client_id is placed
// once (D063), and that two replays of the logs give every symbol's state
// byte for byte, its events and its log unchanged. As a control, a record
// rewritten with a valid checksum in one symbol's log shows in that symbol
// alone.
func TestScaleReplay(t *testing.T) {
	n := *scaleSymbols
	symbols := make([]string, n)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%05d", i)
	}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir()}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	events := make([][]book.Event, n)
	named := make([]book.OrderID, n)
	forEachSymbol(n, func(i int) {
		results, err := scaleTraffic(e, symbols[i], i)
		if err != nil {
			t.Error(err)
			return
		}
		events[i] = stream(t, results)
		named[i] = results[len(results)-1].OrderID
	})
	if t.Failed() {
		mustClose(t, e)
		t.FailNow()
	}
	live := closeAndDump(t, e, cfg.DataDir, events)
	kinds := map[book.EventKind]int{}
	for _, evs := range events {
		for _, ev := range evs {
			kinds[ev.Kind]++
		}
	}
	for _, k := range []book.EventKind{book.EventAccepted, book.EventRejected, book.EventTrade, book.EventRested, book.EventCanceled} {
		if kinds[k] < n {
			t.Fatalf("%d %v events over %d symbols, want at least one per symbol: the traffic misses a case", kinds[k], k, n)
		}
	}

	// After a restart a retry of each named order gets its ID and no
	// events; the name with another quantity or on another symbol is
	// refused. None is logged, as the replays below check.
	ctx := context.Background()
	if e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	forEachSymbol(n, func(i int) {
		o := namedOrder(symbols[i], i)
		if r, err := e.PlaceOrder(ctx, o); err != nil || r.OrderID != named[i] || len(r.Events) != 0 || r.Status.State != StateOpen {
			t.Errorf("%s: retry = order %d %v with %d events, %v; want order %d open with none", symbols[i], r.OrderID, r.Status.State, len(r.Events), err, named[i])
		}
		o.Qty++
		if _, err := e.PlaceOrder(ctx, o); !errors.Is(err, ErrClientIDReused) {
			t.Errorf("%s: the name with another qty: %v, want ErrClientIDReused", symbols[i], err)
		}
		o = namedOrder(symbols[(i+1)%n], i)
		if _, err := e.PlaceOrder(ctx, o); !errors.Is(err, ErrClientIDReused) {
			t.Errorf("%s: the name on %s: %v, want ErrClientIDReused", symbols[i], o.Symbol, err)
		}
	})
	mustClose(t, e)
	if t.Failed() {
		t.FailNow()
	}

	for run := 1; run <= 2; run++ {
		if diff := differing(symbols, live, replayScale(t, cfg)); len(diff) > 0 {
			t.Fatalf("replay %d differs from the run on %d symbols, the first %s", run, len(diff), diff[0])
		}
	}

	// The control: rewrite the first record of one symbol's log with a
	// larger quantity and a valid checksum, in a copy of the directory.
	k := n / 2
	dir := t.TempDir()
	for name, b := range dirContents(t, cfg.DataDir) {
		if name == segPath("", symbols[k], 1) {
			b = string(rewriteFirstQty(t, []byte(b), len(appendSegHeader(nil, symbols[k], k, layout16, 1))))
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctl := cfg
	ctl.DataDir = dir
	got := replayScale(t, ctl)
	got.logs = live.logs // the rewritten log differs by construction
	if diff := differing(symbols, live, got); !slices.Equal(diff, []string{symbols[k]}) {
		t.Fatalf("a rewritten record of %s: replay differs on %v, want %s alone", symbols[k], diff, symbols[k])
	}
}

// rewriteFirstQty adds 1 to the quantity of the record that starts at off
// in log, recomputes its checksum and returns log.
func rewriteFirstQty(t *testing.T, log []byte, off int) []byte {
	t.Helper()
	n := int(binary.LittleEndian.Uint32(log[off:]))
	payload := log[off+4 : off+4+n]
	const qtyAt = 4 + 8 + 8 // after the enums, the order ID and the price
	binary.LittleEndian.PutUint64(payload[qtyAt:], binary.LittleEndian.Uint64(payload[qtyAt:])+1)
	binary.LittleEndian.PutUint32(log[off+4+n:], crc32.Checksum(payload, castagnoli))
	return log
}
