package book_test

import (
	"fmt"

	"github.com/sHyanorn/matching-engine/book"
)

// Two asks rest, then a buy of 7 up to 102 takes all of the ask at 101 and
// part of the one at 102. The caller numbers the orders and stamps the
// commands; the book only matches them.
func Example() {
	b := book.New()
	var events []book.Event
	for _, c := range []book.Command{
		{Kind: book.CommandNewOrder, OrderID: 1, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 101, Qty: 5, Timestamp: 1},
		{Kind: book.CommandNewOrder, OrderID: 2, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 102, Qty: 5, Timestamp: 2},
		{Kind: book.CommandNewOrder, OrderID: 3, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 102, Qty: 7, Timestamp: 3},
	} {
		events = b.Apply(c, events[:0])
		for _, e := range events {
			fmt.Printf("seq %d %v order %d maker %d: %d @ %d\n", e.Seq, e.Kind, e.OrderID, e.MakerID, e.Qty, e.Price)
		}
	}
	for _, l := range b.Depth(book.Sell, 10, nil) {
		fmt.Printf("ask %d: %d in %d order(s)\n", l.Price, l.Qty, l.Orders)
	}
	// Output:
	// seq 1 accepted order 1 maker 0: 5 @ 101
	// seq 2 rested order 1 maker 0: 5 @ 101
	// seq 3 accepted order 2 maker 0: 5 @ 102
	// seq 4 rested order 2 maker 0: 5 @ 102
	// seq 5 accepted order 3 maker 0: 7 @ 102
	// seq 6 trade order 3 maker 1: 5 @ 101
	// seq 7 trade order 3 maker 2: 2 @ 102
	// ask 102: 3 in 1 order(s)
}
