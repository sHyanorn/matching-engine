package engine_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// BenchmarkAmend changes a random one of the account's open orders, with 1
// and with 100,000 of them: by an amend that keeps its place, by one that
// moves it to a random price, and by a cancel and a new order at a random
// price. ns/op is for one change.
func BenchmarkAmend(b *testing.B) {
	ctx := context.Background()
	for _, open := range []int{1, 100_000} {
		for _, way := range []string{"kept", "moved", "cancel+order"} {
			b.Run(fmt.Sprintf("open=%d/%s", open, way), func(b *testing.B) {
				e := benchEngine(b)
				r := rand.New(rand.NewPCG(1, 2))
				price := func() book.Price { return book.Price(1 + r.IntN(1000)) }
				place := func() engine.OrderStatus {
					res, err := e.PlaceOrder(ctx, engine.NewOrder{Symbol: benchSymbol, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: price(), Qty: book.MaxQty})
					if err != nil {
						b.Fatal(err)
					}
					return res.Status
				}
				orders := make([]engine.OrderStatus, open)
				for i := range orders {
					orders[i] = place()
				}
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					o := &orders[r.IntN(open)]
					if way == "cancel+order" {
						if _, err := e.CancelOrder(ctx, 0, o.ID); err != nil {
							b.Fatal(err)
						}
						*o = place()
						continue
					}
					a := engine.Amend{OrderID: o.ID, Price: o.Price, Qty: o.Qty - 1, Number: o.Amends + 1}
					if way == "moved" {
						a.Price, a.Qty = price(), book.MaxQty-book.Qty(a.Number%2) // never what it has
					}
					res, err := e.AmendOrder(ctx, a)
					if err != nil {
						b.Fatal(err)
					}
					*o = res.Status
				}
			})
		}
	}
}
