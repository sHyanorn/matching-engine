package engine_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/flow"
)

const benchSymbol = "BTC-USD"

// benchEngine returns an engine with one symbol on a fresh data directory.
func benchEngine(b *testing.B) *engine.Engine {
	b.Helper()
	e, err := engine.New(engine.Config{Symbols: []string{benchSymbol}, DataDir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := e.Close(); err != nil {
			b.Error(err)
		}
	})
	return e
}

func flowOrder(op flow.Op) engine.NewOrder {
	o := engine.NewOrder{Symbol: benchSymbol, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: book.Price(op.Price), Qty: book.Qty(op.Qty)}
	if op.Buy {
		o.Side = book.Buy
	}
	return o
}

// BenchmarkPlaceOrder measures PlaceOrder and CancelOrder on the SPEC §9
// flow. Each command is answered before the next is sent, so ns/op is one
// round trip through the symbol's goroutine. The flow also cancels orders
// that have finished, which the engine refuses.
func BenchmarkPlaceOrder(b *testing.B) {
	e := benchEngine(b)
	g := flow.New(1, 5)
	ids := make([]book.OrderID, 1, b.N+1) // by the flow's order number
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		op := g.Next()
		if op.Cancel {
			_, err := e.CancelOrder(ctx, 0, ids[op.Order])
			if err != nil && !errors.Is(err, engine.ErrOrderFinished) && !errors.Is(err, engine.ErrUnknownOrder) {
				b.Fatal(err)
			}
			continue
		}
		r, err := e.PlaceOrder(ctx, flowOrder(op))
		if err != nil {
			b.Fatal(err)
		}
		ids = append(ids, r.OrderID)
	}
}

// BenchmarkRestAndCancel places an order that rests and cancels a random one
// of the account's open orders, with 0 and with 100,000 others open; ns/op
// is for the two commands.
func BenchmarkRestAndCancel(b *testing.B) {
	for _, open := range []int{0, 100_000} {
		b.Run(fmt.Sprintf("open=%d", open), func(b *testing.B) {
			e := benchEngine(b)
			ctx := context.Background()
			r := rand.New(rand.NewPCG(1, 2))
			place := func() book.OrderID {
				res, err := e.PlaceOrder(ctx, engine.NewOrder{Symbol: benchSymbol, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: book.Price(1 + r.IntN(1000)), Qty: 1})
				if err != nil {
					b.Fatal(err)
				}
				return res.OrderID
			}
			ids := make([]book.OrderID, open+1)
			for i := range open {
				ids[i] = place()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				ids[open] = place()
				i := r.IntN(open + 1)
				if _, err := e.CancelOrder(ctx, 0, ids[i]); err != nil {
					b.Fatal(err)
				}
				ids[i] = ids[open]
			}
		})
	}
}
