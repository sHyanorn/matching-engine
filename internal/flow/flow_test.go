package flow

import (
	"math"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

func TestFlowIsReproducible(t *testing.T) {
	a, b := New(7, 5), New(7, 5)
	for i := range 10_000 {
		if x, y := a.Next(), b.Next(); x != y {
			t.Fatalf("op %d: %+v and %+v from the same seed", i, x, y)
		}
	}
	a, b = New(7, 5), New(8, 5)
	same := true
	for range 10 {
		same = same && a.Next() == b.Next()
	}
	if same {
		t.Error("seeds 7 and 8 give the same first 10 ops")
	}
}

func TestFlowShape(t *testing.T) {
	const n, sd = 200_000, 50
	g := New(1, sd)
	var cancels, orders, buys int
	var sum, sumSq float64
	for range n {
		op := g.Next()
		if op.Cancel {
			cancels++
			if op.Order < 1 || op.Order > orders {
				t.Fatalf("cancel of order %d after %d orders", op.Order, orders)
			}
			continue
		}
		orders++
		if op.Order != orders {
			t.Fatalf("order numbered %d, want %d", op.Order, orders)
		}
		if op.Qty < 1 || op.Qty > 100 {
			t.Fatalf("qty %d, want 1 to 100", op.Qty)
		}
		off := float64(op.Price - Mid)
		if op.Buy {
			buys++
			off += 2
		} else {
			off -= 2
		}
		sum += off
		sumSq += off * off
	}
	if r := float64(cancels) / n; math.Abs(r-0.3) > 0.01 {
		t.Errorf("cancel share %.3f, want about 0.30", r)
	}
	if r := float64(buys) / float64(orders); math.Abs(r-0.5) > 0.01 {
		t.Errorf("buy share %.3f, want about 0.50", r)
	}
	mean := sum / float64(orders)
	if s := math.Sqrt(sumSq/float64(orders) - mean*mean); math.Abs(mean) > 1 || math.Abs(s-sd)/sd > 0.02 {
		t.Errorf("price offset mean %.2f sd %.2f, want about 0 and %d", mean, s, sd)
	}
}

// flowBook is a book.Book that the flow's ops are applied to, order number
// n as order ID n, for Capped to read.
type flowBook struct {
	b  *book.Book
	ts int64
}

func (f *flowBook) Resting() int {
	n := 0
	for _, s := range []book.Side{book.Buy, book.Sell} {
		for _, l := range f.b.Depth(s, 1<<30, nil) {
			n += int(l.Orders)
		}
	}
	return n
}

func (f *flowBook) Rests(order int) bool {
	_, ok := f.b.Order(book.OrderID(order))
	return ok
}

// apply applies op as the engine would: a cancel of an order that does not
// rest is logged and never applied (D061).
func (f *flowBook) apply(op Op) {
	f.ts++
	c := book.Command{Kind: book.CommandCancel, OrderID: book.OrderID(op.Order), Timestamp: f.ts}
	if !op.Cancel {
		c.Kind, c.Side, c.Type, c.TIF = book.CommandNewOrder, book.Sell, book.Limit, book.GTC
		if op.Buy {
			c.Side = book.Buy
		}
		c.Price, c.Qty = book.Price(op.Price), book.Qty(op.Qty)
	} else if !f.Rests(op.Order) {
		return
	}
	f.b.Apply(c, nil)
}

// TestCappedFlow checks that Capped holds the book at its cap once the flow
// reaches it, each time by canceling the order that rested first, and that
// its other ops are the flow's own, in order.
func TestCappedFlow(t *testing.T) {
	const n, limit = 30_000, 500
	fb := &flowBook{b: book.New()}
	c := NewCapped(1, 5, limit, fb)
	plain := New(1, 5)
	atCap := 0
	for i := range n {
		var oldest book.Order // the resting order with the lowest RestedSeq
		full := fb.Resting() >= limit
		if full {
			for _, o := range fb.b.Orders(nil) {
				if oldest.ID == 0 || o.RestedSeq < oldest.RestedSeq {
					oldest = o
				}
			}
		}
		op := c.Next()
		if full {
			atCap++
			if !op.Cancel || op.Order != int(oldest.ID) {
				t.Fatalf("op %d at the cap: %+v, want a cancel of order %d, which rested first", i, op, oldest.ID)
			}
		} else if want := plain.Next(); op != want {
			t.Fatalf("op %d below the cap: %+v, want the flow's %+v", i, op, want)
		}
		fb.apply(op)
		if r := fb.Resting(); r > limit {
			t.Fatalf("op %d: %d orders rest, above the cap of %d", i, r, limit)
		}
	}
	if atCap < n/10 || fb.Resting() < limit*9/10 {
		t.Fatalf("%d of %d ops at the cap, %d orders resting at the end; want the book held near %d", atCap, n, fb.Resting(), limit)
	}
	t.Logf("%d of %d ops at the cap", atCap, n)
}
