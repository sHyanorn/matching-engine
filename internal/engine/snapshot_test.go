package engine

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// testMarket returns a market of symbol "A" at index 3, with no log, that
// remembers history finished orders.
func testMarket(history int) *market {
	return testMarketNaming(history, 0)
}

// testMarketNaming is testMarket with a retention of client_ids.
func testMarketNaming(history int, retention int64) *market {
	m := newMarket("A", 3, layout16, Config{History: history, Trades: history, QueueSize: 1}, newClientIDs(retention))
	m.log = &cmdLog{}
	return m
}

// stepReply is what a market answers one command with.
type stepReply struct {
	id     book.OrderID
	events []book.Event
	status OrderStatus
	found  bool
	err    string
}

// step handles one command sent by rec.account as process does, without a
// log: a new order whose account and client_id name an order is answered
// with that order, any other command applied. It reports whether the
// command was applied, and so would be logged.
func step(m *market, rec logRecord) (stepReply, bool) {
	c := rec.cmd
	var n *name
	if rec.clientID != "" && c.Kind == book.CommandNewOrder {
		var held bool
		if n, held = m.names.table.claim(rec.account, rec.clientID, c, true); held {
			r := request{kind: reqRetry, name: n}
			if !n.asks(m.layout, c) {
				r.kind = reqReused
			}
			resp := m.retry(&r)
			return stepReply{id: resp.id, status: resp.status, found: resp.err == nil, err: fmt.Sprint(resp.err)}, false
		}
	}
	if c.Kind == book.CommandNewOrder {
		m.counter = max(m.counter, m.layout.counter(c.OrderID))
	}
	st, err := m.apply(rec, n)
	return stepReply{events: slices.Clone(m.out), status: st, found: st.ID != 0, err: fmt.Sprint(err)}, true
}

// marketStream returns n random commands for the symbol at index 3: orders
// of every type from three accounts, some named by a client_id and some
// sent again with the same name, with the same or other fields, and
// cancels by the owner, by the operator, by another account and of unknown
// orders, amends by the owner and by another account, some of them sent
// again, and halts and resumptions, which hold no logged order up. Every
// other order may trade with those of its own account. Some orders have a stop
// price, and amends change those of the parked ones, or do not fit their order.
func marketStream(seed uint64, n int) []logRecord {
	r := rand.New(rand.NewPCG(seed, 0x5a4))
	var recs []logRecord
	var placed []logRecord
	counter := uint64(0)
	// The market the commands make, for amends to name what rests and how
	// often it was amended.
	made := testMarket(1000)
	for done := 0; len(recs) < n; {
		for ; done < len(recs); done++ {
			step(made, recs[done])
		}
		acct := Account(1 + r.IntN(3))
		switch k := r.IntN(100); {
		case k < 25 && len(placed) > 0:
			p := placed[r.IntN(len(placed))]
			kind := book.CommandCancel
			switch r.IntN(8) {
			case 0, 1:
				acct = p.account + 10 // a stranger
			case 2:
				kind, acct = book.CommandOperatorCancel, 0
			default:
				acct = p.account
			}
			recs = append(recs, logRecord{cmd: book.Command{Kind: kind, OrderID: p.cmd.OrderID, Timestamp: int64(len(recs))}, account: acct})
		case k == 25:
			kind := commandHalt
			if r.IntN(2) == 0 {
				kind = commandResume
			}
			recs = append(recs, logRecord{cmd: book.Command{Kind: kind, Timestamp: int64(len(recs))}})
		case k < 28:
			recs = append(recs, logRecord{cmd: book.Command{Kind: book.CommandCancel, OrderID: makeOrderID(counter+5, 3), Timestamp: int64(len(recs))}, account: acct})
		case k < 36 && len(placed) > 0:
			// A retry of a named order, now and then with another quantity.
			p := placed[r.IntN(len(placed))]
			if p.clientID == "" {
				continue
			}
			counter++
			p.cmd.OrderID, p.cmd.Timestamp = makeOrderID(counter, 3), int64(len(recs))
			switch r.IntN(6) {
			case 0, 1:
				p.cmd.Qty++
			case 2:
				p.cmd.StopPrice++
			}
			if p.cmd.Validate() != book.ReasonNone {
				continue
			}
			recs = append(recs, p)
		case k < 46 && len(made.orders.open) > 0:
			// Of an order that rests, or now and then of a finished one.
			resting := made.book.Stops(made.book.Orders(nil))
			st, _ := made.orders.lookup(resting[r.IntN(len(resting))].ID)
			if len(made.orders.finished.ring) > 0 && r.IntN(8) == 0 {
				st = made.orders.finished.ring[r.IntN(len(made.orders.finished.ring))].OrderStatus
			}
			rec := logRecord{account: st.Account(), amend: st.Amends + 1, cmd: book.Command{
				Kind: book.CommandAmend, OrderID: st.ID, Price: max(1, st.Price), Qty: st.Qty, Timestamp: int64(len(recs)), AllowSelfTrade: r.IntN(2) == 0,
			}}
			if r.IntN(2) == 0 {
				rec.cmd.Price = book.Price(995 + r.IntN(11))
			}
			if r.IntN(4) > 0 {
				rec.cmd.Qty = book.Qty(1 + r.IntN(12))
			}
			if st.State == StateParked {
				rec.cmd.Price, rec.cmd.StopPrice = st.Price, st.StopPrice
				switch r.IntN(4) {
				case 0:
					rec.cmd.StopPrice = book.Price(990 + r.IntN(21))
				case 1:
					if st.Type == book.Limit {
						rec.cmd.Price++
					}
				}
			}
			if r.IntN(15) == 0 { // for a parked order as if it were in the book, or the other way round
				rec.cmd.StopPrice = 1000 - rec.cmd.StopPrice
				rec.cmd.Price = max(1, rec.cmd.Price)
			}
			if rec.cmd.Validate() != book.ReasonNone {
				continue
			}
			switch r.IntN(12) {
			case 0:
				rec.account += 10
			case 1:
				rec.amend = uint32(r.IntN(4))
			}
			recs = append(recs, rec)
			if r.IntN(4) == 0 { // its answer was lost
				rec.cmd.Timestamp++
				recs = append(recs, rec)
			}
		default:
			counter++
			c := book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(counter, 3), Side: book.Side(1 + r.IntN(2)),
				Type: book.Limit, TIF: book.GTC, Price: book.Price(995 + r.IntN(11)), Qty: book.Qty(1 + r.IntN(9)), Timestamp: int64(len(recs)),
				Owner: uint32(acct), AllowSelfTrade: counter%2 == 0}
			switch r.IntN(10) {
			case 0:
				c.TIF = book.IOC
			case 1:
				c.TIF = book.FOK
			case 2:
				c.Type, c.TIF, c.Price = book.Market, book.IOC, 0
			case 3:
				c.Type, c.TIF, c.Price = book.Market, book.FOK, 0
			case 4:
				c.TIF = book.PostOnly
			case 5, 6:
				// Beside the prices of the book, on the side where a trade has yet
				// to reach it most often.
				off := book.Price(r.IntN(9) - 2)
				if c.StopPrice = 1000 + off; c.Side == book.Sell {
					c.StopPrice = 1000 - off
				}
				if r.IntN(3) == 0 {
					c.Type, c.TIF, c.Price = book.Market, book.IOC, 0
				}
			}
			rec := logRecord{cmd: c, account: acct}
			if r.IntN(3) == 0 {
				rec.clientID = fmt.Sprintf("c-%d", r.IntN(40))
			}
			recs = append(recs, rec)
			placed = append(placed, rec)
		}
	}
	return recs
}

// snapshotOf encodes m's snapshot after covered records.
func snapshotOf(t testing.TB, m *market, covered uint64) []byte {
	t.Helper()
	b, err := m.appendSnapshot(nil, covered)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// restored restores snapshot b into a new market under history.
func restored(t testing.TB, b []byte, history int) *market {
	t.Helper()
	m := testMarket(history)
	if _, err := m.restore(b); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestSnapshotOfParkedOrders: to write parked orders allocates no more often
// than to write as many resting ones. A list that grew order by order was
// copied so often that a snapshot took a third more memory (D176).
func TestSnapshotOfParkedOrders(t *testing.T) {
	allocations := func(stop book.Price) float64 {
		m := testMarket(1)
		for i := range uint64(10_000) {
			step(m, logRecord{account: 1, cmd: book.Command{Kind: book.CommandNewOrder, OrderID: makeOrderID(i+1, 3), Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 5, StopPrice: stop, Qty: 1, Owner: 1}})
		}
		return testing.AllocsPerRun(5, func() { snapshotOf(t, m, 1) })
	}
	if resting, parked := allocations(0), allocations(10); parked > resting {
		t.Errorf("%v allocations with parked orders and %v with resting ones", parked, resting)
	}
}

// TestSnapshotRoundTrip restores a market from its snapshot at random
// points along random streams, under history limits that keep the ring of
// finished orders growing and that wrap it. Each restored market must have
// the original's state, names, counter and snapshot, then answer the next
// 1,000 commands as the original did.
func TestSnapshotRoundTrip(t *testing.T) {
	for _, history := range []int{50, 3000} {
		for seed := range uint64(4) {
			retention := int64(seed%2) * 300 // of the stream's 40 client_ids a third of the orders use
			const n, after = 12_000, 1_000
			recs := marketStream(seed, n+after)
			r := rand.New(rand.NewPCG(seed, 7))
			cuts := map[int]bool{0: true, 1: true, n: true}
			for len(cuts) < 12 {
				cuts[r.IntN(n)] = true
			}
			m := testMarketNaming(history, retention)
			replies := make([]stepReply, len(recs))
			type cut struct {
				at    int
				snap  []byte
				dump  []byte
				names []heldName
			}
			var made []cut
			logged := uint64(0)
			for i, rec := range recs {
				if cuts[i] {
					made = append(made, cut{i, snapshotOf(t, m, logged), dumpMarket(m), namesOf(m)})
				}
				var applied bool
				if replies[i], applied = step(m, rec); applied {
					logged++
				}
			}
			for _, c := range made {
				rm := testMarketNaming(history, retention)
				covered, err := rm.restore(c.snap)
				if err != nil {
					t.Fatalf("history %d, seed %d, cut %d: %v", history, seed, c.at, err)
				}
				if again := snapshotOf(t, rm, covered); !bytes.Equal(dumpMarket(rm), c.dump) || !bytes.Equal(again, c.snap) || !slices.Equal(namesOf(rm), c.names) {
					t.Fatalf("history %d, seed %d, cut %d: restored state or snapshot differs", history, seed, c.at)
				}
				if err := rm.book.CheckInvariants(); err != nil {
					t.Fatal(err)
				}
				for i := c.at; i < c.at+after; i++ {
					if got, _ := step(rm, recs[i]); !replyEqual(got, replies[i]) {
						t.Fatalf("history %d, seed %d, cut %d: command %d %+v answered\n%+v\nwant\n%+v", history, seed, c.at, i, recs[i], got, replies[i])
					}
				}
			}
			if len(m.orders.open) == 0 || len(m.orders.finished.ring) == 0 || len(namesOf(m)) == 0 {
				t.Fatalf("seed %d: the stream leaves %d open orders, %d finished and %d names; want some of each",
					seed, len(m.orders.open), len(m.orders.finished.ring), len(namesOf(m)))
			}
		}
	}
}

func replyEqual(a, b stepReply) bool {
	return a.id == b.id && slices.Equal(a.events, b.events) && a.status == b.status && a.found == b.found && a.err == b.err
}

// TestSnapshotUnderAnotherHistory restores a full ring of finished orders
// under a smaller and a larger limit: the newest orders are kept, oldest
// first, as many as both limits allow.
func TestSnapshotUnderAnotherHistory(t *testing.T) {
	m := testMarket(100)
	for _, rec := range marketStream(9, 5_000) {
		step(m, rec)
	}
	if len(m.orders.finished.ring) != 100 || m.orders.finished.next == 0 {
		t.Fatalf("ring of %d, next %d; want a full ring that wrapped", len(m.orders.finished.ring), m.orders.finished.next)
	}
	newest := slices.Concat(m.orders.finished.ring[m.orders.finished.next:], m.orders.finished.ring[:m.orders.finished.next])
	snap := snapshotOf(t, m, 1)
	for _, h := range []int{30, 100, 2000} {
		rm := restored(t, snap, h)
		want := newest[len(newest)-min(h, 100):]
		got := slices.Concat(rm.orders.finished.ring[rm.orders.finished.next:], rm.orders.finished.ring[:rm.orders.finished.next])
		if !slices.Equal(got, want) || cap(rm.orders.finished.ring) != ringCap(len(want), h) {
			t.Errorf("history %d: kept %d finished orders, capacity %d; want the newest %d, capacity %d", h, len(got), cap(rm.orders.finished.ring), len(want), ringCap(len(want), h))
		}
		for i, s := range rm.orders.finished.ring {
			if rm.orders.index[s.ID] != i {
				t.Fatalf("history %d: order %d indexed at %d, lies at %d", h, s.ID, rm.orders.index[s.ID], i)
			}
		}
	}
}

// TestSnapshotRefusals: a snapshot with any byte changed or cut short, of
// another version, or for another symbol, index or ID layout is refused,
// and never half restored.
func TestSnapshotRefusals(t *testing.T) {
	m := testMarket(100)
	for _, rec := range marketStream(5, 600) {
		step(m, rec)
	}
	snap := snapshotOf(t, m, 600)
	for i := range snap {
		bad := slices.Clone(snap)
		bad[i] ^= 0xff
		if _, err := testMarket(100).restore(bad); err == nil {
			t.Fatalf("byte %d of %d flipped: restored", i, len(snap))
		}
	}
	for n := range len(snap) {
		if _, err := testMarket(100).restore(snap[:n]); err == nil {
			t.Fatalf("cut to %d of %d bytes: restored", n, len(snap))
		}
	}
	version := func(v uint16) []byte {
		b := slices.Clone(snap)
		binary.LittleEndian.PutUint16(b[len(snapMagic):], v)
		binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.Checksum(b[:len(b)-4], castagnoli))
		return b
	}
	for _, tc := range []struct {
		name string
		m    *market
		snap []byte
		want string
	}{
		{"version 0", testMarket(100), version(0), "snapshot version 0, this engine reads 1 to 5"},
		{"version 6", testMarket(100), version(6), "snapshot version 6, this engine reads 1 to 5"},
		{"other symbol", newMarket("B", 3, layout16, Config{History: 100, Trades: 100}, newClientIDs(0)), snap, `for symbol "A" at index 3`},
		{"other index", newMarket("A", 4, layout16, Config{History: 100, Trades: 100}, newClientIDs(0)), snap, `configured "A" at index 4`},
		{"other ID layout", newMarket("A", 3, layout8, Config{History: 100, Trades: 100}, newClientIDs(0)), snap, "in 16 bits of an order ID"},
	} {
		if _, err := tc.m.restore(tc.snap); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
		if tc.m.book.LastSeq() != 0 || len(tc.m.orders.open) != 0 {
			t.Errorf("%s: a refused snapshot changed the market", tc.name)
		}
	}
}

// FuzzSnapshotFile restores arbitrary bytes, with the checksum made to
// match so that the fuzzer reaches the sections. It must never panic, and
// a snapshot it restores must give a snapshot that restores to the same
// state and itself.
func FuzzSnapshotFile(f *testing.F) {
	for _, n := range []int{0, 1, 12, 50} {
		m := testMarket(30)
		for _, rec := range marketStream(uint64(n), n) {
			step(m, rec)
		}
		f.Add(snapshotOf(f, m, uint64(n)))
	}
	for _, path := range []string{"snapshot1/BTC-USD.0000000000000004.snap", "v021/BTC-USD.000000000000008b.snap", "v040/BTC-USD.00000000000000ee.snap", "v050/BTC-USD.00000000000000ed.snap"} {
		b, err := os.ReadFile(filepath.Join("testdata", path))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) >= 4 {
			binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.Checksum(b[:len(b)-4], castagnoli))
		}
		m := testMarket(30)
		covered, err := m.restore(b)
		if err != nil {
			return
		}
		if err := m.book.CheckInvariants(); err != nil {
			t.Fatal(err)
		}
		m.names.advance(0) // a record dates the names of a version 1 snapshot
		once := snapshotOf(t, m, covered)
		again := restored(t, once, 30)
		if !bytes.Equal(snapshotOf(t, again, covered), once) || !bytes.Equal(dumpMarket(again), dumpMarket(m)) {
			t.Fatal("a restored snapshot does not restore to itself")
		}
	})
}
