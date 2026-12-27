package engine

import (
	"fmt"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/sHyanorn/matching-engine/book"
)

// BenchmarkTradesHeld measures what the trades a symbol holds add to its
// snapshots and starts (D091): of a symbol with trades and no orders, the
// time to build a snapshot and write it with an fsync, which the
// snapshotter does after each sealed segment, and the time to restore it,
// which a start does.
func BenchmarkTradesHeld(b *testing.B) {
	for _, n := range []int{0, 25_000, 100_000, 250_000, 1_000_000} {
		m := newMarket("A", 0, layout16, Config{History: 1, Trades: max(n, 1)}, newClientIDs(0))
		m.counter = uint64(2*n + 2)
		evs, sides := make([]book.Event, 1), []tradeSides{{taker: 1, maker: 2}}
		for i := range n {
			evs[0] = book.Event{Seq: uint64(i + 1), Timestamp: int64(i), Kind: book.EventTrade, Side: book.Buy,
				OrderID: layout16.orderID(uint64(2*i+1), 0), MakerID: layout16.orderID(uint64(2*i+2), 0), Price: 100, Qty: 1}
			m.tape.record(evs, sides)
		}
		m.book, _ = book.Restore(nil, nil, 0, uint64(n))
		snap, err := m.appendSnapshot(nil, 1)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("trades=%d/save", n), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "snap")
			for b.Loop() {
				snap, err := m.appendSnapshot(nil, 1)
				if err != nil {
					b.Fatal(err)
				}
				if err := writeFileSync(path, snap); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(snap)), "file-bytes")
			b.ReportMetric(float64(cap(m.tape.ring))*float64(unsafe.Sizeof(Trade{})), "held-bytes")
		})
		b.Run(fmt.Sprintf("trades=%d/restore", n), func(b *testing.B) {
			for b.Loop() {
				got := newMarket("A", 0, layout16, Config{History: 1, Trades: max(n, 1)}, newClientIDs(0))
				if _, err := got.restore(snap); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
