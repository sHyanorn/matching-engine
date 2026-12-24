package engine

import (
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// FailSyncs makes every fsync of the first symbol's log fail. Call it
// before the first request is sent.
func FailSyncs(e *Engine) {
	injectFault(e, &faultyLog{limit: -1, syncErr: errInjected})
}

// LogPayload is the payload of cmd's command log record, with no client_id.
func LogPayload(cmd book.Command) []byte {
	rec := appendRecord(nil, logRecord{cmd: cmd})
	return rec[4 : len(rec)-4]
}

// FailRemovals has the engine of c fail to remove every file a snapshot
// covers.
func FailRemovals(c *Config) { c.remove = func(string) error { return errInjected } }

// FailSnapshots makes every snapshot fail to write its file.
func FailSnapshots(e *Engine) {
	e.snaps.mu.Lock()
	defer e.snaps.mu.Unlock()
	e.snaps.writeFile = func(string, []byte) error { return errInjected }
}

// OnSeal has the engine of c call f with the time each seal of a segment
// held its symbol's goroutine.
func OnSeal(c *Config, f func(symbol string, took time.Duration)) { c.onSeal = f }

// Records returns how many records the log of each symbol of e holds. No
// request may be on its way.
func Records(e *Engine) []int {
	n := make([]int, len(e.markets))
	for i, m := range e.markets {
		n[i] = int(m.log.records)
	}
	return n
}

// Synced returns how many records of each symbol's log count as on disk.
func Synced(e *Engine) []uint64 {
	n := make([]uint64, len(e.markets))
	for i, m := range e.markets {
		s := &m.log.synced
		s.mu.Lock()
		n[i] = s.n
		s.mu.Unlock()
	}
	return n
}
