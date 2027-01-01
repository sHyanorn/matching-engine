package engine

import (
	"fmt"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// TestDefaultsKeepTotals checks that the default queue and history of a
// symbol are those of v0.1.0 up to 256 symbols, and above that split the
// totals of 256 symbols among them (D067).
func TestDefaultsKeepTotals(t *testing.T) {
	for _, c := range []struct{ symbols, queue, history int }{
		{1, 4096, 100_000},
		{256, 4096, 100_000},
		{257, 4080, 99_610},
		{10_000, 104, 2560},
		{MaxSymbols, 16, 390},
	} {
		if q, h := defaultQueueSize(c.symbols), defaultHistory(c.symbols); q != c.queue || h != c.history {
			t.Errorf("%d symbols: queue %d, history %d; want %d, %d", c.symbols, q, h, c.queue, c.history)
		}
	}
	symbols := make([]string, 300)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%d", i)
	}
	e := newTestEngine(t, Config{Symbols: symbols})
	if got, want := cap(e.markets[0].in), 1<<20/300; got != want {
		t.Errorf("300 symbols: queue capacity %d, want %d", got, want)
	}
	if got, want := e.markets[0].orders.finished.limit, 25_600_000/300; got != want {
		t.Errorf("300 symbols: history %d, want %d", got, want)
	}
}

// TestFirstHistoryDividedAmongSymbols checks that one symbol has its whole
// default history from the start, that the first blocks of a few symbols
// hold no more than that together, and that a symbol among many starts
// with none (D067).
func TestFirstHistoryDividedAmongSymbols(t *testing.T) {
	for _, c := range []struct{ symbols, want int }{{1, 100_000}, {4, 25_000}, {97, 1030}, {98, 0}, {10_000, 0}} {
		tr := newOrderTracker("A", defaultHistory(c.symbols), firstHistory(c.symbols))
		if got := cap(tr.finished.ring); got != c.want {
			t.Errorf("%d symbols: room for %d finished orders at the start, want %d", c.symbols, got, c.want)
		}
	}
	if tr := newOrderTracker("A", 3000, firstHistory(1)); cap(tr.finished.ring) != 3000 {
		t.Errorf("history 3000: room for %d finished orders at the start, want 3000", cap(tr.finished.ring))
	}
}

// TestHistoryGrowsAsOrdersFinish checks that a symbol among many takes no
// memory for finished orders until it has some, then grows by doubling up
// to its limit (D067).
func TestHistoryGrowsAsOrdersFinish(t *testing.T) {
	tr := newOrderTracker("A", 3000, historyBlock)
	if cap(tr.finished.ring) != 0 {
		t.Fatalf("new symbol: history capacity %d, want 0", cap(tr.finished.ring))
	}
	wantCap := map[int]int{1: 1024, 1024: 1024, 1025: 2048, 2049: 3000, 3000: 3000, 5000: 3000}
	for n := 1; n <= 5000; n++ {
		tr.finish(&openOrder{OrderStatus: OrderStatus{ID: book.OrderID(n)}}, ending{})
		if want, ok := wantCap[n]; ok && cap(tr.finished.ring) != want {
			t.Errorf("after %d finished orders: capacity %d, want %d", n, cap(tr.finished.ring), want)
		}
	}
	if _, ok := tr.lookup(2000); ok {
		t.Error("order 2000 of 5000 is remembered with a history of 3000")
	}
	if s, ok := tr.lookup(2001); !ok || s.ID != 2001 {
		t.Errorf("order 2001 of 5000: %+v, %v; want it remembered", s, ok)
	}
}
