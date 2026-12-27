package book

import (
	"slices"
	"testing"
)

// The scenarios of D135 and D136, with every event written out by hand. They
// run on the plain book too, as it is what the real one is compared with.

func TestStopScenarios(t *testing.T) {
	runScenarios(t, stopScenarios)
	for _, sc := range stopScenarios {
		t.Run("plain book/"+sc.name, func(t *testing.T) { runPlain(t, sc) })
	}
}

// runPlain applies one scenario to a plainBook, and checks the events of the
// command under test, the depth and the orders.
func runPlain(t *testing.T, sc scenario) {
	t.Helper()
	p := &plainBook{}
	for i, c := range sc.setup {
		c.Timestamp = setupTS(i)
		p.apply(c)
	}
	c := sc.cmd
	c.Timestamp = cmdTS
	if got := p.apply(c); !slices.Equal(got, sc.want) {
		t.Errorf("events of %+v in the plain book:%s\nwant:%s", c, formatEvents(got), formatEvents(sc.want))
	}
	for side, want := range map[Side][]Level{Buy: sc.wantBids, Sell: sc.wantAsks} {
		if got := p.depth(side); !slices.Equal(got, normLevels(want)) {
			t.Errorf("%v depth of the plain book %+v, want %+v", side, got, want)
		}
	}
	all := slices.Concat(p.orders, p.stops)
	for id, want := range sc.wantOrders {
		if !slices.Contains(all, want) {
			t.Errorf("the plain book lacks order %d %+v:\n%+v", id, want, all)
		}
	}
	for _, id := range sc.wantGone {
		if slices.ContainsFunc(all, func(o Order) bool { return o.ID == id }) {
			t.Errorf("order %d is still in the plain book", id)
		}
	}
}

// depth returns the levels of side s, best first.
func (p *plainBook) depth(s Side) []Level {
	var levels []Level
	for _, o := range p.orders {
		if o.Side != s {
			continue
		}
		i := slices.IndexFunc(levels, func(l Level) bool { return l.Price == o.Price })
		if i < 0 {
			i = len(levels)
			levels = append(levels, Level{Price: o.Price})
		}
		levels[i].Qty += o.Remaining
		levels[i].Orders++
	}
	slices.SortFunc(levels, func(a, b Level) int {
		if s == Buy {
			return int(b.Price - a.Price)
		}
		return int(a.Price - b.Price)
	})
	return normLevels(levels)
}

func stopLimit(id OrderID, side Side, stop, price Price, qty Qty) Command {
	c := limit(id, side, price, qty)
	c.StopPrice = stop
	return c
}

func stopMarket(id OrderID, side Side, stop Price, qty Qty) Command {
	c := market(id, side, qty)
	c.StopPrice = stop
	return c
}

// amendStop is an amend of a parked order; price is 0 for a stop-market order.
func amendStop(id OrderID, stop, price Price, qty Qty) Command {
	c := amend(id, price, qty)
	c.StopPrice = stop
	return c
}

func evParked(seq uint64, id OrderID, side Side, stop, price Price, qty Qty) Event {
	return Event{Seq: seq, Timestamp: cmdTS, Kind: EventParked, OrderID: id, Side: side, Price: price, Qty: qty, LevelQty: Qty(stop)}
}

func evTriggered(seq uint64, id OrderID, side Side, stop, price Price, qty Qty) Event {
	return Event{Seq: seq, Timestamp: cmdTS, Kind: EventTriggered, OrderID: id, Side: side, Price: price, Qty: qty, LevelQty: Qty(stop)}
}

func evAmendedStop(seq uint64, id OrderID, side Side, stop, price Price, qty Qty) Event {
	return Event{Seq: seq, Timestamp: cmdTS, Kind: EventAmended, OrderID: id, MakerID: OrderID(qty), Side: side, Price: price, Qty: qty, LevelQty: Qty(stop)}
}

// evMovedStop is evAmendedStop for an order that goes behind the others.
func evMovedStop(seq uint64, id OrderID, side Side, stop, price Price, qty Qty) Event {
	e := evAmendedStop(seq, id, side, stop, price, qty)
	e.LevelOrders = 1
	return e
}

// evStopReached is the refusal of an order or an amend whose stop price the
// last trade, at price last, has reached.
func evStopReached(seq uint64, id OrderID, last Price) Event {
	return Event{Seq: seq, Timestamp: cmdTS, Kind: EventRejected, OrderID: id, Price: last, Reason: ReasonStopReached}
}

// evLeft is the cancel of a parked order, which changes no level.
func evLeft(seq uint64, id OrderID, side Side, price Price, qty Qty, why Reason) Event {
	return Event{Seq: seq, Timestamp: cmdTS, Kind: EventCanceled, OrderID: id, Side: side, Price: price, Qty: qty, Reason: why}
}

// lastAt100 leaves an empty book whose last trade was at 100. It takes the IDs
// 91 and 92 and the Seqs 1 to 4.
var lastAt100 = []Command{limit(91, Sell, 100, 1), limit(92, Buy, 100, 1)}

// ladder is the asks 100, 101 and 102 of one lot each, orders 11 to 13, with
// the Seqs 1 to 6.
var ladder = []Command{limit(11, Sell, 100, 1), limit(12, Sell, 101, 1), limit(13, Sell, 102, 1)}

var stopScenarios = []scenario{
	{
		name:  "a stop-limit order is parked, and no depth shows it",
		setup: lastAt100,
		cmd:   stopLimit(1, Buy, 105, 106, 7),
		want:  []Event{evAccepted(5, 1, Buy, 106, 7), evParked(6, 1, Buy, 105, 106, 7)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 106, StopPrice: 105, Qty: 7, Remaining: 7, Timestamp: cmdTS, RestedSeq: 6},
		},
	},
	{
		name:  "a stop-market order is parked, one tick from the last trade",
		setup: lastAt100,
		cmd:   stopMarket(1, Sell, 99, 7),
		want:  []Event{evAccepted(5, 1, Sell, 0, 7), evParked(6, 1, Sell, 99, 0, 7)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Sell, Type: Market, TIF: IOC, StopPrice: 99, Qty: 7, Remaining: 7, Timestamp: cmdTS, RestedSeq: 6},
		},
	},
	{
		name: "before the first trade no stop price is reached",
		cmd:  stopLimit(1, Buy, 1, 1, 7),
		want: []Event{evAccepted(1, 1, Buy, 1, 7), evParked(2, 1, Buy, 1, 1, 7)},
	},
	{
		name:     "a quote at the stop price triggers nothing",
		setup:    []Command{stopLimit(1, Buy, 105, 106, 7)},
		cmd:      limit(2, Buy, 105, 1),
		want:     []Event{evAccepted(3, 2, Buy, 105, 1), evRested(4, 2, Buy, 105, 1, 1, 1)},
		wantBids: []Level{lvl(105, 1, 1)},
	},
	{
		name:     "a buy at the last trade's price is refused",
		setup:    lastAt100,
		cmd:      stopLimit(1, Buy, 100, 106, 7),
		want:     []Event{evStopReached(5, 1, 100)},
		wantGone: []OrderID{1},
	},
	{
		name:  "a buy below the last trade's price is refused",
		setup: lastAt100,
		cmd:   stopMarket(1, Buy, 99, 7),
		want:  []Event{evStopReached(5, 1, 100)},
	},
	{
		name:  "a sell at the last trade's price is refused",
		setup: lastAt100,
		cmd:   stopMarket(1, Sell, 100, 7),
		want:  []Event{evStopReached(5, 1, 100)},
	},
	{
		name:  "a sell above the last trade's price is refused",
		setup: lastAt100,
		cmd:   stopLimit(1, Sell, 101, 90, 7),
		want:  []Event{evStopReached(5, 1, 100)},
	},
	{
		name:  "a parked order's ID is taken",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7)},
		cmd:   limit(1, Buy, 90, 1),
		want:  []Event{evRejected(3, 1, ReasonDuplicateOrderID)},
	},
	{
		name:  "a triggered stop-limit order trades up to its limit, and the rest of it rests",
		setup: slices.Concat(ladder, []Command{stopLimit(1, Buy, 100, 101, 5)}),
		cmd:   market(2, Buy, 1),
		want: []Event{
			evAccepted(9, 2, Buy, 0, 1),
			evTrade(10, 2, 11, Buy, 100, 1, 0, 0),
			evTriggered(11, 1, Buy, 100, 101, 5),
			evTrade(12, 1, 12, Buy, 101, 1, 0, 0),
			evRested(13, 1, Buy, 101, 4, 4, 1),
		},
		wantBids: []Level{lvl(101, 4, 1)},
		wantAsks: []Level{lvl(102, 1, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 101, StopPrice: 100, Qty: 5, Filled: 1, Remaining: 4, Timestamp: setupTS(3), RestedSeq: 13},
		},
	},
	{
		name:  "a triggered stop-market order that finds nobody is canceled",
		setup: []Command{limit(11, Sell, 100, 1), stopMarket(1, Buy, 100, 5)},
		cmd:   market(2, Buy, 1),
		want: []Event{
			evAccepted(5, 2, Buy, 0, 1),
			evTrade(6, 2, 11, Buy, 100, 1, 0, 0),
			evTriggered(7, 1, Buy, 100, 0, 5),
			evIOCRemainder(8, 1, Buy, 0, 5),
		},
		wantGone: []OrderID{1},
	},
	{
		name:  "a trade beyond the stop price reaches it",
		setup: []Command{limit(11, Sell, 100, 1), stopMarket(1, Buy, 97, 5)},
		cmd:   market(2, Buy, 1),
		want: []Event{
			evAccepted(5, 2, Buy, 0, 1),
			evTrade(6, 2, 11, Buy, 100, 1, 0, 0),
			evTriggered(7, 1, Buy, 97, 0, 5),
			evIOCRemainder(8, 1, Buy, 0, 5),
		},
	},
	{
		// The last trade is at 102, which reaches no sell at 100.
		name:  "the first trade of a command counts, not only the last",
		setup: slices.Concat(ladder, []Command{stopMarket(1, Sell, 100, 5)}),
		cmd:   market(2, Buy, 3),
		want: []Event{
			evAccepted(9, 2, Buy, 0, 3),
			evTrade(10, 2, 11, Buy, 100, 1, 0, 0),
			evTrade(11, 2, 12, Buy, 101, 1, 0, 0),
			evTrade(12, 2, 13, Buy, 102, 1, 0, 0),
			evTriggered(13, 1, Sell, 100, 0, 5),
			evIOCRemainder(14, 1, Sell, 0, 5),
		},
	},
	{
		// Triggered in the middle of the match, 1 would take the ask at 101.
		name:  "the command's own order comes first, and the triggered one meets what of it rests",
		setup: slices.Concat(ladder[:2], []Command{stopMarket(1, Buy, 100, 1), stopMarket(3, Sell, 100, 2)}),
		cmd:   limit(2, Buy, 101, 5),
		want: []Event{
			evAccepted(9, 2, Buy, 101, 5),
			evTrade(10, 2, 11, Buy, 100, 1, 0, 0),
			evTrade(11, 2, 12, Buy, 101, 1, 0, 0),
			evRested(12, 2, Buy, 101, 3, 3, 1),
			evTriggered(13, 1, Buy, 100, 0, 1),
			evIOCRemainder(14, 1, Buy, 0, 1),
			evTriggered(15, 3, Sell, 100, 0, 2),
			evTrade(16, 3, 2, Sell, 101, 2, 1, 1),
		},
		wantBids: []Level{lvl(101, 1, 1)},
	},
	{
		// Example 4-3 of the T7 Functional Reference, its first instrument.
		name: "a buy and a sell in turns, and the older one of one price first",
		setup: []Command{
			limit(11, Sell, 3255, 1),
			stopMarket(1, Buy, 3253, 1), stopMarket(3, Buy, 3255, 1),
			stopMarket(5, Sell, 3256, 1), stopMarket(6, Sell, 3256, 1),
		},
		cmd: market(9, Buy, 1),
		want: []Event{
			evAccepted(11, 9, Buy, 0, 1),
			evTrade(12, 9, 11, Buy, 3255, 1, 0, 0),
			evTriggered(13, 1, Buy, 3253, 0, 1),
			evIOCRemainder(14, 1, Buy, 0, 1),
			evTriggered(15, 5, Sell, 3256, 0, 1),
			evIOCRemainder(16, 5, Sell, 0, 1),
			evTriggered(17, 3, Buy, 3255, 0, 1),
			evIOCRemainder(18, 3, Buy, 0, 1),
			evTriggered(19, 6, Sell, 3256, 0, 1),
			evIOCRemainder(20, 6, Sell, 0, 1),
		},
	},
	{
		name: "the buy with the lowest stop price and the sell with the highest go first, not the oldest",
		setup: []Command{
			stopMarket(1, Buy, 100, 1), stopMarket(2, Buy, 98, 1),
			stopMarket(3, Sell, 100, 1), stopMarket(4, Sell, 103, 1),
			limit(11, Sell, 100, 1),
		},
		cmd: market(9, Buy, 1),
		want: []Event{
			evAccepted(11, 9, Buy, 0, 1),
			evTrade(12, 9, 11, Buy, 100, 1, 0, 0),
			evTriggered(13, 2, Buy, 98, 0, 1),
			evIOCRemainder(14, 2, Buy, 0, 1),
			evTriggered(15, 4, Sell, 103, 0, 1),
			evIOCRemainder(16, 4, Sell, 0, 1),
			evTriggered(17, 1, Buy, 100, 0, 1),
			evIOCRemainder(18, 1, Buy, 0, 1),
			evTriggered(19, 3, Sell, 100, 0, 1),
			evIOCRemainder(20, 3, Sell, 0, 1),
		},
	},
	{
		// 1 trades at 97, which reaches 5. That is a sell, so it goes before 2,
		// which the command's own trade reached.
		name: "an order that a triggered one reaches takes its turn among the others",
		setup: []Command{
			limit(13, Buy, 100, 1), stopMarket(1, Buy, 100, 1), stopMarket(2, Buy, 100, 1), stopMarket(5, Sell, 98, 1),
		},
		cmd: limit(9, Sell, 97, 2),
		want: []Event{
			evAccepted(9, 9, Sell, 97, 2),
			evTrade(10, 9, 13, Sell, 100, 1, 0, 0),
			evRested(11, 9, Sell, 97, 1, 1, 1),
			evTriggered(12, 1, Buy, 100, 0, 1),
			evTrade(13, 1, 9, Buy, 97, 1, 0, 0),
			evTriggered(14, 5, Sell, 98, 0, 1),
			evIOCRemainder(15, 5, Sell, 0, 1),
			evTriggered(16, 2, Buy, 100, 0, 1),
			evIOCRemainder(17, 2, Buy, 0, 1),
		},
	},
	{
		name: "a chain: each triggered order reaches the next",
		setup: []Command{
			limit(11, Sell, 100, 1), limit(12, Sell, 101, 1), limit(13, Sell, 102, 1), limit(14, Sell, 103, 1),
			stopMarket(3, Buy, 102, 1), stopMarket(2, Buy, 101, 1), stopMarket(1, Buy, 100, 1), stopMarket(4, Sell, 102, 2),
		},
		cmd: limit(9, Buy, 100, 2),
		want: []Event{
			evAccepted(17, 9, Buy, 100, 2),
			evTrade(18, 9, 11, Buy, 100, 1, 0, 0),
			evRested(19, 9, Buy, 100, 1, 1, 1),
			evTriggered(20, 1, Buy, 100, 0, 1),
			evTrade(21, 1, 12, Buy, 101, 1, 0, 0),
			evTriggered(22, 4, Sell, 102, 0, 2),
			evTrade(23, 4, 9, Sell, 100, 1, 0, 0),
			evIOCRemainder(24, 4, Sell, 0, 1),
			evTriggered(25, 2, Buy, 101, 0, 1),
			evTrade(26, 2, 13, Buy, 102, 1, 0, 0),
			evTriggered(27, 3, Buy, 102, 0, 1),
			evTrade(28, 3, 14, Buy, 103, 1, 0, 0),
		},
	},
	{
		name:  "the last trade of a triggered order is the last trade",
		setup: slices.Concat(ladder, []Command{stopMarket(1, Buy, 100, 1), market(2, Buy, 1)}),
		cmd:   stopLimit(3, Buy, 101, 101, 1),
		want:  []Event{evStopReached(13, 3, 101)},
		// 2 traded at 100, then 1 at 101.
		wantAsks: []Level{lvl(102, 1, 1)},
	},
	{
		name: "a triggered order stops at one of its own owner",
		setup: []Command{
			limit(11, Sell, 100, 1), limit(12, Sell, 101, 1), by(7, limit(13, Sell, 101, 1)),
			by(7, stopLimit(1, Buy, 100, 105, 5)),
		},
		cmd: market(2, Buy, 1),
		want: []Event{
			evAccepted(9, 2, Buy, 0, 1),
			evTrade(10, 2, 11, Buy, 100, 1, 0, 0),
			evTriggered(11, 1, Buy, 100, 105, 5),
			evTrade(12, 1, 12, Buy, 101, 1, 1, 1),
			evSelfTrade(13, 1, Buy, 105, 4),
		},
		wantAsks: []Level{lvl(101, 1, 1)},
	},
	{
		name:  "it does not if the command that triggers it allows it",
		setup: []Command{limit(11, Sell, 100, 1), by(7, limit(13, Sell, 101, 1)), by(7, stopLimit(1, Buy, 100, 105, 5))},
		cmd:   allowed(market(2, Buy, 1)),
		want: []Event{
			evAccepted(7, 2, Buy, 0, 1),
			evTrade(8, 2, 11, Buy, 100, 1, 0, 0),
			evTriggered(9, 1, Buy, 100, 105, 5),
			evTrade(10, 1, 13, Buy, 101, 1, 0, 0),
			evRested(11, 1, Buy, 105, 4, 4, 1),
		},
		wantBids: []Level{lvl(105, 4, 1)},
	},
	{
		name:  "an amend that trades triggers too",
		setup: []Command{limit(11, Sell, 100, 1), limit(12, Buy, 90, 2), stopMarket(1, Sell, 100, 1)},
		cmd:   amend(12, 100, 2),
		want: []Event{
			evRequeued(7, 12, Buy, 100, 2, 2),
			evDequeued(8, 12, Buy, 90, 2, 0, 0),
			evTrade(9, 12, 11, Buy, 100, 1, 0, 0),
			evRested(10, 12, Buy, 100, 1, 1, 1),
			evTriggered(11, 1, Sell, 100, 0, 1),
			evTrade(12, 1, 12, Sell, 100, 1, 0, 0),
		},
	},
	{
		name:     "a cancel takes a parked order out",
		setup:    []Command{stopLimit(1, Buy, 105, 106, 7)},
		cmd:      cancel(1),
		want:     []Event{evLeft(3, 1, Buy, 106, 7, ReasonUserCancel)},
		wantGone: []OrderID{1},
	},
	{
		name:     "so does the operator's",
		setup:    []Command{stopMarket(1, Sell, 95, 7)},
		cmd:      Command{Kind: CommandOperatorCancel, OrderID: 1},
		want:     []Event{evLeft(3, 1, Sell, 0, 7, ReasonOperatorCancel)},
		wantGone: []OrderID{1},
	},
	{
		name:  "less quantity keeps the place of a parked order",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7), stopLimit(2, Buy, 105, 106, 1)},
		cmd:   amendStop(1, 105, 106, 6),
		want:  []Event{evAmendedStop(5, 1, Buy, 105, 106, 6)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 106, StopPrice: 105, Qty: 6, Remaining: 6, Timestamp: setupTS(0), RestedSeq: 2},
		},
	},
	{
		name:  "more quantity does not",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7), stopLimit(2, Buy, 105, 106, 1)},
		cmd:   amendStop(1, 105, 106, 8),
		want:  []Event{evMovedStop(5, 1, Buy, 105, 106, 8)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 106, StopPrice: 105, Qty: 8, Remaining: 8, Timestamp: setupTS(0), RestedSeq: 5},
		},
	},
	{
		name:  "nor does another limit price, also with less quantity",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7), stopLimit(2, Buy, 105, 106, 1)},
		cmd:   amendStop(1, 105, 107, 6),
		want:  []Event{evMovedStop(5, 1, Buy, 105, 107, 6)},
	},
	{
		name:  "another stop price",
		setup: slices.Concat(lastAt100, []Command{stopMarket(1, Sell, 95, 7)}),
		cmd:   amendStop(1, 99, 0, 7),
		want:  []Event{evMovedStop(7, 1, Sell, 99, 0, 7)},
	},
	{
		name:  "an amend to the values that a parked order has changes nothing",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7)},
		cmd:   amendStop(1, 105, 106, 7),
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 106, StopPrice: 105, Qty: 7, Remaining: 7, Timestamp: setupTS(0), RestedSeq: 2},
		},
	},
	{
		name:  "an amend to a stop price that is reached is refused",
		setup: slices.Concat(lastAt100, []Command{stopLimit(1, Buy, 105, 106, 7)}),
		cmd:   amendStop(1, 100, 106, 6),
		want:  []Event{evStopReached(7, 1, 100)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 106, StopPrice: 105, Qty: 7, Remaining: 7, Timestamp: setupTS(2), RestedSeq: 6},
		},
	},
	{
		name:  "an amend of a parked order without a stop price is refused",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7)},
		cmd:   amend(1, 106, 6),
		want:  []Event{evRejected(3, 1, ReasonAmendMismatch)},
	},
	{
		name:  "one with a limit price for a stop-market order",
		setup: []Command{stopMarket(1, Buy, 105, 7)},
		cmd:   amendStop(1, 105, 106, 6),
		want:  []Event{evRejected(3, 1, ReasonAmendMismatch)},
	},
	{
		name:  "one without for a stop-limit order",
		setup: []Command{stopLimit(1, Buy, 105, 106, 7)},
		cmd:   amendStop(1, 105, 0, 6),
		want:  []Event{evRejected(3, 1, ReasonAmendMismatch)},
	},
	{
		name:     "one with a stop price for an order in the book, whatever its quantity",
		setup:    slices.Concat(ladder[:1], []Command{stopLimit(1, Buy, 100, 99, 5), market(2, Buy, 1), limit(3, Sell, 99, 2)}),
		cmd:      amendStop(1, 105, 99, 2),
		want:     []Event{evRejected(11, 1, ReasonAmendMismatch)},
		wantBids: []Level{lvl(99, 3, 1)},
	},
	{
		name:     "a triggered order is amended as any other",
		setup:    slices.Concat(ladder[:1], []Command{stopLimit(1, Buy, 100, 99, 5), market(2, Buy, 1)}),
		cmd:      amend(1, 99, 4),
		want:     []Event{evAmended(9, 1, Buy, 99, 4, 4, 4, 1)},
		wantBids: []Level{lvl(99, 4, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 99, StopPrice: 100, Qty: 4, Remaining: 4, Timestamp: setupTS(1), RestedSeq: 8},
		},
	},
}
