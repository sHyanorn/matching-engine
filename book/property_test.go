package book

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// genCommands returns n reproducible random commands that between them
// reach every path of Apply. Prices cluster tightly around a mid price so
// orders cross and levels fill and empty constantly; IDs are mostly fresh
// but sometimes reuse a recent one, which hits both duplicate rejections
// and legal reuse after a fill or cancel; a share of commands is invalid,
// in every way Validate can report; and a rare market sweep clears one
// side of the book.
func genCommands(seed uint64, n int) []Command {
	r := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	const mid = 10_000
	cmds := make([]Command, 0, n)
	var lastID OrderID
	live := &plainBook{} // the orders that rest, for amends to name
	add := func(ts int64, c Command) {
		cmds = append(cmds, at(ts, c))
		live.apply(cmds[len(cmds)-1])
	}
	recentID := func() OrderID { // an ID near the most recent ones
		if lastID == 0 {
			return 1
		}
		back := OrderID(r.IntN(min(int(lastID), 200)))
		return lastID - back
	}
	for i := range n {
		ts := int64(i + 1)
		roll := r.IntN(100)
		if roll < 25 { // cancel, usually of a recent order
			c := cancel(recentID())
			if roll < 5 {
				c.Kind = CommandOperatorCancel
			}
			add(ts, c)
			continue
		}
		if roll < 28 && len(live.stops) > 0 && r.IntN(2) == 0 { // an amend of a parked order
			o := live.stops[r.IntN(len(live.stops))]
			c := amendStop(o.ID, o.StopPrice, o.Price, o.Qty)
			switch r.IntN(8) {
			case 0: // nothing changes
			case 1, 2:
				c.Qty = max(1, o.Qty/2)
			case 3:
				c.Qty = min(MaxQty, o.Qty+1)
			case 4:
				c.StopPrice = 0
			case 5:
				c.Price = max(1, (MaxPrice-o.Price)%100) // a stop-market order has none
			default:
				c.StopPrice = Price(mid + int(r.NormFloat64()*12))
			}
			add(ts, c)
			continue
		}
		if roll < 31 && len(live.orders) > 0 { // an amend, half of them at the order's price
			o := live.orders[r.IntN(len(live.orders))]
			c := amend(o.ID, o.Price, o.Qty)
			if r.IntN(2) == 0 {
				c.Price = Price(mid + int(r.NormFloat64()*8))
			}
			if r.IntN(8) > 0 {
				c.Qty = max(1, min(MaxQty, o.Qty*Qty(r.IntN(16))/10))
			}
			if r.IntN(50) == 0 {
				c.OrderID = recentID()
			}
			c.AllowSelfTrade = r.IntN(4) == 0
			if r.IntN(20) == 0 { // it is not parked
				c.StopPrice = mid
			}
			add(ts, c)
			continue
		}
		var id OrderID
		if r.IntN(50) == 0 {
			id = recentID()
		} else {
			lastID++
			id = lastID
		}
		side := Buy
		if r.IntN(2) == 0 {
			side = Sell
		}
		if r.IntN(2_000) == 0 {
			// A sweep: a market order that clears the whole opposite side,
			// extreme prices included, so empty sides and market remainders
			// recur throughout the run, not only while the book is filling.
			// It has no owner, so nothing stops it.
			add(ts, market(id, side, MaxQty))
			continue
		}
		price := Price(mid + int(r.NormFloat64()*8))
		switch r.IntN(100) {
		case 0:
			price = 1
		case 1:
			price = MaxPrice
		}
		qty := Qty(1 + r.IntN(50))
		if r.IntN(20) == 0 {
			qty = Qty(1 + r.IntN(1_000))
		}
		owner, allow := uint32(r.IntN(8)), r.IntN(4) == 0 // owner 0 is nobody
		// A stop price is most often on the side of the mid price where a
		// trade has yet to reach it.
		stop := Price(mid + int(r.NormFloat64()*6) + r.IntN(15))
		if side == Sell {
			stop = 2*mid - stop
		}
		var c Command
		switch {
		case roll < 70:
			c = limit(id, side, price, qty)
			switch r.IntN(12) {
			case 0, 1:
				c.TIF = PostOnly
			case 2, 3:
				c.StopPrice = stop
			}
		case roll < 80:
			c = ioc(id, side, price, qty)
		case roll < 87:
			c = fok(id, side, price, qty)
		case roll < 92:
			c = market(id, side, qty)
			if r.IntN(3) == 0 {
				c.StopPrice = stop
			}
		case roll < 95:
			c = marketFOK(id, side, qty)
		default: // invalid in one of several ways
			c = limit(id, side, price, qty)
			switch r.IntN(10) {
			case 0:
				c.Qty = 0
			case 1:
				c.Price = 0
			case 2:
				c.Kind = 9
			case 3:
				c.Type, c.TIF = Market, GTC
			case 4:
				c.OrderID = 0
			case 5:
				c = cancel(recentID())
				c.Qty = 1
			case 6:
				c.Side = 0
			case 7:
				c.Type = 9
			case 8:
				c.TIF = 0
			case 9:
				c.StopPrice = MaxPrice + 1
			}
		}
		if c.Kind == CommandNewOrder {
			c.Owner, c.AllowSelfTrade = owner, allow
		}
		add(ts, c)
	}
	return cmds
}

// TestPropertyRandomCommands is the property test of SPEC §7: it applies
// 100,000 seeded random commands (10,000 with -short). After every command
// it checks CheckInvariants, gap-free Seq and the copied timestamp (apply);
// the command's events against restingModel.step, fed with the resting book
// as the event stream alone describes it (restingModel), so neither the
// expected makers nor their time priority come from the book under test;
// that the book's resting orders equal that model; and, through the ledger,
// quantity conservation of any order whose ID is reused. At the end it checks
// conservation for every order, that the run reached every event kind,
// reason, order type and path it is meant to, and that replaying the
// commands into a fresh book gives the identical event stream and state.
func TestPropertyRandomCommands(t *testing.T) {
	n := 100_000
	if testing.Short() {
		n = 10_000
	}
	cmds := genCommands(1, n)

	type orderKind struct {
		Type OrderType
		TIF  TIF
	}
	b := New()
	model := newRestingModel()
	lg := ledger{}
	var stream []Event
	kinds := map[EventKind]int{}
	reasons := map[Reason]int{}
	accepted := map[orderKind]int{}
	traded := map[orderKind]int{}
	extremes := map[Price]int{}
	// Paths that depend on the book's state rather than on one command; the
	// sweep and empty-side ones must also be reached in the second half, so
	// a long run cannot cover them only near its start.
	var marketRemainder, marketFOKRejected, fokExact int
	var selfFOK, selfAfterTrade, selfAtOnce int
	var unchanged, kept, requeued, amendTrades, amendFilled, amendSelf, amendRefused int
	var sideEmptied, intoEmptySide [2]int // [first half, second half]
	var stopsPerCommand, maxParked int    // the most of each
	var refusedNew, refusedAmend, keptParked, requeuedParked, byAmend int
	var stopRests, stopFills, stopRemainder, stopSelf int
	// The order index grows when half full (D038); a cancel of an order
	// still in its old table looks in both tables and leaves a tombstone.
	var indexGrowths, oldTableCancels int
	maxResting := 0
	for i, c := range cmds {
		half := i * 2 / n
		most := len(model.orders) + 3*len(model.parked) + 4
		bestBefore := [2]*levelNode{b.bids.best, b.asks.best}
		slots := len(b.orders.cur.slots)
		inOld := b.orders.old.slots != nil && b.orders.old.get(c.OrderID) != nil
		_, dup := model.orders[c.OrderID]
		freshNew := c.Validate() == ReasonNone && c.Kind == CommandNewOrder && !dup
		if freshNew && b.side(c.Side.Opposite()).best == nil {
			intoEmptySide[half]++
		}
		if freshNew && c.TIF == FOK && b.available(&c) == c.Qty {
			fokExact++
		}

		evs := apply(t, b, c)
		if err := model.step(c, evs); err != nil {
			t.Fatalf("command %d %+v: %v\nevents:%s", i, c, err, formatEvents(evs))
		}
		if err := model.check(b); err != nil {
			t.Fatalf("command %d %+v: %v", i, c, err)
		}
		if err := lg.record(evs); err != nil {
			t.Fatalf("command %d %+v: %v", i, c, err)
		}
		stream = append(stream, evs...)
		if len(evs) > most {
			t.Fatalf("command %d %+v: %d events, want %d at most", i, c, len(evs), most)
		}

		for _, e := range evs {
			kinds[e.Kind]++
			reasons[e.Reason]++
			if e.Reason == ReasonIOCRemainder && c.Type == Market {
				marketRemainder++
			}
		}
		triggered := 0
		for i, e := range evs {
			if e.Kind != EventTriggered {
				continue
			}
			triggered++
			for _, e := range evs[i+1:] {
				switch {
				case e.Kind == EventTriggered:
					stopFills++
				case e.Kind == EventRested:
					stopRests++
				case e.Reason == ReasonIOCRemainder:
					stopRemainder++
				case e.Reason == ReasonSelfTrade:
					stopSelf++
				default:
					continue
				}
				break
			}
		}
		if triggered > 0 {
			stopsPerCommand = max(stopsPerCommand, triggered)
			if c.Kind == CommandAmend {
				byAmend++
			}
			evs = evs[:slices.IndexFunc(evs, func(e Event) bool { return e.Kind == EventTriggered })] // c's own
		}
		maxParked = max(maxParked, b.stops.index.len())
		if c.Kind == CommandAmend && len(evs) == 0 {
			unchanged++
			continue // the book is as it was
		}
		last := evs[len(evs)-1]
		if c.Kind == CommandNewOrder && last.Reason == ReasonStopReached {
			refusedNew++
		}
		if c.Kind == CommandAmend {
			switch {
			case last.Reason == ReasonStopReached:
				refusedAmend++
			case last.StopPrice() != 0 && last.Requeued():
				requeuedParked++
			case last.Kind == EventAmended && last.StopPrice() != 0:
				keptParked++
			case last.Reason == ReasonWouldTrade:
				amendRefused++
			case evs[0].Kind != EventAmended: // an unknown order, or one that ended
			case !evs[0].Requeued():
				kept++
			case last.Kind == EventTrade:
				amendFilled++
			case last.Reason == ReasonSelfTrade:
				amendSelf++
			case len(evs) > 3:
				amendTrades++
			default:
				requeued++
			}
		} else if last.Reason == ReasonSelfTrade {
			switch {
			case last.Kind == EventRejected:
				selfFOK++
			case len(evs) > 2:
				selfAfterTrade++
			case c.TIF == GTC:
				selfAtOnce++
			}
		}
		if c.Type == Market && c.TIF == FOK && evs[0].Reason == ReasonFOKUnfillable {
			marketFOKRejected++
		}
		if c.Kind == CommandNewOrder && evs[0].Kind == EventAccepted {
			k := orderKind{c.Type, c.TIF}
			accepted[k]++
			if len(evs) > 1 && evs[1].Kind == EventTrade {
				traded[k]++
			}
			if c.Price == 1 || c.Price == MaxPrice {
				extremes[c.Price]++
			}
		}
		bestAfter := [2]*levelNode{b.bids.best, b.asks.best}
		for s, before := range bestBefore {
			if before != nil && bestAfter[s] == nil {
				sideEmptied[half]++
			}
		}
		if len(b.orders.cur.slots) > slots {
			indexGrowths++
		}
		if inOld && c.Kind != CommandNewOrder && evs[0].Kind == EventCanceled {
			oldTableCancels++
		}
		maxResting = max(maxResting, b.orders.len())
	}
	if err := lg.check(b); err != nil {
		t.Fatal(err)
	}

	// The run must have reached everything below, or the generator has
	// drifted and the test proves less than it claims.
	for k := EventAccepted; k <= EventTriggered; k++ {
		if kinds[k] == 0 {
			t.Errorf("no %v events in %d commands", k, n)
		}
	}
	for r := ReasonInvalidCommand; r <= ReasonAmendMismatch; r++ { // every reason
		if reasons[r] == 0 {
			t.Errorf("no %v in %d commands", r, n)
		}
	}
	for _, k := range []orderKind{{Limit, GTC}, {Limit, IOC}, {Limit, FOK}, {Limit, PostOnly}, {Market, IOC}, {Market, FOK}} {
		if accepted[k] == 0 {
			t.Errorf("no accepted %v %v order in %d commands", k.Type, k.TIF, n)
		}
	}
	for _, k := range []orderKind{{Limit, IOC}, {Market, IOC}} { // an accepted FOK always trades
		if traded[k] == 0 {
			t.Errorf("no %v %v order traded in %d commands", k.Type, k.TIF, n)
		}
	}
	for _, p := range []Price{1, MaxPrice} {
		if extremes[p] == 0 {
			t.Errorf("no accepted order at price %d in %d commands", p, n)
		}
	}
	for name, got := range map[string]int{
		"market order remainder canceled":    marketRemainder,
		"market FOK rejected":                marketFOKRejected,
		"FOK that meets its owner's order":   selfFOK,
		"trades, then its owner's order":     selfAfterTrade,
		"GTC stopped before it trades":       selfAtOnce,
		"FOK exactly fillable":               fokExact,
		"side emptied (first half)":          sideEmptied[0],
		"side emptied (second half)":         sideEmptied[1],
		"new order into an empty side (1st)": intoEmptySide[0],
		"new order into an empty side (2nd)": intoEmptySide[1],
		"order index growth":                 indexGrowths,
		"cancel from the index's old table":  oldTableCancels,
		"amend that changes nothing":         unchanged,
		"amend that keeps the place":         kept,
		"amend that queues again":            requeued,
		"amend that trades, then rests":      amendTrades,
		"amend that fills its order":         amendFilled,
		"amend that meets its owner's order": amendSelf,
		"amend of a PostOnly order refused":  amendRefused,
		"stop order refused as reached":      refusedNew,
		"amend to a stop price reached":      refusedAmend,
		"parked order that keeps its place":  keptParked,
		"parked order that loses it":         requeuedParked,
		"stops triggered by an amend":        byAmend,
		"triggered order that rests":         stopRests,
		"triggered order filled":             stopFills,
		"triggered order without a taker":    stopRemainder,
		"triggered order at its owner's":     stopSelf,
	} {
		if got == 0 {
			t.Errorf("path not reached in %d commands: %s", n, name)
		}
	}
	t.Logf("%d commands, %d events, %d trades, up to %d resting orders; sides emptied %d+%d times, FOK exact %d, index grown %d times",
		n, len(stream), kinds[EventTrade], maxResting, sideEmptied[0], sideEmptied[1], fokExact, indexGrowths)
	t.Logf("stops: up to %d parked and up to %d triggered by one command; %d filled, %d rested, %d canceled for want of a maker, %d at their owner's order",
		maxParked, stopsPerCommand, stopFills, stopRests, stopRemainder, stopSelf)
	t.Logf("amends: %d unchanged, %d kept their place, %d queued again without a trade, %d after some, %d filled, %d ended at their owner's order, %d refused, %d ended by their quantity",
		unchanged, kept, requeued, amendTrades, amendFilled, amendSelf, amendRefused, reasons[ReasonAmended])

	// Deterministic replay (SPEC §7): the same commands give the same events
	// and the same book.
	replay := New()
	var again []Event
	for _, c := range cmds {
		again = replay.Apply(c, again)
	}
	if !slices.Equal(stream, again) {
		i := 0
		for i < min(len(stream), len(again)) && stream[i] == again[i] {
			i++
		}
		t.Fatalf("replay diverged at event %d of %d/%d", i, len(stream), len(again))
	}
	if err := sameBook(b, replay); err != nil {
		t.Fatalf("replay: %v", err)
	}
}
