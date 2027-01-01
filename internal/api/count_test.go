package api_test

import (
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/api"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// commandCounts are the samples of the orders, cancels and trades counters.
func commandCounts(m metricSet) map[string]float64 {
	counts := map[string]float64{}
	for k, v := range m.values {
		for _, name := range []string{"matching_engine_orders_total", "matching_engine_cancels_total", "matching_engine_trades_total"} {
			if strings.HasPrefix(k, name+"{") {
				counts[k] = v
			}
		}
	}
	return counts
}

// TestCount: a command is counted by its events and its
// error, whatever protocol it came over, and one that names no configured
// symbol or an ID the engine has not issued is not counted.
func TestCount(t *testing.T) {
	env := newEnv(t, envConfig{})
	id := book.OrderID(env.place(t, limitOrder("sell", 100, 5)).Order.OrderID)
	notIssued := id + 1<<40
	before := commandCounts(env.metrics(t))

	accepted := []book.Event{{Kind: book.EventAccepted}, {Kind: book.EventTrade}}
	rejected := []book.Event{{Kind: book.EventRejected}}
	canceled := []book.Event{{Kind: book.EventCanceled}}
	none := engine.OrderStatus{}
	filled := engine.OrderStatus{Order: book.Order{ID: id}, State: engine.StateFilled}
	order := func(symbol string, events []book.Event, trades int, err error) {
		env.srv.Count(symbol, engine.Reply{Kind: book.CommandNewOrder, Events: events, Trades: trades, Err: err})
	}
	cancel := func(id book.OrderID, events []book.Event, status engine.OrderStatus, err error) {
		env.srv.Count("", engine.Reply{Kind: book.CommandCancel, OrderID: id, Events: events, Status: status, Err: err})
	}
	order(btc, accepted, 3, nil)                 // two of them by orders that it triggered
	order(btc, accepted, 1, engine.ErrLogFailed) // it took effect
	order(eth, rejected, 0, nil)
	order(btc, nil, 0, &engine.InvalidError{Reason: book.ReasonInvalidQty})
	order(btc, nil, 0, engine.ErrBusy)
	order(btc, nil, 0, engine.ErrClosed)
	order(btc, nil, 0, engine.ErrLogFailed)
	order(btc, nil, 0, nil)                      // answered by the order its client_id names
	order(btc, nil, 0, engine.ErrOrderFinished)  // the same, forgotten
	order(btc, nil, 0, engine.ErrClientIDReused) // refused
	order("NOPE", accepted, 0, nil)
	order("NOPE", nil, 0, engine.ErrClosed)
	cancel(id, canceled, none, nil)
	cancel(id, nil, none, engine.ErrUnknownOrder)
	cancel(id, nil, filled, engine.ErrOrderFinished)
	cancel(id, nil, none, engine.ErrBusy)
	cancel(id, nil, none, engine.ErrClosed)
	cancel(notIssued, nil, none, engine.ErrUnknownOrder)
	cancel(notIssued, nil, none, engine.ErrClosed)
	cancel(0, nil, none, &engine.InvalidError{Reason: book.ReasonInvalidOrderID})

	want := map[string]float64{
		sampleKey("matching_engine_orders_total", "symbol", btc, "result", "accepted"):  2,
		sampleKey("matching_engine_orders_total", "symbol", eth, "result", "rejected"):  1,
		sampleKey("matching_engine_orders_total", "symbol", btc, "result", "invalid"):   2,
		sampleKey("matching_engine_orders_total", "symbol", btc, "result", "busy"):      1,
		sampleKey("matching_engine_orders_total", "symbol", btc, "result", "retried"):   2,
		sampleKey("matching_engine_orders_total", "symbol", btc, "result", "failed"):    2,
		sampleKey("matching_engine_trades_total", "symbol", btc):                        4,
		sampleKey("matching_engine_cancels_total", "symbol", btc, "result", "canceled"): 1,
		sampleKey("matching_engine_cancels_total", "symbol", btc, "result", "unknown"):  1,
		sampleKey("matching_engine_cancels_total", "symbol", btc, "result", "finished"): 1,
		sampleKey("matching_engine_cancels_total", "symbol", btc, "result", "busy"):     1,
		sampleKey("matching_engine_cancels_total", "symbol", btc, "result", "failed"):   1,
	}
	after := commandCounts(env.metrics(t))
	if len(after) != len(before) {
		t.Errorf("%d series of the three counters, %d before: one was made for a symbol that is not configured", len(after), len(before))
	}
	for k, v := range after {
		if got := v - before[k]; got != want[k] {
			t.Errorf("%s rose by %v, want %v", k, got, want[k])
		}
	}
}

// BenchmarkCount measures counting one order that traded twice, which
// an OE1 session does on the goroutine of the order's symbol.
func BenchmarkCount(b *testing.B) {
	eng, err := engine.New(engine.Config{Symbols: []string{btc}, DataDir: b.TempDir()})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = eng.Close() })
	s := api.New(eng, api.Options{})
	r := engine.Reply{Kind: book.CommandNewOrder, Events: []book.Event{{Kind: book.EventAccepted}, {Kind: book.EventTrade}, {Kind: book.EventTrade}}, Trades: 2}
	b.ReportAllocs()
	for b.Loop() {
		s.Count(btc, r)
	}
}
