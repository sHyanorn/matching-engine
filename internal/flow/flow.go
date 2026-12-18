// Package flow generates the reproducible order flow of SPEC §9: GTC limit
// orders whose prices are normally distributed around a mid price, and
// about 30% cancels of earlier orders, some of them already filled. The
// matching core benchmarks and cmd/loadgen both use it, so they measure
// the same flow. Capped holds it at a number of resting orders.
package flow

import "math/rand/v2"

// Mid is the price the flow centers on.
const Mid = 10_000

// Op is one step of the flow: a new order, or a cancel of an earlier one.
type Op struct {
	Cancel bool
	// Order numbers the order this op places or cancels: new orders are
	// numbered from 1 in flow order.
	Order int
	// For a new order only.
	Buy   bool
	Price int64
	Qty   int64
}

// Generator yields the flow one op at a time. The ops depend only on the
// seed and the spread.
type Generator struct {
	r      *rand.Rand
	sd     float64
	orders int // new orders so far
}

// New returns a generator whose prices have standard deviation sd ticks.
func New(seed uint64, sd float64) *Generator {
	return &Generator{r: rand.New(rand.NewPCG(seed, 0xf10)), sd: sd}
}

// Next returns the next op.
func (g *Generator) Next() Op {
	if g.orders > 0 && g.r.IntN(100) < 30 {
		return Op{Cancel: true, Order: 1 + g.r.IntN(g.orders)}
	}
	g.orders++
	off := g.r.NormFloat64() * g.sd
	buy := g.r.IntN(2) != 0
	// Buyers center slightly below mid and sellers slightly above, so a
	// fraction of orders cross and trade, and the rest rest.
	p := Mid + int64(off)
	if buy {
		p -= 2
	} else {
		p += 2
	}
	return Op{Order: g.orders, Buy: buy, Price: p, Qty: int64(1 + g.r.IntN(100))}
}

// Book is what Capped reads of the book its ops are applied to. Each op
// must be applied before the next is drawn.
type Book interface {
	// Resting returns how many orders rest in the book.
	Resting() int
	// Rests reports whether the order numbered order (see Op.Order) rests
	// in the book.
	Rests(order int) bool
}

// Capped is the flow with at most limit orders resting. The flow alone lets
// them grow with its length, because its cancels name any earlier order,
// most of them long finished; Capped gives a history of any length the same
// live state. While the book holds limit resting orders or more, the next op
// cancels the order that rested first, the lowest-numbered one still
// resting, since an order rests only when it is placed. Otherwise the next
// op is the flow's own.
type Capped struct {
	g      *Generator
	limit  int
	book   Book
	oldest int // no order numbered below it rests
}

// NewCapped returns the flow of New(seed, sd), capped at limit resting
// orders in b. limit must be at least 1.
func NewCapped(seed uint64, sd float64, limit int, b Book) *Capped {
	return &Capped{g: New(seed, sd), limit: limit, book: b, oldest: 1}
}

// Next returns the next op.
func (c *Capped) Next() Op {
	if c.book.Resting() < c.limit {
		return c.g.Next()
	}
	for !c.book.Rests(c.oldest) {
		c.oldest++
	}
	return Op{Cancel: true, Order: c.oldest}
}
