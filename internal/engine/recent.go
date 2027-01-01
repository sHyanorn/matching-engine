package engine

// recent holds the newest of what a symbol numbers from 1 as it comes: its
// trades, its finished orders and its triggers. It belongs to the symbol's
// goroutine and is rebuilt by replay.
type recent[T any] struct {
	ring  []T    // oldest overwritten first once full
	next  int    // ring index the next one goes to once full
	last  uint64 // the number of the last one, 0 before the first
	limit int    // the most that ring holds
}

// full reports whether the next one takes the place of ring[next].
func (r *recent[T]) full() bool { return len(r.ring) == r.limit }

// add makes room for the next one, which the caller writes to the place
// returned.
func (r *recent[T]) add() *T {
	r.last++
	i := r.next
	if r.full() {
		r.next = (r.next + 1) % r.limit
	} else {
		i = len(r.ring)
		r.ring = grown(r.ring, r.limit)[:i+1]
	}
	return &r.ring[i]
}

// oldest returns the number of the oldest one held, or of the next one if none
// is.
func (r *recent[T]) oldest() uint64 { return r.last - uint64(len(r.ring)) + 1 }

// slot returns the ring index of the one with number n, which must be held.
func (r *recent[T]) slot(n uint64) int {
	return (r.next + len(r.ring) - 1 - int(r.last-n)) % len(r.ring)
}

// at returns the one with number n, or nil if it is not held.
func (r *recent[T]) at(n uint64) *T {
	if n > r.last || n < r.oldest() {
		return nil
	}
	return &r.ring[r.slot(n)]
}

// all yields those held, from the oldest to the newest.
func (r *recent[T]) all(yield func(*T) bool) {
	for _, part := range [][]T{r.ring[r.next:], r.ring[:r.next]} {
		for i := range part {
			if !yield(&part[i]) {
				return
			}
		}
	}
}

// historyBlock is the least size of a ring's first block; each later one
// doubles it, up to the limit.
const historyBlock = 1024

// grown returns ring with room for one more entry. It grows by doubling, so
// that a symbol with few orders holds little memory (D067), and never past
// limit.
func grown[T any](ring []T, limit int) []T {
	if len(ring) < cap(ring) {
		return ring
	}
	g := make([]T, len(ring), min(max(2*cap(ring), historyBlock), limit))
	copy(g, ring)
	return g
}

// ringCap is the capacity of a ring once it holds n under limit h, as grown
// makes it from nothing.
func ringCap(n, h int) int {
	c := 0
	for c < n {
		c = min(max(2*c, historyBlock), h)
	}
	return c
}
