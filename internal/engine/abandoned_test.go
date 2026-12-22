package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// TestAbandonedQueries gives up on each kind of query while it waits in the
// queue of a symbol that is held up, as a client does that closes its
// connection. The symbol then runs the query for nobody. Under the race
// detector this fails if the query shares a variable with its caller.
func TestAbandonedQueries(t *testing.T) {
	ctx := context.Background()
	g := testclock.New(nil)
	e := newTestEngine(t, Config{Symbols: []string{"A"}, Clock: g.Now})
	t.Cleanup(g.ReleaseAll)
	var id book.OrderID
	for i := range 20 { // trades and open orders
		r, err := e.PlaceOrder(ctx, limitOrder("A", book.Side(1+i%2), 100, book.Qty(1+i%3)))
		if err != nil {
			t.Fatal(err)
		}
		id = r.OrderID
	}
	for name, query := range map[string]func(context.Context) error{
		"Depth":      func(ctx context.Context) error { _, err := e.Depth(ctx, "A", 10); return err },
		"Order":      func(ctx context.Context) error { _, _, err := e.Order(ctx, id); return err },
		"OpenOrders": func(ctx context.Context) error { _, _, err := e.OpenOrders(ctx, 0, "", "", 0, 100); return err },
		"Trades":     func(ctx context.Context) error { _, _, err := e.Trades(ctx, "A", 0, 100); return err },
		"LastTrades": func(ctx context.Context) error { _, _, err := e.LastTrades(ctx, "A", 100); return err },
		"Subscribe":  func(ctx context.Context) error { _, err := e.Subscribe(ctx, "A", 0, 10); return err },
	} {
		t.Run(name, func(t *testing.T) {
			stalled, release := g.Stall()
			placed := make(chan error, 1)
			go func() {
				_, err := e.PlaceOrder(ctx, limitOrder("A", book.Buy, 1, 1))
				placed <- err
			}()
			<-stalled
			gaveUp := make(chan error, 1)
			go func() {
				ctx, cancel := context.WithTimeout(ctx, time.Millisecond)
				defer cancel()
				gaveUp <- query(ctx)
			}()
			// Wait by the clock: taking the query's answer first would order
			// what its caller did before what the symbol does next, and hide
			// a race.
			time.Sleep(50 * time.Millisecond)
			release()
			if err := <-placed; err != nil {
				t.Fatal(err)
			}
			if _, err := e.Depth(ctx, "A", 1); err != nil { // the query has run
				t.Fatal(err)
			}
			if err := <-gaveUp; !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the query ended with %v, want it given up", err)
			}
		})
	}
}
