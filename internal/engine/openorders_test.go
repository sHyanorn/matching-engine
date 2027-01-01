package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/sHyanorn/matching-engine/book"
)

// TestOpenListMatchesModel adds and removes orders at random, in phases that
// grow and shrink the list, and compares pages from random places with a
// plain slice. The orders are used again, as the tracker does.
func TestOpenListMatchesModel(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 0x09e4))
	var l openList
	var model, free []*openOrder
	seq := uint64(0)
	for step := range 20_000 {
		if grow := step/2000%2 == 0; len(model) == 0 || r.IntN(10) < map[bool]int{true: 6, false: 3}[grow] {
			seq += 1 + uint64(r.IntN(3))
			o := new(openOrder)
			if n := len(free); n > 0 {
				o, free = free[n-1], free[:n-1]
			}
			o.OrderStatus = OrderStatus{Order: book.Order{ID: book.OrderID(seq), RestedSeq: seq}}
			l.add(o)
			model = append(model, o)
		} else {
			i := r.IntN(len(model))
			l.remove(model[i])
			free = append(free, model[i])
			model = slices.Delete(model, i, i+1)
		}
		if step%7 != 0 {
			continue
		}
		after, n := uint64(r.IntN(int(seq)+2)), 1+r.IntN(100)
		page, more := l.page(make([]OrderStatus, 0, n), after, math.MaxUint64)
		var want []OrderStatus
		for _, o := range model {
			if o.RestedSeq > after {
				want = append(want, o.OrderStatus)
			}
		}
		if more != (len(want) > n) || !slices.Equal(page, want[:min(n, len(want))]) {
			t.Fatalf("step %d: page after %d of %d orders: %d, more %v; want %d of %d", step, after, n, len(page), more, min(n, len(want)), len(want))
		}
		empty := 0
		for i, r := range l.blocks {
			if r.block == nil {
				empty++
			} else if (r.block.live == 0 && i < len(l.blocks)-1) || r.block.first != r.first {
				t.Fatalf("step %d: block %d of %d holds %d orders and begins at %d, listed at %d", step, i, len(l.blocks), r.block.live, r.block.first, r.first)
			}
		}
		if empty != l.empty || 2*empty > len(l.blocks) {
			t.Fatalf("step %d: %d of %d blocks are empty, counted %d; want at most half", step, empty, len(l.blocks), l.empty)
		}
	}
}

// openPages reads the whole list of account in pages of limit.
func openPages(t *testing.T, e *Engine, account Account, symbol string, limit int, between func()) []OrderStatus {
	t.Helper()
	var all []OrderStatus
	afterSymbol, afterSeq := "", uint64(0)
	for {
		page, more, err := e.OpenOrders(context.Background(), account, symbol, afterSymbol, afterSeq, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) > limit || (more && len(page) == 0) {
			t.Fatalf("a page of %d orders, more %v, under a limit of %d", len(page), more, limit)
		}
		all = append(all, page...)
		if !more {
			return all
		}
		last := page[len(page)-1]
		afterSymbol, afterSeq = last.Symbol, last.RestedSeq
		if between != nil {
			between()
		}
	}
}

// TestOpenOrders reads the open orders of two accounts over three symbols,
// after random traffic with trades and cancels and again after a start from
// snapshots: they are exactly the orders the engine knows as open, in the
// order they came to rest, and add up to the book.
func TestOpenOrders(t *testing.T) {
	ctx := context.Background()
	cfg := Config{Symbols: []string{"A", "B", "C"}, DataDir: t.TempDir(), SegmentSize: 8 << 10}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(3, 1))
	var ids []book.OrderID
	for range 3000 {
		if len(ids) > 0 && r.IntN(4) == 0 {
			id := ids[r.IntN(len(ids))]
			for a := range Account(2) {
				if _, err := e.CancelOrder(ctx, 1+a, id); err != nil && !errors.Is(err, ErrOrderFinished) && !errors.Is(err, ErrUnknownOrder) {
					t.Fatal(err)
				}
			}
			continue
		}
		o := limitOrder(cfg.Symbols[r.IntN(3)], book.Side(1+r.IntN(2)), book.Price(95+r.IntN(11)), book.Qty(1+r.IntN(9)))
		o.Account = Account(1 + r.IntN(2))
		if r.IntN(2) == 0 { // most of these rest
			o.Price = map[book.Side]book.Price{book.Buy: 50, book.Sell: 150}[o.Side]
		}
		res, err := e.PlaceOrder(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.OrderID)
	}
	check := func() {
		t.Helper()
		for _, symbol := range []string{"", "A", "B", "C"} {
			for a := range Account(3) {
				var want []OrderStatus
				for _, id := range ids {
					if st, ok, err := e.Order(ctx, id); err != nil {
						t.Fatal(err)
					} else if ok && st.State == StateOpen && st.Account() == a && (symbol == "" || st.Symbol == symbol) {
						want = append(want, st)
					}
				}
				slices.SortFunc(want, func(x, y OrderStatus) int {
					if x.Symbol != y.Symbol {
						return slices.Index(cfg.Symbols, x.Symbol) - slices.Index(cfg.Symbols, y.Symbol)
					}
					return int(x.RestedSeq) - int(y.RestedSeq)
				})
				for _, limit := range []int{1, 7, 10_000} {
					if got := openPages(t, e, a, symbol, limit, nil); !slices.Equal(got, want) {
						t.Fatalf("account %d, symbol %q, pages of %d: %d orders, want %d", a, symbol, limit, len(got), len(want))
					}
				}
				if a > 0 && symbol == "" && len(want) < 100 {
					t.Fatalf("account %d has %d open orders, want some hundreds", a, len(want))
				}
			}
		}
		for _, s := range cfg.Symbols {
			sums := map[string]book.Qty{}
			for a := range Account(3) {
				for _, o := range openPages(t, e, a, s, 100, nil) {
					sums[fmt.Sprint(o.Side, o.Price)] += o.Remaining
				}
			}
			d, err := e.Depth(ctx, s, 1000)
			if err != nil {
				t.Fatal(err)
			}
			for side, levels := range map[book.Side][]book.Level{book.Buy: d.Bids, book.Sell: d.Asks} {
				for _, l := range levels {
					if k := fmt.Sprint(side, l.Price); sums[k] != l.Qty {
						t.Errorf("%s: %s holds %d in the book, %d in the lists", s, k, l.Qty, sums[k])
					}
				}
			}
			if len(sums) != len(d.Bids)+len(d.Asks) {
				t.Errorf("%s: orders on %d levels, the book has %d", s, len(sums), len(d.Bids)+len(d.Asks))
			}
		}
	}
	check()
	waitSnapshots(t, e)
	mustClose(t, e)
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	if len(files[0].snaps) == 0 {
		t.Fatal("no snapshot was taken")
	}
	e = newTestEngine(t, cfg)
	check()
}

// TestOpenOrdersWhileTheyChange: orders that stay open are listed exactly
// once while others, the last one of a page among them, finish between the
// pages.
func TestOpenOrdersWhileTheyChange(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}})
	place := func(symbol string) book.OrderID {
		o := limitOrder(symbol, book.Buy, 100, 1)
		o.Account = 1
		res, err := e.PlaceOrder(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		return res.OrderID
	}
	var ids []book.OrderID
	for i := range 400 {
		ids = append(ids, place([]string{"A", "B"}[i/200]))
	}
	canceled := map[book.OrderID]bool{}
	next := 9 // the last order of the first page
	got := openPages(t, e, 1, "", 10, func() {
		for _, i := range []int{next, next - 3, next + 4} {
			if i < len(ids) && !canceled[ids[i]] {
				if _, err := e.CancelOrder(ctx, 1, ids[i]); err != nil {
					t.Fatal(err)
				}
				canceled[ids[i]] = true
			}
		}
		next += 10
		place("A")
	})
	seen := map[book.OrderID]int{}
	for _, o := range got {
		seen[o.ID]++
	}
	for _, id := range ids {
		if n := seen[id]; n > 1 || (n == 0 && !canceled[id]) {
			t.Errorf("order %d, canceled %v, is listed %d times", id, canceled[id], n)
		}
	}
}

func TestOpenOrdersUnknownSymbol(t *testing.T) {
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}})
	for _, tc := range []struct{ symbol, after string }{{"Z", ""}, {"", "Z"}, {"A", "B"}} {
		if _, _, err := e.OpenOrders(context.Background(), 1, tc.symbol, tc.after, 1, 10); !errors.Is(err, ErrUnknownSymbol) {
			t.Errorf("symbol %q after %q: %v, want ErrUnknownSymbol", tc.symbol, tc.after, err)
		}
	}
}

// BenchmarkOpenOrders reads one page at a random place of an account's
// 100,000 open orders on one symbol, placed at random prices. ns/op is the
// whole call, held-ns/op the part of it that the symbol's goroutine spends
// on the page, in which it matches nothing.
func BenchmarkOpenOrders(b *testing.B) {
	const open = 100_000
	ctx := context.Background()
	e, err := New(Config{Symbols: []string{"A"}, DataDir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = e.Close() })
	r := rand.New(rand.NewPCG(1, 2))
	var last uint64
	for range open {
		res, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, book.Price(1+r.IntN(1000)), 1))
		if err != nil {
			b.Fatal(err)
		}
		last = res.Status.RestedSeq
	}
	for _, limit := range []int{100, 1000} {
		b.Run(fmt.Sprintf("limit=%d", limit), func(b *testing.B) {
			m, held := e.markets[0], time.Duration(0)
			for range b.N {
				after := uint64(r.Int64N(int64(last)))
				room := make([]OrderStatus, 0, limit)
				took, err := read(ctx, e, m, func() time.Duration {
					start := time.Now()
					m.orders.accounts[0].page(room, after, math.MaxUint64)
					return time.Since(start)
				})
				if err != nil {
					b.Fatal(err)
				}
				held += took
			}
			b.ReportMetric(float64(held.Nanoseconds())/float64(b.N), "held-ns/op")
		})
	}
}

// An openOrder is read and written with every order, so it must not spill
// into a third cache line.
func TestOpenOrderFitsTwoCacheLines(t *testing.T) {
	if n := unsafe.Sizeof(openOrder{}); n > 128 {
		t.Errorf("an openOrder takes %d bytes, want 128 at most", n)
	}
}
