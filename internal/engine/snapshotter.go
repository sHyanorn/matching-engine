package engine

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
)

// snapshotter writes every symbol's snapshots on one goroutine (D073). Once
// a symbol's goroutine seals a segment, the snapshotter builds the
// symbol's state after it in a market of its own: from the symbol's newest
// snapshot and the sealed segments after it, which no other goroutine
// writes. It writes the snapshot to a temporary file, fsyncs it, renames it
// into place and fsyncs the directory; only then does it remove the older
// snapshot and the segments the new one covers (D074). A failure keeps
// them, and the next seal of that symbol tries again.
type snapshotter struct {
	dir     string
	layout  idLayout
	history int
	logger  *slog.Logger
	places  chan struct{} // the engine's fsync places (D068)
	remove  func(path string) error
	onSnap  func(symbol string, covered uint64, err error)
	trace   tracer // see Config.trace
	symbols []string
	// writeFile writes and fsyncs a new file; tests make it fail.
	writeFile func(path string, b []byte) error

	mu      sync.Mutex
	state   []snapState
	queue   []int // symbols with sealed segments to cover, in the order they sealed
	running bool  // a snapshot is being taken

	wake    chan struct{}
	abort   atomic.Bool // set by close: the snapshot being taken is dropped
	stop    chan struct{}
	stopped chan struct{}
	once    sync.Once
}

// snapState is what the snapshotter knows of one symbol.
type snapState struct {
	covered uint64   // records the newest snapshot covers, 0 if none
	sealed  []uint64 // first records of the sealed segments after them
	end     uint64   // records up to the end of the last sealed segment
	queued  bool
	err     error // of the last snapshot taken, nil if it succeeded
}

// errAborted is how a snapshot that close dropped ends.
var errAborted = errors.New("engine: snapshot dropped at close")

func newSnapshotter(dir string, layout idLayout, symbols []string, cfg Config, places chan struct{}) *snapshotter {
	return &snapshotter{
		dir:       dir,
		layout:    layout,
		history:   cfg.History,
		logger:    cfg.Logger,
		places:    places,
		remove:    cfg.remove,
		onSnap:    cfg.onSnapshot,
		trace:     cfg.trace,
		symbols:   symbols,
		writeFile: writeFileSync,
		state:     make([]snapState, len(symbols)),
		wake:      make(chan struct{}, 1),
		stop:      make(chan struct{}),
		stopped:   make(chan struct{}),
	}
}

// opened records what New found of symbol i: the records its snapshot
// covers and the first records of the segments after them, the last of
// which is still written. If any of the others are sealed, a snapshot is
// queued.
func (s *snapshotter) opened(i int, covered uint64, segs []uint64) {
	st := &s.state[i]
	st.covered, st.end = covered, covered
	if n := len(segs); n > 1 {
		st.sealed = slices.Clone(segs[:n-1])
		st.end = segs[n-1] - 1
		st.queued = true
		s.queue = append(s.queue, i)
	}
}

// start runs the snapshotter until close, beginning with the snapshots
// opened queued.
func (s *snapshotter) start() {
	go s.run()
	select {
	case s.wake <- struct{}{}:
	default: // a seal has woken it already
	}
}

// sealed queues a snapshot of symbol i, whose log has sealed the segment
// from record first, with record next beginning the segment after it, both
// durable under their names. It never waits for a snapshot.
func (s *snapshotter) sealed(i int, first, next uint64) {
	s.mu.Lock()
	st := &s.state[i]
	st.sealed = append(st.sealed, first)
	st.end = next - 1
	if !st.queued {
		st.queued = true
		s.queue = append(s.queue, i)
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default: // the snapshotter is woken already
	}
}

// err returns why symbol i's last snapshot failed, or nil.
func (s *snapshotter) err(i int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state[i].err
}

// close drops the snapshot being taken, removing its temporary file, and
// waits for the snapshotter to stop. Snapshots still queued are taken at
// the next start.
func (s *snapshotter) close() {
	s.abort.Store(true)
	s.once.Do(func() { close(s.stop) })
	<-s.stopped
}

func (s *snapshotter) run() {
	defer close(s.stopped)
	for {
		select {
		case <-s.stop:
			return
		case <-s.wake:
		}
		for {
			s.mu.Lock()
			if len(s.queue) == 0 || s.abort.Load() {
				s.mu.Unlock()
				break
			}
			i := s.queue[0]
			s.queue = s.queue[1:]
			st := &s.state[i]
			st.queued = false
			covered, sealed, end := st.covered, slices.Clone(st.sealed), st.end
			s.running = true
			s.mu.Unlock()

			durable, err := s.take(i, covered, sealed, end)
			if errors.Is(err, errAborted) {
				s.mu.Lock()
				s.running = false
				s.mu.Unlock()
				return
			}
			s.mu.Lock()
			if durable {
				st.covered = end
				st.sealed = st.sealed[len(sealed):]
			}
			st.err = err
			s.running = false
			s.mu.Unlock()
			switch {
			case durable && err != nil:
				s.logger.Error("removing the files a snapshot covers failed; the next start removes them", "symbol", s.symbols[i], "err", err)
			case err != nil:
				s.logger.Error("snapshot failed; the segments it would cover are kept, and the next seal tries again", "symbol", s.symbols[i], "err", err)
			}
			if s.onSnap != nil {
				s.onSnap(s.symbols[i], end, err)
			}
		}
	}
}

// take writes symbol i's snapshot of its first end records, from its
// snapshot of the first covered records and the sealed segments after them,
// whose first records are sealed. It then removes that snapshot and those
// segments. It reports whether the new snapshot is durable, and the first
// failure.
func (s *snapshotter) take(i int, covered uint64, sealed []uint64, end uint64) (durable bool, err error) {
	symbol := s.symbols[i]
	if end <= covered {
		// The snapshot would take the name of the one it replaces, or cover
		// fewer records.
		return false, fmt.Errorf("engine: a snapshot of %s would cover %d records, and its newest covers %d", symbol, end, covered)
	}
	m := newMarket(symbol, i, s.layout, Config{History: s.history}, newClientIDs())
	if covered > 0 {
		path := snapPath(s.dir, symbol, covered)
		b, err := os.ReadFile(path)
		if err == nil {
			_, err = m.restore(b)
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
	}
	next := covered + 1
	for _, first := range sealed {
		path := segPath(s.dir, symbol, first)
		if first != next {
			return false, fmt.Errorf("%s: %w: the segment starts at record %d, the records before it end at %d", path, ErrCorruptLog, first, next-1)
		}
		n, err := s.replaySealed(m, path, i, first)
		if s.abort.Load() {
			return false, errAborted
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		next += n
	}
	if next-1 != end {
		return false, fmt.Errorf("%w: the sealed segments of %s end at record %d, want %d", ErrCorruptLog, symbol, next-1, end)
	}
	b, err := m.appendSnapshot(nil, m.names.of(s.layout, i), end)
	if err != nil {
		return false, err
	}
	path := snapPath(s.dir, symbol, end)
	if err := s.write(path, b); err != nil {
		return false, err
	}
	var errs []error
	if covered > 0 {
		errs = append(errs, s.removeFile(snapPath(s.dir, symbol, covered)))
	}
	for _, first := range sealed {
		errs = append(errs, s.removeFile(segPath(s.dir, symbol, first)))
	}
	if err := errors.Join(errs...); err != nil {
		return true, fmt.Errorf("%w: %w", ErrRemovalFailed, err)
	}
	return true, nil
}

// replaySealed replays the sealed segment at path, whose first record is
// first, into m and returns how many records it holds. A torn record is
// ErrCorruptLog: the segment was fsynced before it was sealed.
func (s *snapshotter) replaySealed(m *market, path string, i int, first uint64) (n uint64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }() // opened for reading
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	start, layout, err := readSegHeader(f, s.symbols[i], i, first)
	if err != nil {
		return 0, err
	}
	if layout != s.layout {
		return 0, fmt.Errorf("engine: command log has order IDs with the symbol in %d bits, the data directory's first log in %d", layout, s.layout)
	}
	good, torn, err := readRecords(f, start, info.Size(), func(rec logRecord) error {
		if s.abort.Load() {
			return errAborted
		}
		n++
		return m.replay(rec, nil)
	})
	switch {
	case err != nil:
		return 0, err
	case torn:
		return 0, fmt.Errorf("%w: a torn record at offset %d in a sealed segment", ErrCorruptLog, good)
	}
	return n, nil
}

// write writes snapshot b to a temporary file, fsyncs it, renames it to
// path and fsyncs the directory, each fsync under a place. A failure
// removes the temporary file.
func (s *snapshotter) write(path string, b []byte) error {
	tmp := path + ".tmp"
	err := s.withPlace(func() error { return s.trace.step("fsync", tmp, s.writeFile(tmp, b)) })
	if err == nil && s.abort.Load() {
		err = errAborted
	}
	if err == nil {
		err = s.trace.step("rename", path, os.Rename(tmp, path))
	}
	if err != nil {
		_ = os.Remove(tmp) // err is the one to report
		return err
	}
	return s.withPlace(func() error { return s.trace.step("syncdir", s.dir, syncDir(s.dir)) })
}

// removeFile removes a file a durable snapshot covers.
func (s *snapshotter) removeFile(path string) error {
	return s.trace.step("remove", path, s.remove(path))
}

func (s *snapshotter) withPlace(f func() error) error {
	s.places <- struct{}{}
	defer func() { <-s.places }()
	return f()
}
