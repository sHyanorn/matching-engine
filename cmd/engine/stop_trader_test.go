package main

import (
	"fmt"
	"slices"
	"testing"
)

// The stop orders of the kill tests' traders. A trader is not told when its
// order is triggered, so it goes on as if it were parked until an answer says
// otherwise. checkStops works out from the trades which orders must have been
// triggered, and compares the engine with that.

// stopOrder is what a sentOrder with a stop price has besides.
type stopOrder struct {
	market bool
	price  int64
	qty    int64  // when it was last known to be parked
	parked bool   // as far as the trader knows
	since  uint64 // the Seq from which it has waited at price, 0 if the answer that had it was lost
	before []wait // the times it waited until the trader amended it

	refused  bool   // an amend was refused because the order was triggered
	after    int    // the amends since the trader knows that
	canceled uint64 // the Seq of the owner's cancel
	doubt    bool   // the answer to that was lost, so it can have been triggered before
	done     bool   // triggered, or ended before that

	triggered bool // as checkStops found
}

// wait is a time during which a stop order waited at price, between two Seqs
// that are not part of it.
type wait struct {
	price    int64
	from, to uint64
}

func (o *sentOrder) isParked() bool { return o.stop != nil && o.stop.parked }

// newStop makes o a stop order, most often one that the last trade has not
// reached.
func (w *trader) newStop(o *sentOrder) {
	o.stop = &stopOrder{market: w.rng.IntN(3) == 0, price: w.stopPrice(o.side), qty: o.qty}
	if o.stop.market {
		o.price = 0
	}
}

func (w *trader) stopPrice(side string) int64 {
	if side == "buy" {
		return 100 + w.rng.Int64N(8)
	}
	return 100 - w.rng.Int64N(8)
}

// placedStop notes the answer r to stop order o, as placed does for any order.
func (o *sentOrder) placedStop(r orderReply) {
	o.open = false
	if o.reason == "stop_reached" {
		o.events, o.stop.done = 1, true
		return
	}
	o.events, o.stop.parked = 2, true // accepted and parked
	if n := len(r.Events); n > 0 {
		o.stop.since = r.Events[n-1].Seq
	} else if o.canceled {
		o.canceled, o.reason = false, "" // for checkStops to find out
	}
}

// changedStop notes amend a of o, which was done while o was parked, from the
// answer r to it.
func (o *sentOrder) changedStop(a lostAmend, r orderReply) {
	s := o.stop
	kept := a.price == o.price && a.stop == s.price && a.qty < s.qty
	if o.events++; !kept {
		o.events++ // parked again
	}
	from := s.since
	s.since = 0
	if n := len(r.Events); n > 0 {
		s.before = append(s.before, wait{s.price, from, r.Events[0].Seq})
		s.since = r.Events[n-1].Seq
	}
	o.price, o.qty, s.price, s.qty = a.price, a.qty, a.stop, a.qty
}

// refusedAmend notes that the amend of o was refused with code, which used up
// its number, and reports whether that is so.
func (o *sentOrder) refusedAmend(code string) bool {
	if o.stop == nil || (code != "stop_reached" && code != "amend_mismatch") {
		return false
	}
	o.amends++
	o.events++ // rejected
	if code == "amend_mismatch" {
		o.stop.parked, o.stop.refused = false, true
	}
	return true
}

// stops counts what checkStops found.
type stops struct {
	triggered, refused, amended, canceled int
}

// checkStops finds the stop orders of w that trades have reached since the last
// check. Each of these must have been triggered, once, and no other: the
// engine lists it as parked or not, and checkOrder and the count of the
// book's events do the rest. No order may be parked whose stop price the last
// trade has reached.
func (f *floor) checkStops(t *testing.T, base string, w *trader) {
	t.Helper()
	for _, o := range w.orders {
		s := o.stop
		if s == nil || s.done {
			continue
		}
		tape := f.tape[o.symbol]
		reached := func(price int64, from, to uint64) bool {
			i, _ := slices.BinarySearchFunc(tape, from, func(tr fill, seq uint64) int { return int(tr.Seq) - int(seq) })
			return slices.ContainsFunc(tape[i:], func(tr fill) bool {
				return tr.Seq < to && (o.side == "buy" && tr.Price >= price || o.side == "sell" && tr.Price <= price)
			})
		}
		for _, b := range s.before {
			f.stops.amended++
			if b.from > 0 && reached(b.price, b.from, b.to) {
				t.Errorf("order %d was amended as a parked one at Seq %d, and a trade had reached %d since %d", o.id, b.to, b.price, b.from)
			}
		}
		s.before = nil
		var got orderStatus
		decode(t, getOrder(t, w.client, base, o.id), &got)
		parked := got.Status == "parked"
		end := uint64(1 << 62)
		if s.canceled > 0 {
			end = s.canceled
		}
		var triggered bool
		switch {
		case s.since == 0 && !s.doubt:
			triggered = !parked
		case s.doubt && o.taken == 0:
			triggered = false
			if !s.market && (s.since == 0 || reached(s.price, s.since, end)) {
				f.doubts[o.symbol]++ // it can have been triggered, and rested, before the cancel
			}
		default:
			triggered = s.doubt || reached(s.price, s.since, end)
			if !o.canceled && parked == triggered {
				t.Errorf("order %d waits for a trade at %d since Seq %d; one was made: %v; the engine has it as %+v", o.id, s.price, s.since, triggered, got)
			}
		}
		if s.refused && !triggered {
			t.Errorf("an amend of order %d was refused as if it had been triggered, and no trade reached %d since Seq %d", o.id, s.price, s.since)
		}
		if n := len(tape); parked && n > 0 && reached(s.price, tape[n-1].Seq, end) {
			t.Errorf("order %d is parked, and the last trade %+v has reached its stop price %d", o.id, tape[n-1], s.price)
		}
		if !triggered {
			if s.canceled > 0 || s.doubt {
				s.parked, s.done = false, true
				f.stops.canceled++
			}
			if s.since == 0 && parked {
				s.since = f.seq(t, base, o.symbol) // no trade has reached it so far
			}
			continue
		}
		s.parked, s.done, s.triggered = false, true, true
		f.stops.triggered++
		if s.refused {
			f.stops.refused++
		}
		o.events++ // triggered
		if s.after > 0 || o.taken < s.qty {
			o.events++ // it rested or was canceled
		}
		if got.Status == "canceled" && !o.canceled && (got.Reason == "self_trade" || s.market && got.Reason == "ioc_remainder") {
			o.canceled, o.reason = true, got.Reason
		}
	}
}

// seq returns the book's seq of symbol.
func (f *floor) seq(t *testing.T, base, symbol string) uint64 {
	t.Helper()
	var bk bookReply
	decode(t, get(t, f.accounts[0], base+"/v1/books/"+symbol), &bk)
	return bk.Seq
}

// checkTriggers compares the triggers that the stream of an account told of
// with the orders that checkStops found triggered.
func (f *floor) checkTriggers(t *testing.T, account uint32, told map[uint64]int) {
	t.Helper()
	n := 0
	for id, o := range f.byID {
		if o.account != account || o.stop == nil {
			continue
		}
		want := 0
		if o.stop.triggered {
			want = 1
		}
		n += want
		if told[id] != want && !o.stop.doubt {
			t.Errorf("the stream of account %d told %d times that order %d was triggered, want %d", account, told[id], id, want)
		}
	}
	if account == 3 && n < 50 {
		t.Errorf("only %d triggers told", n)
	}
}

func (s *stops) String() string {
	return fmt.Sprintf("%d stop orders triggered, %d of them before an amend that was then refused, %d canceled before that, %d amends while parked", s.triggered, s.refused, s.canceled, s.amended)
}
