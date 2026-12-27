package book

import (
	"slices"
	"testing"
)

func TestAmendScenarios(t *testing.T) { runScenarios(t, amendScenarios) }

func TestPostOnlyScenarios(t *testing.T) { runScenarios(t, postOnlyScenarios) }

// amend returns an amend of order id to price and to qty in all.
func amend(id OrderID, price Price, qty Qty) Command {
	return Command{Kind: CommandAmend, OrderID: id, Price: price, Qty: qty}
}

// postOnly returns a new PostOnly order.
func postOnly(id OrderID, side Side, price Price, qty Qty) Command {
	c := limit(id, side, price, qty)
	c.TIF = PostOnly
	return c
}

// evAmended: order id now has price and total, of which open is open. It kept
// its place, and its level holds levelQty in levelOrders orders.
func evAmended(seq uint64, id OrderID, side Side, price Price, total, open, levelQty Qty, levelOrders uint32) Event {
	e := evRequeued(seq, id, side, price, total, open)
	e.LevelSide, e.LevelQty, e.LevelOrders = side, levelQty, levelOrders
	return e
}

// evRequeued is evAmended for an order that queues again.
func evRequeued(seq uint64, id OrderID, side Side, price Price, total, open Qty) Event {
	return Event{Seq: seq, Timestamp: cmdTS, Kind: EventAmended, OrderID: id, MakerID: OrderID(open), Side: side, Price: price, Qty: total}
}

// evDequeued: order id, which had qty open at price, has left that level,
// which holds levelQty in levelOrders orders.
func evDequeued(seq uint64, id OrderID, side Side, price Price, qty, levelQty Qty, levelOrders uint32) Event {
	e := evCanceled(seq, id, side, price, qty, levelQty, levelOrders)
	e.Kind, e.Reason = EventDequeued, ReasonNone
	return e
}

// evEnded: an amend canceled the qty that order id had open.
func evEnded(seq uint64, id OrderID, side Side, price Price, qty, levelQty Qty, levelOrders uint32) Event {
	e := evCanceled(seq, id, side, price, qty, levelQty, levelOrders)
	e.Reason = ReasonAmended
	return e
}

// bidPartlyFilled rests bid #1 of 5 at 100 and fills 2 of it (Seq 1-4).
var bidPartlyFilled = []Command{limit(1, Buy, 100, 5), limit(9, Sell, 100, 2)}

// bidBelowTwoAsks rests bid #1 of 5 at 99, and asks #2 of 2 at 100 and #3 of
// 4 at 101, each of its own owner (Seq 1-6).
var bidBelowTwoAsks = []Command{by(1, limit(1, Buy, 99, 5)), by(2, limit(2, Sell, 100, 2)), by(3, limit(3, Sell, 101, 4))}

var amendScenarios = []scenario{
	{
		name:     "less quantity keeps the place",
		setup:    threeBidsAt100,
		cmd:      amend(2, 100, 1),
		want:     []Event{evAmended(7, 2, Buy, 100, 1, 1, 5, 3)},
		wantBids: []Level{lvl(100, 5, 3)},
		wantOrders: map[OrderID]Order{
			2: {ID: 2, Side: Buy, Type: Limit, TIF: GTC, Price: 100, Qty: 1, Remaining: 1, Timestamp: setupTS(1), RestedSeq: 4},
		},
	},
	{
		name:  "an order with less quantity still trades before a later one",
		setup: slices.Concat(threeBidsAt100, []Command{amend(2, 100, 1)}),
		cmd:   limit(9, Sell, 100, 3),
		want: []Event{
			evAccepted(8, 9, Sell, 100, 3),
			evTrade(9, 9, 1, Sell, 100, 1, 4, 2),
			evTrade(10, 9, 2, Sell, 100, 1, 3, 1),
			evTrade(11, 9, 3, Sell, 100, 1, 2, 1),
		},
		wantBids: []Level{lvl(100, 2, 1)},
	},
	{
		name:  "more quantity goes to the back of the queue",
		setup: threeBidsAt100,
		cmd:   amend(1, 100, 4),
		want: []Event{
			evRequeued(7, 1, Buy, 100, 4, 4),
			evDequeued(8, 1, Buy, 100, 1, 5, 2),
			evRested(9, 1, Buy, 100, 4, 9, 3),
		},
		wantBids: []Level{lvl(100, 9, 3)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 100, Qty: 4, Remaining: 4, Timestamp: setupTS(0), RestedSeq: 9},
		},
	},
	{
		name:  "more quantity for the only order of a level",
		setup: []Command{limit(1, Sell, 100, 5)},
		cmd:   amend(1, 100, 9),
		want: []Event{
			evRequeued(3, 1, Sell, 100, 9, 9),
			evDequeued(4, 1, Sell, 100, 5, 0, 0),
			evRested(5, 1, Sell, 100, 9, 9, 1),
		},
		wantAsks: []Level{lvl(100, 9, 1)},
	},
	{
		name:  "another price goes behind the orders there, also with less quantity",
		setup: []Command{limit(1, Buy, 100, 5), limit(2, Buy, 101, 3)},
		cmd:   amend(1, 101, 4),
		want: []Event{
			evRequeued(5, 1, Buy, 101, 4, 4),
			evDequeued(6, 1, Buy, 100, 5, 0, 0),
			evRested(7, 1, Buy, 101, 4, 7, 2),
		},
		wantBids: []Level{lvl(101, 7, 2)},
	},
	{
		name:     "the quantity counts what has traded",
		setup:    bidPartlyFilled,
		cmd:      amend(1, 100, 4),
		want:     []Event{evAmended(5, 1, Buy, 100, 4, 2, 2, 1)},
		wantBids: []Level{lvl(100, 2, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 100, Qty: 4, Filled: 2, Remaining: 2, Timestamp: setupTS(0), RestedSeq: 2},
		},
	},
	{
		name:  "what has traded stays with an order that queues again",
		setup: bidPartlyFilled,
		cmd:   amend(1, 98, 9),
		want: []Event{
			evRequeued(5, 1, Buy, 98, 9, 7),
			evDequeued(6, 1, Buy, 100, 3, 0, 0),
			evRested(7, 1, Buy, 98, 7, 7, 1),
		},
		wantBids: []Level{lvl(98, 7, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 98, Qty: 9, Filled: 2, Remaining: 7, Timestamp: setupTS(0), RestedSeq: 7},
		},
	},
	{
		name:     "as much as has traded ends the order",
		setup:    bidPartlyFilled,
		cmd:      amend(1, 100, 2),
		want:     []Event{evEnded(5, 1, Buy, 100, 3, 0, 0)},
		wantGone: []OrderID{1},
		wantQty:  map[OrderID]orderQty{1: {Accepted: 5, Traded: 2, Canceled: 3}},
	},
	{
		name:     "less than has traded ends the order, and a price that crosses trades nothing",
		setup:    slices.Concat(bidPartlyFilled, []Command{limit(2, Sell, 110, 4)}),
		cmd:      amend(1, 110, 1),
		want:     []Event{evEnded(7, 1, Buy, 100, 3, 0, 0)},
		wantAsks: []Level{lvl(110, 4, 1)},
		wantGone: []OrderID{1},
	},
	{
		name:  "a price that crosses trades at the resting price, and the rest rests",
		setup: bidBelowTwoAsks,
		cmd:   amend(1, 100, 5),
		want: []Event{
			evRequeued(7, 1, Buy, 100, 5, 5),
			evDequeued(8, 1, Buy, 99, 5, 0, 0),
			evTrade(9, 1, 2, Buy, 100, 2, 0, 0),
			evRested(10, 1, Buy, 100, 3, 3, 1),
		},
		wantBids: []Level{lvl(100, 3, 1)},
		wantAsks: []Level{lvl(101, 4, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Owner: 1, Price: 100, Qty: 5, Filled: 2, Remaining: 3, Timestamp: setupTS(0), RestedSeq: 10},
		},
	},
	{
		name:  "a price that crosses can fill the order",
		setup: bidBelowTwoAsks,
		cmd:   amend(1, 102, 6),
		want: []Event{
			evRequeued(7, 1, Buy, 102, 6, 6),
			evDequeued(8, 1, Buy, 99, 5, 0, 0),
			evTrade(9, 1, 2, Buy, 100, 2, 0, 0),
			evTrade(10, 1, 3, Buy, 101, 4, 0, 0),
		},
		wantGone: []OrderID{1, 2, 3},
		wantQty:  map[OrderID]orderQty{1: {Accepted: 6, Traded: 6}},
	},
	{
		name:  "an order that reaches one of its owner's is canceled there",
		setup: slices.Concat(bidBelowTwoAsks, []Command{by(1, limit(4, Sell, 101, 1)), cancel(3)}),
		cmd:   amend(1, 101, 5),
		want: []Event{
			evRequeued(10, 1, Buy, 101, 5, 5),
			evDequeued(11, 1, Buy, 99, 5, 0, 0),
			evTrade(12, 1, 2, Buy, 100, 2, 0, 0),
			evSelfTrade(13, 1, Buy, 101, 3),
		},
		wantAsks: []Level{lvl(101, 1, 1)},
		wantGone: []OrderID{1},
		wantQty:  map[OrderID]orderQty{1: {Accepted: 5, Traded: 2, Canceled: 3}},
	},
	{
		name:  "an amend can allow the order to trade with its owner's",
		setup: []Command{by(1, limit(1, Buy, 99, 5)), by(1, limit(2, Sell, 100, 5))},
		cmd:   allowed(amend(1, 100, 5)),
		want: []Event{
			evRequeued(5, 1, Buy, 100, 5, 5),
			evDequeued(6, 1, Buy, 99, 5, 0, 0),
			evTrade(7, 1, 2, Buy, 100, 5, 0, 0),
		},
		wantGone: []OrderID{1, 2},
	},
	{
		name:     "the price and quantity it has change nothing",
		setup:    threeBidsAt100,
		cmd:      amend(1, 100, 1),
		wantBids: []Level{lvl(100, 6, 3)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: GTC, Price: 100, Qty: 1, Remaining: 1, Timestamp: setupTS(0), RestedSeq: 2},
		},
	},
	{
		name:     "an order that does not rest",
		setup:    threeBidsAt100,
		cmd:      amend(9, 100, 1),
		want:     []Event{evRejected(7, 9, ReasonUnknownOrder)},
		wantBids: []Level{lvl(100, 6, 3)},
	},
	{
		name:     "an invalid price",
		setup:    threeBidsAt100,
		cmd:      amend(1, MaxPrice+1, 1),
		want:     []Event{evRejected(7, 1, ReasonInvalidPrice)},
		wantBids: []Level{lvl(100, 6, 3)},
	},
}

var postOnlyScenarios = []scenario{
	{
		name:     "one that does not cross rests",
		setup:    []Command{limit(1, Sell, 101, 2)},
		cmd:      postOnly(2, Buy, 100, 5),
		want:     []Event{evAccepted(3, 2, Buy, 100, 5), evRested(4, 2, Buy, 100, 5, 5, 1)},
		wantBids: []Level{lvl(100, 5, 1)},
		wantAsks: []Level{lvl(101, 2, 1)},
		wantOrders: map[OrderID]Order{
			2: {ID: 2, Side: Buy, Type: Limit, TIF: PostOnly, Price: 100, Qty: 5, Remaining: 5, Timestamp: cmdTS, RestedSeq: 4},
		},
	},
	{
		name:     "one at the best opposite price is rejected",
		setup:    []Command{limit(1, Sell, 101, 2)},
		cmd:      postOnly(2, Buy, 101, 5),
		want:     []Event{evRejected(3, 2, ReasonWouldTrade)},
		wantAsks: []Level{lvl(101, 2, 1)},
		wantGone: []OrderID{2},
	},
	{
		name:     "one that reaches its owner's order is rejected too",
		setup:    []Command{by(1, limit(1, Buy, 100, 2))},
		cmd:      by(1, postOnly(2, Sell, 99, 5)),
		want:     []Event{evRejected(3, 2, ReasonWouldTrade)},
		wantBids: []Level{lvl(100, 2, 1)},
	},
	{
		name:  "it trades when another order reaches it",
		setup: []Command{postOnly(1, Buy, 100, 5)},
		cmd:   limit(2, Sell, 100, 2),
		want: []Event{
			evAccepted(3, 2, Sell, 100, 2),
			evTrade(4, 2, 1, Sell, 100, 2, 3, 1),
		},
		wantBids: []Level{lvl(100, 3, 1)},
	},
	{
		name:     "an amend that would make it trade leaves it as it was",
		setup:    []Command{postOnly(1, Buy, 100, 5), limit(2, Buy, 100, 1), limit(3, Sell, 101, 2)},
		cmd:      amend(1, 101, 9),
		want:     []Event{evRejected(7, 1, ReasonWouldTrade)},
		wantBids: []Level{lvl(100, 6, 2)},
		wantAsks: []Level{lvl(101, 2, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: PostOnly, Price: 100, Qty: 5, Remaining: 5, Timestamp: setupTS(0), RestedSeq: 2},
		},
	},
	{
		name:  "an amend that does not cross queues it again, still PostOnly",
		setup: []Command{postOnly(1, Buy, 99, 5), limit(2, Sell, 101, 2)},
		cmd:   amend(1, 100, 5),
		want: []Event{
			evRequeued(5, 1, Buy, 100, 5, 5),
			evDequeued(6, 1, Buy, 99, 5, 0, 0),
			evRested(7, 1, Buy, 100, 5, 5, 1),
		},
		wantBids: []Level{lvl(100, 5, 1)},
		wantAsks: []Level{lvl(101, 2, 1)},
		wantOrders: map[OrderID]Order{
			1: {ID: 1, Side: Buy, Type: Limit, TIF: PostOnly, Price: 100, Qty: 5, Remaining: 5, Timestamp: setupTS(0), RestedSeq: 7},
		},
	},
}
