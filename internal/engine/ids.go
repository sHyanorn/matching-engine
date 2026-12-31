package engine

import "github.com/sHyanorn/matching-engine/book"

// An order ID is one engine-wide counter value shifted left by the bits of
// its layout, with the index of the order's symbol in those low bits
// (D065):
//
//	id = counter<<bits | symbolIndex
//
// Every ID is unique across symbols because the counter is shared (D007),
// and DELETE or GET /v1/orders/{id}, which name no symbol, are routed to
// the right book from the ID alone, with no lookup table and no lock.
// A data directory keeps the layout of its logs, whose headers record it
// (D066): 16 bits, or 8 in one made by v0.1.0 (D070). With 16
// bits, IDs stay below 2^53, exact in JavaScript clients, for the first
// 2^37 - 1 counter values (about 137 billion). A restored backup skips 2^32
// of them (D153).
type idLayout uint8

const (
	layout8  idLayout = 8  // version 2 logs, as v0.1.0 writes them
	layout16 idLayout = 16 // a new data directory
)

// MaxSymbols is how many symbols one engine can serve.
const MaxSymbols = 1 << layout16

// orderID returns the ID for a counter value and the index sym of the
// order's symbol. The counter starts at 1, so no ID is 0.
func (l idLayout) orderID(counter uint64, sym int) book.OrderID {
	return book.OrderID(counter<<l | uint64(sym))
}

func (l idLayout) symbol(id book.OrderID) int { return int(id & (1<<l - 1)) }

func (l idLayout) counter(id book.OrderID) uint64 { return uint64(id) >> l }

// maxSymbols is how many symbol indexes an ID of layout l can hold.
func (l idLayout) maxSymbols() int { return 1 << l }
