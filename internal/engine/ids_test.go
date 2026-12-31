package engine

import (
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// makeOrderID, symbolIndexOf and counterOf are the layout of a new data
// directory.
func makeOrderID(counter uint64, sym int) book.OrderID { return layout16.orderID(counter, sym) }
func symbolIndexOf(id book.OrderID) int                { return layout16.symbol(id) }
func counterOf(id book.OrderID) uint64                 { return layout16.counter(id) }

func TestOrderIDLayout(t *testing.T) {
	for _, tc := range []struct {
		counter uint64
		sym     int
	}{{1, 0}, {1, 255}, {1, MaxSymbols - 1}, {2, 7}, {1<<37 - 1, 3}} {
		id := makeOrderID(tc.counter, tc.sym)
		if id == 0 || counterOf(id) != tc.counter || symbolIndexOf(id) != tc.sym {
			t.Errorf("makeOrderID(%d, %d) = %d: counter %d, symbol %d", tc.counter, tc.sym, id, counterOf(id), symbolIndexOf(id))
		}
	}
	// The first 2^37 - 1 orders stay exact as a JSON number; the next
	// one would not.
	if id := makeOrderID(1<<37-1, MaxSymbols-1); uint64(id) >= 1<<53 {
		t.Errorf("ID %d is not exact in a float64", id)
	}
	if id := makeOrderID(1<<37, 0); uint64(id) < 1<<53 {
		t.Errorf("ID %d: the bound in ids.go is not tight", id)
	}
	// 31 restores and 2^32 - 1 orders use up no more than that.
	if id := makeOrderID(31*backupIDs+1<<32-1, MaxSymbols-1); uint64(id) >= 1<<53 {
		t.Errorf("ID %d after 31 restores is not exact in a float64", id)
	}
	if symbolIndexOf(book.OrderID(0x1_0000)) != 0 || counterOf(book.OrderID(0x1_0000)) != 1 {
		t.Error("ID 65536 is counter 1 of symbol 0")
	}
	// A data directory with version 2 logs keeps the symbol in 8 bits (D070).
	if id := layout8.orderID(5, 1); id != 1281 || layout8.symbol(id) != 1 || layout8.counter(id) != 5 {
		t.Errorf("layout8: counter 5 of symbol 1 is %d, want 1281", id)
	}
}
