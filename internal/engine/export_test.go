package engine

import "github.com/sHyanorn/matching-engine/book"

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

// FailSnapshots makes every snapshot fail to write its file.
func FailSnapshots(e *Engine) {
	e.snaps.mu.Lock()
	defer e.snaps.mu.Unlock()
	e.snaps.writeFile = func(string, []byte) error { return errInjected }
}
