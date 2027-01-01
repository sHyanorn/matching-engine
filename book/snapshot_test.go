package book

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// TestOrders checks the order Orders lists a book in: bids from the best
// price outward, then asks, each level in time priority, after what dst
// already held.
func TestOrders(t *testing.T) {
	b := New()
	for i, c := range []Command{
		limit(1, Buy, 99, 5), limit(2, Sell, 101, 3), limit(3, Buy, 100, 4),
		limit(4, Buy, 99, 2), limit(5, Sell, 102, 1), limit(6, Sell, 101, 7),
		ioc(7, Buy, 101, 1), // trades 1 of order 2
	} {
		apply(t, b, at(int64(i+1), c))
	}
	var ids []OrderID
	for _, o := range b.Orders([]Order{{ID: 99}}) {
		ids = append(ids, o.ID)
	}
	if want := []OrderID{99, 3, 1, 4, 2, 6, 5}; !slices.Equal(ids, want) {
		t.Fatalf("Orders lists %v, want %v", ids, want)
	}
	if o, _ := b.Order(2); b.Orders(nil)[3] != o {
		t.Errorf("Orders gives order 2 as %+v, Order as %+v", b.Orders(nil)[3], o)
	}
}

// TestRestoreAtRandomCuts is the property test of Restore: along 100,000
// commands of genCommands (10,000 with -short), the book is restored from
// Orders, Stops, LastPrice and LastSeq at random points, and each restored book must list
// the same orders and then emit the same events as the book it came from
// for every later command, ending in the same state.
func TestRestoreAtRandomCuts(t *testing.T) {
	n := 100_000
	if testing.Short() {
		n = 10_000
	}
	cmds := genCommands(3, n)
	r := rand.New(rand.NewPCG(3, 3))
	cuts := map[int]bool{0: true, n: true}
	for len(cuts) < 22 {
		cuts[r.IntN(n)] = true
	}
	b := New()
	var restored []*Book
	var cutAt []int // the command each restored book was cut at
	var restingAtCuts int
	for i := 0; ; i++ {
		if cuts[i] {
			snap, stops := b.Orders(nil), b.Stops(nil)
			rb, err := Restore(snap, stops, b.LastPrice(), b.LastSeq())
			if err != nil {
				t.Fatalf("restore after %d commands: %v", i, err)
			}
			snap = append(snap, stops...)
			if again := rb.Stops(rb.Orders(nil)); !slices.Equal(again, snap) {
				t.Fatalf("restore after %d commands lists %d orders, not the %d it was given", i, len(again), len(snap))
			}
			restored = append(restored, rb)
			cutAt = append(cutAt, i)
			restingAtCuts += len(snap)
		}
		if i == n {
			break
		}
		want := b.Apply(cmds[i], nil)
		for k, rb := range restored {
			if got := rb.Apply(cmds[i], nil); !slices.Equal(got, want) {
				t.Fatalf("book restored after %d commands, command %d %+v:\ngot%s\nwant%s", cutAt[k], i, cmds[i], formatEvents(got), formatEvents(want))
			}
		}
	}
	for k, rb := range restored {
		checkBook(t, rb)
		if err := sameBook(b, rb); err != nil {
			t.Fatalf("book restored after %d commands: %v", cutAt[k], err)
		}
	}
	if restingAtCuts == 0 {
		t.Fatal("no order rested at any cut")
	}
	t.Logf("%d cuts, %d resting orders restored in all", len(cuts), restingAtCuts)
}

// TestRestoreRefuses checks that Restore refuses every list Orders could
// not have given at that LastSeq, and names the order at fault.
func TestRestoreRefuses(t *testing.T) {
	good := func() []Order {
		return []Order{
			{ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 99, Qty: 5, Remaining: 5, RestedSeq: 2},
			{ID: 2, Side: Buy, Type: Limit, TIF: GTC, Price: 99, Qty: 4, Filled: 1, Remaining: 3, RestedSeq: 4},
			{ID: 3, Side: Sell, Type: Limit, TIF: GTC, Price: 101, Qty: 2, Remaining: 2, RestedSeq: 6},
		}
	}
	stops := func() []Order {
		return []Order{
			{ID: 4, Side: Buy, Type: Market, TIF: IOC, Qty: 5, Remaining: 5, RestedSeq: 8, StopPrice: 105},
			{ID: 5, Side: Sell, Type: Limit, TIF: GTC, Price: 90, Qty: 5, Remaining: 5, RestedSeq: 10, StopPrice: 95},
			{ID: 6, Side: Sell, Type: Limit, TIF: GTC, Price: 90, Qty: 5, Remaining: 5, RestedSeq: 12, StopPrice: 95},
		}
	}
	if _, err := Restore(good(), stops(), 100, 12); err != nil {
		t.Fatalf("Restore of good lists: %v", err)
	}
	tests := []struct {
		name    string
		edit    func([]Order) []Order
		lastSeq uint64
		want    string
	}{
		{"ID 0", func(o []Order) []Order { o[1].ID = 0; return o }, 6, "order 0"},
		{"duplicate ID", func(o []Order) []Order { o[2].ID = 1; return o }, 6, "order 1"},
		{"invalid side", func(o []Order) []Order { o[2].Side = 3; return o }, 6, "order 3"},
		{"market order", func(o []Order) []Order { o[0].Type, o[0].TIF, o[0].Price = Market, IOC, 0; return o }, 6, "order 1"},
		{"IOC order", func(o []Order) []Order { o[0].TIF = IOC; return o }, 6, "order 1"},
		{"price above max", func(o []Order) []Order { o[2].Price = MaxPrice + 1; return o }, 6, "order 3"},
		{"qty above max", func(o []Order) []Order { o[0].Qty, o[0].Remaining = MaxQty+1, MaxQty+1; return o }, 6, "order 1"},
		{"nothing remaining", func(o []Order) []Order { o[1].Filled, o[1].Remaining = 4, 0; return o }, 6, "order 2"},
		{"quantities disagree", func(o []Order) []Order { o[1].Filled = 2; return o }, 6, "order 2"},
		{"negative filled", func(o []Order) []Order { o[1].Filled, o[1].Remaining = -1, 5; return o }, 6, "order 2"},
		{"never rested", func(o []Order) []Order { o[0].RestedSeq = 0; return o }, 6, "order 1"},
		{"rested after LastSeq", func(o []Order) []Order { return o }, 5, "order 3"},
		{"LastSeq at 2^63", func(o []Order) []Order { return o }, 1 << 63, "LastSeq"},
		{"time priority", func(o []Order) []Order { o[0], o[1] = o[1], o[0]; return o }, 6, "order 1"},
		{"crossed", func(o []Order) []Order { o[2].Price = 99; return o }, 6, "crossed"},
	}
	for _, tt := range tests {
		b, err := Restore(tt.edit(good()), nil, 0, tt.lastSeq)
		if err == nil || b != nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: Restore = %v, %v; want no book and an error naming %q", tt.name, b, err, tt.want)
		}
	}
	for _, tt := range []struct {
		name      string
		edit      func([]Order) []Order
		lastPrice Price
		want      string
	}{
		{"ID of a resting order", func(o []Order) []Order { o[0].ID = 1; return o }, 100, "order 1"},
		{"duplicate ID", func(o []Order) []Order { o[1].ID = 6; return o }, 100, "order 6"},
		{"no stop price", func(o []Order) []Order { o[1].StopPrice = 0; return o }, 100, "order 5"},
		{"a type that cannot be parked", func(o []Order) []Order { o[1].TIF = PostOnly; return o }, 100, "order 5"},
		{"traded", func(o []Order) []Order { o[1].Filled, o[1].Remaining = 1, 4; return o }, 100, "order 5"},
		{"time priority", func(o []Order) []Order { o[1], o[2] = o[2], o[1]; return o }, 100, "order 5"},
		{"parked after LastSeq", func(o []Order) []Order { o[2].RestedSeq = 13; return o }, 100, "order 6"},
		{"a buy that is reached", func(o []Order) []Order { return o }, 105, "order 4"},
		{"a sell that is reached", func(o []Order) []Order { return o }, 95, "order 5"},
		{"negative LastPrice", func(o []Order) []Order { return o }, -1, "LastPrice"},
	} {
		b, err := Restore(good(), tt.edit(stops()), tt.lastPrice, 12)
		if err == nil || b != nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("parked, %s: Restore = %v, %v; want no book and an error naming %q", tt.name, b, err, tt.want)
		}
	}
}

// FuzzSnapshot restores a book from Orders, Stops, LastPrice and LastSeq after
// a fuzzed prefix of commands (decodeCommands), with fuzzed edits to them. Nothing may panic. Without edits Restore must succeed
// and the restored book must then emit the same events as the original
// for the rest of the commands; with edits, a book Restore accepts must
// pass CheckInvariants after every later command and list on Orders what
// it would restore again.
//
//	cut:  the prefix is cut%(n+1) of the n commands
//	edit: 3 bytes per edit: the order (b%len, the parked ones last), the
//	      field, a value. The field is b%10, where 9 changes LastSeq by
//	      value-128, and from 0xF0 on the stop price for an even b and
//	      LastPrice for an odd one
func FuzzSnapshot(f *testing.F) {
	f.Add([]byte{}, uint16(0), []byte{})
	deep := make([]byte, 0, 300)
	for i := range 60 { // orders on both sides, some crossing
		deep = append(deep, byte(i%2)<<5, byte(i), byte(i*7), byte(i), 0)
	}
	f.Add(deep, uint16(40), []byte{})
	f.Add(deep, uint16(40), []byte{0, 1, 3, 1, 7, 0, 2, 9, 120})
	parked := slices.Clone(deep)
	for i := 4; i < len(parked); i += 15 {
		parked[i] = 0x80 + byte(i%112)
	}
	f.Add(parked, uint16(40), []byte{})
	f.Add(parked, uint16(40), []byte{9, 0xF0, 90, 9, 0xF1, 100})

	f.Fuzz(func(t *testing.T, data []byte, cut uint16, edit []byte) {
		cmds := decodeCommands(data)
		k := int(cut) % (len(cmds) + 1)
		b := New()
		for _, c := range cmds[:k] {
			b.Apply(c, nil)
		}
		snap := b.Orders(nil)
		resting := len(snap)
		snap = b.Stops(snap)
		lastPrice, lastSeq := b.LastPrice(), b.LastSeq()
		edited := len(edit) >= 3
		for e := edit; len(e) >= 3; e = e[3:] {
			v := int64(e[2])
			if e[1] >= 0xF0 {
				if e[1]%2 == 1 {
					lastPrice = Price(v)
				} else if len(snap) > 0 {
					snap[int(e[0])%len(snap)].StopPrice = Price(v)
				}
				continue
			}
			if e[1]%10 == 9 {
				lastSeq += uint64(v - 128)
				continue
			}
			if len(snap) == 0 {
				continue
			}
			o := &snap[int(e[0])%len(snap)]
			switch e[1] % 10 {
			case 0:
				o.ID = OrderID(v)
			case 1:
				o.Side = Side(v % 4)
			case 2:
				o.Type, o.TIF = OrderType(v%3), TIF(v/3%5)
			case 3:
				o.Price = Price(v)
			case 4:
				o.Qty = Qty(v)
			case 5:
				o.Filled = Qty(v)
			case 6:
				o.Remaining = Qty(v)
			case 7:
				o.RestedSeq = uint64(v)
			case 8:
				o.Timestamp = v
			}
		}
		r, err := Restore(snap[:resting], snap[resting:], lastPrice, lastSeq)
		if err != nil {
			if !edited {
				t.Fatalf("restore after %d commands: %v", k, err)
			}
			if r != nil {
				t.Fatal("Restore returned a book with an error")
			}
			return
		}
		again, err := Restore(r.Orders(nil), r.Stops(nil), r.LastPrice(), r.LastSeq())
		if err != nil {
			t.Fatalf("restore of a restored book: %v", err)
		}
		if !slices.Equal(again.Stops(again.Orders(nil)), r.Stops(r.Orders(nil))) {
			t.Fatal("a restored book restored again lists other orders")
		}
		for _, c := range cmds[k:] {
			got := apply(t, r, c)
			if edited {
				continue
			}
			if want := b.Apply(c, nil); !slices.Equal(got, want) {
				t.Fatalf("command %+v:\ngot%s\nwant%s", c, formatEvents(got), formatEvents(want))
			}
		}
		if !edited {
			if err := sameBook(b, r); err != nil {
				t.Fatal(err)
			}
		}
	})
}
