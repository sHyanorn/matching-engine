package engine_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// BenchmarkTriggers measures how long one trade that reaches the stop prices
// of all parked orders holds up its symbol: from the order that makes it to
// the answer to another one that is sent after it. The buy orders stand at
// 1,000 stop prices, 500 of each account (D143). They are stop-limit orders
// that all rest, or stop-market orders that each trade with an order of its own.
func BenchmarkTriggers(b *testing.B) {
	const top = 1_000 // the highest stop price
	limit := func(a engine.Account, s book.Side, tif book.TIF, p book.Price) engine.NewOrder {
		return engine.NewOrder{Account: a, Symbol: benchSymbol, Side: s, Type: book.Limit, TIF: tif, Price: p, Qty: 1}
	}
	for _, n := range []int{10_000, 100_000, 1_000_000} {
		for _, trades := range []bool{false, true} {
			b.Run(fmt.Sprintf("stops=%d/trade=%t", n, trades), func(b *testing.B) {
				for range b.N {
					b.StopTimer()
					e := benchEngine(b)
					place := func(o engine.NewOrder) {
						if _, err := e.PlaceOrder(context.Background(), o); err != nil {
							b.Fatal(err)
						}
					}
					place(limit(2, book.Sell, book.GTC, top+1))
					for i := range n {
						stop := limit(engine.Account(4+i/engine.DefaultMaxStops), book.Buy, book.GTC, top)
						if trades {
							stop.Type, stop.TIF, stop.Price = book.Market, book.IOC, 0
							place(limit(2, book.Sell, book.GTC, top+2))
						}
						stop.StopPrice = book.Price(1 + i%top)
						place(stop)
					}
					b.StartTimer()
					place(limit(3, book.Buy, book.GTC, top+1))
					place(limit(3, book.Sell, book.IOC, top+3))
					b.StopTimer()
					open, made := n, uint64(1)
					if trades {
						open, made = 0, uint64(1+n)
					}
					_, last, err := e.LastTrades(context.Background(), benchSymbol, 1)
					if got := e.OpenOrderCount(benchSymbol); got != int64(open) || last != made || err != nil {
						b.Fatalf("%d orders in the book and %d trades, %v, want %d and %d", got, last, err, open, made)
					}
				}
			})
		}
	}
}
