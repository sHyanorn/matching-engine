package engine

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// TestLimits sends random orders on a symbol with limits and one without. An
// order is taken exactly if its quantity, and its price unless it is a
// market order, are within the limits, both ends included, and one that is
// refused leaves no event and no record. After a restart under narrower
// limits every order that rested still rests, one of them now outside the
// limits trades, a retry of an accepted order gets that order, and only new
// orders are held to the new limits.
func TestLimits(t *testing.T) {
	ctx := context.Background()
	wide := Limits{MinPrice: 90, MaxPrice: 110, MinQty: 5, MaxQty: 50}
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SegmentSize: 8 << 10, Limits: map[string]Limits{"A": wide}}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(4, 4))
	sent := []NewOrder{ // first some that rest outside the later limits
		{Account: 1, Symbol: "A", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 90, Qty: 50, ClientID: "low"},
		{Account: 1, Symbol: "A", Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 110, Qty: 50, ClientID: "high"},
	}
	for range 4000 {
		o := NewOrder{Account: Account(1 + r.IntN(3)), Symbol: "AB"[r.IntN(2):][:1], Side: book.Side(1 + r.IntN(2)), Type: book.Limit, TIF: book.GTC,
			Price: book.Price(88 + r.IntN(25)), Qty: book.Qty(3 + r.IntN(50))}
		if r.IntN(5) == 0 {
			o.Type, o.TIF, o.Price = book.Market, book.IOC, 0
		}
		sent = append(sent, o)
	}
	records, refused := uint64(0), 0
	var placed []Result
	for _, o := range sent {
		res, err := e.PlaceOrder(ctx, o)
		badPrice := o.Type == book.Limit && (o.Price < 90 || o.Price > 110)
		badQty := o.Qty < 5 || o.Qty > 50
		if o.Symbol == "B" || (!badPrice && !badQty) {
			if err != nil {
				t.Fatalf("%+v: %v, want it taken", o, err)
			}
			if o.Symbol == "A" {
				records++
			}
			placed = append(placed, res)
			continue
		}
		refused++
		want, says := book.ReasonInvalidPrice, "the price is 90 to 110 ticks"
		if !badPrice {
			want, says = book.ReasonInvalidQty, "the quantity is 5 to 50 lots"
		}
		var inv *InvalidError
		if !errors.As(err, &inv) || inv.Reason != want || !strings.Contains(err.Error(), says) || len(res.Events) > 0 {
			t.Fatalf("%+v: %d events, %v; want %v and %q", o, len(res.Events), err, want, says)
		}
	}
	if refused < 200 {
		t.Fatalf("only %d orders refused", refused)
	}
	openNow := func() (open []OrderStatus) {
		for a := Account(1); a <= 3; a++ {
			page, _, err := e.OpenOrders(ctx, a, "", "", 0, 100_000)
			if err != nil {
				t.Fatal(err)
			}
			open = append(open, page...)
		}
		return open
	}
	before := openNow()
	low, high := placed[0].OrderID, placed[1].OrderID
	waitSnapshots(t, e)
	mustClose(t, e)
	if n := e.markets[0].log.records; n != records {
		t.Fatalf("%d records, want one for each of the %d orders taken", n, records)
	}

	cfg.Limits = map[string]Limits{"A": {MinPrice: 95, MaxPrice: 105, MinQty: 1, MaxQty: 10}}
	if e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	defer func() { mustClose(t, e) }()
	if after := openNow(); !slices.Equal(after, before) {
		t.Fatalf("%d orders open under narrower limits, %d before", len(after), len(before))
	}
	for i, id := range []book.OrderID{low, high} {
		if res, err := e.PlaceOrder(ctx, sent[i]); err != nil || res.OrderID != id || len(res.Events) != 0 {
			t.Fatalf("a retry of %q under narrower limits: %+v, %v; want order %d", sent[i].ClientID, res, err, id)
		}
	}
	again := sent[0]
	again.ClientID = "low-2"
	var inv *InvalidError
	if _, err := e.PlaceOrder(ctx, again); !errors.As(err, &inv) || inv.Limits.MinPrice != 95 {
		t.Fatalf("a new order as the first: %v, want it refused", err)
	}
	// Market orders have no price to limit: sell until the bid at 90 trades.
	sell := NewOrder{Account: 4, Symbol: "A", Side: book.Sell, Type: book.Market, TIF: book.IOC, Qty: 10}
	for range 10_000 {
		if _, err := e.PlaceOrder(ctx, sell); err != nil {
			t.Fatal(err)
		}
		if st, _, err := e.Order(ctx, low); err != nil || st.Filled > 0 {
			return
		}
	}
	t.Fatalf("order %d at 90 never traded", low)
}

// TestLimitsRefused: a start with limits for a symbol that is not served, or
// with a range that is empty or wider than the book's, is refused.
func TestLimitsRefused(t *testing.T) {
	change := func(f func(*Limits)) Limits { l := NoLimits; f(&l); return l }
	for name, limits := range map[string]map[string]Limits{
		"other symbol":    {"B": NoLimits},
		"no price":        {"A": {MinQty: 1, MaxQty: 1}},
		"prices reversed": {"A": change(func(l *Limits) { l.MinPrice, l.MaxPrice = 2, 1 })},
		"price too high":  {"A": change(func(l *Limits) { l.MaxPrice++ })},
		"price 0":         {"A": change(func(l *Limits) { l.MinPrice = 0 })},
		"qty reversed":    {"A": change(func(l *Limits) { l.MinQty, l.MaxQty = 2, 1 })},
		"qty too high":    {"A": change(func(l *Limits) { l.MaxQty++ })},
		"qty 0":           {"A": change(func(l *Limits) { l.MinQty = 0 })},
	} {
		e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), Limits: limits})
		if err == nil {
			mustClose(t, e)
		}
		if err == nil || !strings.Contains(err.Error(), "limits for") {
			t.Errorf("%s: New: %v, want a refusal", name, err)
		}
	}
}
