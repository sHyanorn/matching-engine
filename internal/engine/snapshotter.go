package engine

import (
	"errors"
	"fmt"
	"io/fs"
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
// them, and the next seal of that symbol tries again. Files it could not
// remove are tried again at the symbol's next snapshot.
type snapshotter struct {
	dir     string
	layout  idLayout
	limits  Config // History, Trades and ClientIDRetention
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
	// left holds the files durable snapshots cover that could not be
	// removed, and leftErr why, nil while it is empty.
	left    []string
	leftErr error
}

// errAborted is how a snapshot that close dropped ends.
var errAborted = errors.New("engine: snapshot dropped at close")

func newSnapshotter(dir string, layout idLayout, symbols []string, cfg Config, places chan struct{}) *snapshotter {
	return &snapshotter{
		dir:       dir,
		layout:    layout,
		limits:    Config{History: cfg.History, Trades: cfg.Trades, ClientIDRetention: cfg.ClientIDRetention},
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

// removalErr returns why files that durable snapshots of symbol i cover
// could not be removed, while any remain, or nil.
func (s *snapshotter) removalErr(i int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state[i].leftErr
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
			covered, sealed, end, left := st.covered, slices.Clone(st.sealed), st.end, slices.Clone(st.left)
			s.running = true
			s.mu.Unlock()

			symbol := s.symbols[i]
			err := s.take(i, covered, sealed, end)
			if errors.Is(err, errAborted) {
				s.mu.Lock()
				s.running = false
				s.mu.Unlock()
				return
			}
			if err == nil {
				if covered > 0 {
					left = append(left, snapPath(s.dir, symbol, covered))
				}
				for _, first := range sealed {
					left = append(left, segPath(s.dir, symbol, first))
				}
			}
			left, leftErr := s.removeFiles(left)
			s.mu.Lock()
			if err == nil {
				st.covered = end
				st.sealed = st.sealed[len(sealed):]
			}
			st.err, st.left, st.leftErr = err, left, leftErr
			s.running = false
			s.mu.Unlock()
			if err != nil {
				s.logger.Error("snapshot failed; the segments it would cover are kept, and the next seal tries again", "symbol", symbol, "err", err)
			}
			if leftErr != nil {
				s.logger.Error("removing the files a snapshot covers failed; the next snapshot of the symbol or the next start removes them", "symbol", symbol, "err", leftErr)
			}
			if s.onSnap != nil {
				s.onSnap(symbol, end, err)
			}
		}
	}
}

// take writes symbol i's snapshot of its first end records, from its
// snapshot of the first covered records and the sealed segments after them,
// whose first records are sealed. The snapshot is durable if it returns nil.
func (s *snapshotter) take(i int, covered uint64, sealed []uint64, end uint64) error {
	symbol := s.symbols[i]
	if end <= covered {
		// The snapshot would take the name of the one it replaces, or cover
		// fewer records.
		return fmt.Errorf("engine: a snapshot of %s would cover %d records, and its newest covers %d", symbol, end, covered)
	}
	m := newMarket(symbol, i, s.layout, s.limits, newClientIDs(int64(s.limits.ClientIDRetention)))
	if covered > 0 {
		path := snapPath(s.dir, symbol, covered)
		b, err := os.ReadFile(path)
		if err == nil {
			_, err = m.restore(b)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	next := covered + 1
	for _, first := range sealed {
		path := segPath(s.dir, symbol, first)
		if first != next {
			return fmt.Errorf("%s: %w: the segment starts at record %d, the records before it end at %d", path, ErrCorruptLog, first, next-1)
		}
		n, err := s.replaySealed(m, path, i, first)
		if s.abort.Load() {
			return errAborted
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		next += n
	}
	if next-1 != end {
		return fmt.Errorf("%w: the sealed segments of %s end at record %d, want %d", ErrCorruptLog, symbol, next-1, end)
	}
	b, err := m.appendSnapshot(nil, end)
	if err != nil {
		return err
	}
	return s.write(snapPath(s.dir, symbol, end), b)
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

// removeFiles removes the files at paths, which durable snapshots cover,
// and returns those it could not remove and why. A file already gone is
// removed.
func (s *snapshotter) removeFiles(paths []string) (left []string, err error) {
	var errs []error
	for _, path := range paths {
		if err := s.trace.step("remove", path, s.remove(path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			left, errs = append(left, path), append(errs, err)
		}
	}
	return left, errors.Join(errs...)
}

func (s *snapshotter) withPlace(f func() error) error {
	s.places <- struct{}{}
	defer func() { <-s.places }()
	return f()
}
