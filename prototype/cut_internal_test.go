package engine

// Records returns how many records each symbol's log holds.
func (e *Engine) Records() []uint64 {
	n := make([]uint64, len(e.markets))
	for i, m := range e.markets {
		n[i] = m.log.records
	}
	return n
}
