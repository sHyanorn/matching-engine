package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// logFile is what a cmdLog needs from its open file once replay is done.
// Tests substitute failing implementations.
type logFile interface {
	io.Writer
	Sync() error
	Close() error
}

// cmdLog is the writing end of one symbol's command log. It appends each
// batch's records to the last segment and has them fsynced in one of two
// ways, fixed when the log is opened:
//
//   - every batch (Config.SyncInterval < 0): write fsyncs before it
//     returns and reports a failed write or fsync, since the durability
//     promised for the batch is then unknown (D017, D025);
//   - at intervals (SyncInterval > 0): the log's rounds fsync it beside the
//     market's goroutine, and write never waits for them (D031, D110).
//
// Once a batch leaves the segment at the segment size or over, the segment
// is sealed and writes go on in the next one (D072). With interval fsyncs
// another goroutine creates the next segment ahead, as <symbol>.next, and
// names it after the seal, so the seal waits for no fsync. The first failed
// write, fsync or rotation stops the log: nothing is written after it,
// since its durability could not be promised (D017). Except for turn,
// writeAhead, waitSynced and err, the methods are for the market's
// goroutine only.
type cmdLog struct {
	dir        string
	symbol     string
	index      int
	layout     idLayout
	segSize    int64 // bytes at which a segment is sealed
	file       logFile
	first      uint64 // record number of the segment's first record
	records    uint64 // records in the log
	size       int64  // bytes in the segment
	version    uint16 // of the segment's header
	everyBatch bool
	interval   time.Duration // between fsyncs, unless everyBatch
	logger     *slog.Logger
	onSync     func(symbol string, took time.Duration)
	onSeal     func(symbol string, took time.Duration)
	sealAtSize bool   // see Config.sealAtSize
	trace      tracer // see Config.trace

	// notify, if set, is told of each sealed segment, from its first
	// record, and the first record of the segment after it, once both are
	// durable under their names.
	notify func(first, next uint64)

	failure atomic.Pointer[error] // the first failure (wraps ErrLogFailed)
	unread  bool                  // the last write failed and could not be read back: the log may hold more of it

	places syncPlaces // the engine's

	// rounds has the log fsynced at intervals: rounds that many logs share,
	// or else some of its own, which close stops. It is nil if every batch
	// is fsynced.
	rounds *rounds
	own    bool

	mark     atomic.Uint64 // records in the log after the last write
	unsynced atomic.Bool   // written to since the last fsync was about to begin
	synced   syncedRecords

	// turning is held for a turn at the log. It guards hfile, the segment
	// the turns fsync, which follows file once a seal is finished; lost,
	// that an fsync has failed; and closed.
	turning sync.Mutex
	hfile   logFile
	lost    bool
	closed  bool

	// pending is a seal that the next turn finishes.
	pending atomic.Pointer[sealJob]
	inTurn  func() // if set, called between the reads of mark and pending; tests seal there

	// next is the state of <symbol>.next: nextNone, nextWanted once the
	// segment is half full, and nextReady once a turn has created it and
	// left it open in nextFile.
	next     atomic.Int32
	nextFile logFile
}

// syncedRecords is how many records of a log are on disk: those that were
// in it when the last fsync that succeeded began, or more.
type syncedRecords struct {
	mu     sync.Mutex
	n      uint64
	change chan struct{} // closed at the next change or failure, nil while nobody waits
}

// set records that the first n records are on disk and has every waiter look
// again. A failure sets 0, which changes no number.
func (s *syncedRecords) set(n uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n = max(s.n, n)
	if s.change != nil {
		close(s.change)
		s.change = nil
	}
}

// has reports whether the first n records are on disk.
func (s *syncedRecords) has(n uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n >= n
}

// waitSynced returns once the first n records are on disk. If the log has
// failed before, they may never be, and it returns the failure. It is safe
// to call from any goroutine.
func (l *cmdLog) waitSynced(ctx context.Context, n uint64) error {
	s := &l.synced
	for {
		s.mu.Lock()
		if s.n >= n {
			s.mu.Unlock()
			return nil
		}
		if s.change == nil {
			s.change = make(chan struct{})
		}
		change := s.change
		s.mu.Unlock()
		// A failure is stored before it wakes the waiters.
		if err := l.err(); err != nil {
			return err
		}
		select {
		case <-change:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// The states of cmdLog.next.
const (
	nextNone int32 = iota
	nextWanted
	nextReady
)

// sealJob is a seal that a turn finishes: the sealed segment, its first
// record, and the next segment, open as <symbol>.next, and its first.
type sealJob struct {
	old       logFile
	first     uint64
	file      logFile
	nextFirst uint64
}

// maxSyncs is how many log fsyncs an engine runs at once (D068). Each
// holds an OS thread while it runs, and a Go process ends past 10,000.
const maxSyncs = 32

// syncPlaces holds one token for each fsync in progress in an engine: an
// fsync takes a place first, so at most cap(places) run at once (D068).
type syncPlaces chan struct{}

// hold runs f, an fsync, once it has a place.
func (p syncPlaces) hold(f func() error) error {
	p <- struct{}{}
	defer func() { <-p }()
	return f()
}

// The default segment size keeps the bytes of every symbol's unsealed
// segment under 1 GiB in all (D072).
const (
	maxDefaultSegmentSize = 64 << 20
	totalSegmentSize      = 1 << 30
)

// defaultSegmentSize is the size of each of n symbols' segments by default.
func defaultSegmentSize(n int) int64 { return min(maxDefaultSegmentSize, totalSegmentSize/int64(n)) }

func logPath(dir, symbol string) string { return filepath.Join(dir, symbol+".log") }

func segPath(dir, symbol string, first uint64) string {
	return filepath.Join(dir, fmt.Sprintf("%s.%016x.seg", symbol, first))
}

// nextPath is the path of symbol's next segment before it is named.
func nextPath(dir, symbol string) string { return filepath.Join(dir, symbol+".next") }

// snapPath is the path of symbol's snapshot of its first covered records.
func snapPath(dir, symbol string, covered uint64) string {
	return filepath.Join(dir, fmt.Sprintf("%s.%016x.snap", symbol, covered))
}

// symbolFiles is what a data directory holds of one symbol: whether its
// log exists, the first record of each segment and the records each
// snapshot covers, in order, the temporary files a crash left, and whether
// a next segment created ahead exists.
type symbolFiles struct {
	log   bool
	segs  []uint64
	snaps []uint64
	temps []string
	next  bool
}

// newest returns how many records the newest snapshot covers, 0 if there is
// none, and the segments after it.
func (f symbolFiles) newest() (covered uint64, after []uint64) {
	if n := len(f.snaps); n > 0 {
		covered = f.snaps[n-1]
	}
	for i, first := range f.segs {
		if first > covered {
			return covered, f.segs[i:]
		}
	}
	return covered, nil
}

// scanDir lists dir once and returns the files of each of symbols. It
// refuses a directory that holds files of another symbol, whose orders
// would disappear without a word and whose index another symbol could take
// (D080). A temporary file alone holds nothing the engine has answered.
func scanDir(dir string, symbols []string) ([]symbolFiles, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	index := make(map[string]int, len(symbols))
	for i, s := range symbols {
		index[s] = i
	}
	files := make([]symbolFiles, len(symbols))
	leftOut := make(map[string][]string) // the files of symbols not configured
	for _, e := range entries {
		base, temp := strings.CutSuffix(e.Name(), ".tmp")
		symbol, kind, n, ok := parseName(base)
		i, known := index[symbol]
		if !ok {
			continue
		}
		if !known {
			if !temp && validSymbol(symbol) {
				leftOut[symbol] = append(leftOut[symbol], e.Name())
			}
			continue
		}
		f := &files[i]
		switch {
		case temp:
			f.temps = append(f.temps, e.Name())
		case kind == ".log":
			f.log = true
		case kind == ".next":
			f.next = true
		case kind == ".seg":
			f.segs = append(f.segs, n)
		default:
			f.snaps = append(f.snaps, n)
		}
	}
	if len(leftOut) > 0 {
		return nil, leftOutError(dir, leftOut)
	}
	for i := range files {
		slices.Sort(files[i].segs)
		slices.Sort(files[i].snaps)
	}
	return files, nil
}

// leftOutError is the refusal of dir for the symbols it holds that are not
// configured, given with their files: it names the first ten by index and
// says what to do.
func leftOutError(dir string, files map[string][]string) error {
	index := make(map[string]int, len(files))
	for s, names := range files {
		index[s] = headerIndex(dir, s, names)
	}
	symbols := slices.SortedFunc(maps.Keys(files), func(a, b string) int {
		return cmp.Or(cmp.Compare(index[a], index[b]), strings.Compare(a, b))
	})
	const shown = 10
	var list []string
	for _, s := range symbols[:min(len(symbols), shown)] {
		if i := index[s]; i < MaxSymbols {
			list = append(list, fmt.Sprintf("%q at index %d", s, i))
		} else {
			list = append(list, strconv.Quote(s))
		}
	}
	more := ""
	if n := len(symbols) - shown; n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return fmt.Errorf("engine: the data directory %s holds symbols that are not configured: %s%s (the first index is 0). "+
		"Add each to -symbols or -symbols-file at its index, or, to stop serving it for good, "+
		"move its .log, .seg, .snap and .next files out of the directory and keep every other symbol at its index", dir, strings.Join(list, ", "), more)
}

// headerIndex returns the index that the header of a log or segment of
// symbol among the files names in dir gives, or MaxSymbols if none does.
func headerIndex(dir, symbol string, names []string) int {
	for _, name := range names {
		if h, err := readFile(filepath.Join(dir, name), parseHeader); err == nil && h.symbol == symbol {
			return h.index
		}
	}
	return MaxSymbols
}

// parseName splits the name of a log, next segment, segment or snapshot
// into its symbol, its kind, ".log", ".next", ".seg" or ".snap", and the
// number a segment or snapshot name holds. A symbol may hold dots, so the
// number is read from the end.
func parseName(name string) (symbol, kind string, n uint64, ok bool) {
	for _, kind := range []string{".log", ".next"} {
		if s, ok := strings.CutSuffix(name, kind); ok {
			return s, kind, 0, true
		}
	}
	for _, kind := range []string{".seg", ".snap"} {
		s, ok := strings.CutSuffix(name, kind)
		if !ok || len(s) < 18 || s[len(s)-17] != '.' {
			continue
		}
		hex := s[len(s)-16:]
		if n, err := strconv.ParseUint(hex, 16, 64); err == nil && fmt.Sprintf("%016x", n) == hex {
			return s[:len(s)-17], kind, n, true
		}
	}
	return "", "", 0, false
}

// dirLayout returns the layout of the order IDs in data directory dir: that
// of the first of symbols with a log or a segment there, or 16 bits if it
// holds none (D070).
func dirLayout(dir string, symbols []string, files []symbolFiles) (idLayout, error) {
	for i, s := range symbols {
		var h logHeader
		var err error
		switch f := files[i]; {
		case f.log:
			h, err = readHeaderFile(logPath(dir, s), s, i)
		case len(f.segs) > 0:
			path := segPath(dir, s, f.segs[0])
			h, err = readFile(path, func(r io.Reader) (logHeader, error) { return readSegHeader(r, s, i, f.segs[0]) })
		default:
			continue
		}
		return h.layout, err
	}
	return layout16, nil
}

// readHeaderFile reads the header of the log at path.
func readHeaderFile(path, symbol string, index int) (logHeader, error) {
	return readFile(path, func(r io.Reader) (logHeader, error) { return readHeader(r, symbol, index) })
}

// readFile opens path, hands it to read and closes it. An error names path.
func readFile(path string, read func(io.Reader) (logHeader, error)) (logHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return logHeader{}, err
	}
	h, err := read(f)
	_ = f.Close() // read only
	if err != nil {
		return logHeader{}, fmt.Errorf("%s: %w", path, err)
	}
	return h, nil
}

// prepareLogs readies the logs of symbols in dir, which holds files, and
// updates files to match. It checks every log's header first, and that no
// symbol has lost its segments (D081), and changes nothing in dir if one is
// refused. Then it removes the temporary files a crash left, upgrades each
// log of version 2 or 3 (D072), and creates the first segments missing and
// then the logs missing, maxSyncs at a time, each kind with one more fsync
// of dir. An upgrade links the log to its symbol's first segment, or
// renames it there where the link fails, as on a file system that makes no
// hard link, fsyncs dir, and then writes a <symbol>.log of this version in
// the old one's place, so that until then an older engine reads the old log as
// before. A log of version 2 or 3 that is the same file as its symbol's
// only segment is an upgrade a crash interrupted, which goes on. It
// returns the paths it created and the symbols it upgraded, whose new logs
// are not among the paths, even if it then returns an error.
func prepareLogs(dir string, symbols []string, layout idLayout, files []symbolFiles, logger *slog.Logger, trace tracer) (created, upgraded []string, err error) {
	var old []int
	for i, s := range symbols {
		f, path := files[i], logPath(dir, s)
		var h logHeader
		if f.log {
			if h, err = readHeaderFile(path, s, i); err != nil {
				return nil, nil, err
			}
		}
		switch {
		case len(f.segs) == 0 && (len(f.snaps) > 0 || f.next || h.version >= segVersion):
			return nil, nil, noSegment(dir, s)
		case !f.log:
		case h.layout != layout:
			return nil, nil, fmt.Errorf("%s: %w", path, layoutError(h.layout, layout))
		case h.version < segVersion && len(f.segs)+len(f.snaps) > 0 && !linked(dir, s, f):
			return nil, nil, fmt.Errorf("%s: %w: a log of version %d beside segments", path, ErrCorruptLog, h.version)
		case h.version < segVersion:
			old = append(old, i)
		}
	}
	for i := range files {
		for _, name := range files[i].temps {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return nil, nil, err
			}
			logger.Info("removed a temporary file a crash left", "symbol", symbols[i], "path", filepath.Join(dir, name))
		}
	}
	replaced := make(map[string]bool, len(old))
	for _, i := range old {
		s := symbols[i]
		if len(files[i].segs) == 0 {
			seg := segPath(dir, s, 1)
			err := trace.step("link", seg, link(logPath(dir, s), seg))
			if err != nil {
				err = trace.step("rename", seg, os.Rename(logPath(dir, s), seg))
			}
			if err != nil {
				return nil, upgraded, err
			}
		}
		upgraded, replaced[logPath(dir, s)] = append(upgraded, s), true
		files[i].log, files[i].segs = false, []uint64{1}
	}
	// The first segments are durable before a new log takes the old
	// one's name.
	if len(old) > 0 {
		if err := trace.step("syncdir", dir, syncDir(dir)); err != nil {
			return nil, upgraded, err
		}
	}
	var segs, logs []string
	var segHeaders, logHeaders [][]byte
	for i, s := range symbols {
		f := &files[i]
		if len(f.segs) == 0 {
			segs, segHeaders = append(segs, segPath(dir, s, 1)), append(segHeaders, appendSegHeader(nil, s, i, layout, 1))
			f.segs = []uint64{1}
		}
		if !f.log {
			logs, logHeaders = append(logs, logPath(dir, s)), append(logHeaders, appendHeader(nil, s, i, layout))
			f.log = true
		}
	}
	// Every first segment is durable before a log is made, so that no crash
	// leaves a log without a segment, which is refused above (D081).
	if created, err = createLogs(dir, segs, segHeaders, trace); err == nil {
		var made []string
		made, err = createLogs(dir, logs, logHeaders, trace)
		created = append(created, made...)
	}
	return slices.DeleteFunc(created, func(path string) bool { return replaced[path] }), upgraded, err
}

// noSegment is the refusal of dir, which holds files of symbol and no
// segment: no crash leaves it so, and its book would start empty (D081).
func noSegment(dir, symbol string) error {
	return fmt.Errorf("%w: %s holds files of %s and no segment of its log, as an incomplete copy does: "+
		"put the missing %s.*.seg and %s.*.snap files back, or restore a backup. "+
		"Only if the symbol never took an order, remove its files, and it starts with an empty book", ErrCorruptLog, dir, symbol, symbol, symbol)
}

// link makes a hard link; tests make it fail, as a file system with no
// hard links does.
var link = os.Link

// linked says whether symbol's log is the same file as its only segment,
// as an upgrade a crash interrupted leaves it.
func linked(dir, symbol string, f symbolFiles) bool {
	if len(f.snaps) > 0 || !slices.Equal(f.segs, []uint64{1}) || f.next {
		return false
	}
	log, err := os.Stat(logPath(dir, symbol))
	if err != nil {
		return false
	}
	seg, err := os.Stat(segPath(dir, symbol, 1))
	return err == nil && os.SameFile(log, seg)
}

// undoUpgrade puts back the logs of version 2 or 3 that a failed start
// upgraded for symbols, so that an older engine reads them as before
// (D066): a first segment that is still the same file as the old log is
// removed, and any other takes the log's name back.
func undoUpgrade(dir string, symbols []string) error {
	var errs []error
	for _, s := range symbols {
		log, seg := logPath(dir, s), segPath(dir, s, 1)
		if linked(dir, s, symbolFiles{segs: []uint64{1}}) {
			errs = append(errs, os.Remove(seg))
		} else {
			errs = append(errs, os.Rename(seg, log))
		}
	}
	return errors.Join(errs...)
}

// createLogs creates each file of paths holding its header, maxSyncs at a
// time, then fsyncs dir once. It returns the paths it created, even if it
// then returns an error.
func createLogs(dir string, paths []string, headers [][]byte, trace tracer) ([]string, error) {
	var mu sync.Mutex
	var created []string
	err := inParallel(len(paths), func(i int) error {
		err := trace.step("create", paths[i], createLog(paths[i], headers[i]))
		if err == nil {
			mu.Lock()
			created = append(created, paths[i])
			mu.Unlock()
		}
		return err
	})
	if err != nil {
		return created, err
	}
	if len(created) == 0 {
		return nil, nil
	}
	// One directory fsync makes these entries durable. A crash before it
	// can lose only files that hold a header, which the next start creates
	// again, and logs of an upgrade, which then goes on.
	return created, trace.step("syncdir", dir, syncDir(dir))
}

// inParallel is each for an f that can fail. It returns the errors.
func inParallel(n int, f func(i int) error) error {
	errs := make([]error, n)
	each(n, func(i int) { errs[i] = f(i) })
	return errors.Join(errs...)
}

// createLog creates a log or segment at path holding only header. The
// header goes to a temporary file that is synced and then renamed into
// place, so a crash never leaves a file with a partial header. The rename
// goes through an os.Root, which on Windows replaces a file that a backup
// has open too, as when renew replaces a segment.
func createLog(path string, header []byte) error {
	tmp := path + ".tmp"
	err := writeFileSync(tmp, header)
	if err == nil {
		var r *os.Root
		if r, err = os.OpenRoot(filepath.Dir(path)); err == nil {
			err = errors.Join(r.Rename(filepath.Base(tmp), filepath.Base(path)), r.Close())
		}
	}
	if err != nil {
		_ = os.Remove(tmp) // best effort; err is the one to report
	}
	return err
}

// writeFileSync writes data to a new or truncated file and fsyncs it.
func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// openLog replays the segments of symbol's log in dir that follow its
// first covered records, whose first records are segs, in order, handing
// every record to apply. A torn last record of the last segment is
// truncated away; a torn record in another segment, or a segment that does
// not start where the records before it end, is ErrCorruptLog. If next,
// dir holds <symbol>.next, which a crash left: whole and beginning at the
// record after the segments, it is named and replayed as the last segment;
// otherwise it is removed (D072). The log it returns appends to the last
// segment, and segs gains the segment named.
func openLog(dir, symbol string, index int, layout idLayout, covered uint64, segs []uint64, next bool, cfg Config, places syncPlaces, apply func(logRecord) error) (*cmdLog, []uint64, error) {
	l := &cmdLog{
		dir:        dir,
		symbol:     symbol,
		index:      index,
		layout:     layout,
		segSize:    cfg.SegmentSize,
		everyBatch: cfg.SyncInterval < 0,
		interval:   cfg.SyncInterval,
		logger:     cfg.Logger,
		onSync:     cfg.OnSync,
		onSeal:     cfg.onSeal,
		sealAtSize: cfg.sealAtSize,
		trace:      cfg.trace,
		places:     places,
		records:    covered,
	}
	count := func(rec logRecord) error {
		l.records++
		return apply(rec)
	}
	for k, first := range segs {
		path := segPath(dir, symbol, first)
		if first != l.records+1 {
			return nil, nil, fmt.Errorf("%s: %w: the segment starts at record %d, the segments before it end at %d", path, ErrCorruptLog, first, l.records)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			return nil, nil, err
		}
		last := k == len(segs)-1
		size, version, err := replaySegment(f, symbol, index, layout, first, last, cfg.Logger, count)
		if err == nil && !last {
			err = f.Close()
		}
		if err != nil {
			_ = f.Close() // err is the one to report
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		l.file, l.first, l.size, l.version = f, first, size, version
	}
	if next {
		named, err := l.takeNext(count)
		if err != nil {
			_ = l.file.Close() // err is the one to report
			return nil, nil, err
		}
		if named {
			segs = append(segs, l.first)
		}
	}
	l.hfile = l.file
	l.synced.n = l.records // the files were put on disk before they were opened (D121)
	l.mark.Store(l.records)
	return l, segs, nil
}

// takeNext names <symbol>.next a crash left and replays it as the last
// segment if its header is whole and gives the record after the segments
// replayed as its first, and removes it otherwise: it was created ahead and
// not yet used, or written after records a machine crash lost, which a
// sealed segment never lacks (D072). It reports whether it named it.
func (l *cmdLog) takeNext(apply func(logRecord) error) (bool, error) {
	path, first := nextPath(l.dir, l.symbol), l.records+1
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close() // err is the one to report
		return false, err
	}
	h, err := readSegHeader(f, l.symbol, l.index, first)
	if cerr := f.Close(); cerr != nil {
		return false, cerr
	}
	if unread := (*fs.PathError)(nil); errors.As(err, &unread) {
		return false, err // it may hold answered commands
	}
	if err != nil || h.layout != l.layout {
		if err := os.Remove(path); err != nil {
			return false, err
		}
		if records := info.Size() - int64(len(appendSegHeader(nil, l.symbol, l.index, l.layout, first))); records > 0 {
			l.logger.Warn("removed a next segment a crash left, with commands that follow some missing from the log", "symbol", l.symbol, "path", path, "bytes", records)
		} else {
			l.logger.Info("removed a next segment a crash left", "symbol", l.symbol, "path", path)
		}
		return false, nil
	}
	// The records before it are on disk before its name is, as in finishSeal.
	if err := l.trace.step("fsync", segPath(l.dir, l.symbol, l.first), l.file.Sync()); err != nil {
		return false, err
	}
	final := segPath(l.dir, l.symbol, first)
	if err := l.trace.step("rename", final, os.Rename(path, final)); err != nil {
		return false, err
	}
	if err := l.trace.step("syncdir", l.dir, syncDir(l.dir)); err != nil {
		return false, err
	}
	f, err = os.OpenFile(final, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	size, version, err := replaySegment(f, l.symbol, l.index, l.layout, first, true, l.logger, apply)
	if err == nil {
		err = l.file.Close()
	}
	if err != nil {
		_ = f.Close() // err is the one to report
		return false, fmt.Errorf("%s: %w", final, err)
	}
	l.logger.Info("named the next segment a crash left", "symbol", l.symbol, "path", final)
	l.file, l.first, l.size, l.version = f, first, size, version
	return true, nil
}

// readSegment reads segment f, whose first record is first, from its header
// to its end, and hands every record to apply. It returns the header, the
// offset past the last good record and how many bytes of a torn tail follow.
func readSegment(f *os.File, symbol string, index int, layout idLayout, first uint64, apply func(logRecord) error) (h logHeader, good, tail int64, err error) {
	info, err := f.Stat()
	if err != nil {
		return h, 0, 0, err
	}
	if h, err = readSegHeader(f, symbol, index, first); err != nil {
		return h, 0, 0, err
	}
	if h.layout != layout {
		return h, 0, 0, layoutError(h.layout, layout)
	}
	good, torn, err := readRecords(f, h.size, info.Size(), apply)
	if torn {
		tail = info.Size() - good
	}
	return h, good, tail, err
}

// layoutError is the refusal of a log or segment whose order IDs have the
// layout got, where the data directory's first log has want.
func layoutError(got, want idLayout) error {
	return fmt.Errorf("engine: command log has order IDs with the symbol in %d bits, the data directory's first log in %d", got, want)
}

// replaySegment reads segment f from its header to its end and returns its
// size and version, leaving it positioned for appending. A torn tail is
// truncated if the segment is the last.
func replaySegment(f *os.File, symbol string, index int, layout idLayout, first uint64, last bool, logger *slog.Logger, apply func(logRecord) error) (size int64, version uint16, err error) {
	h, good, tail, err := readSegment(f, symbol, index, layout, first, apply)
	if err != nil {
		return 0, 0, err
	}
	if tail > 0 {
		if !last {
			return 0, 0, fmt.Errorf("%w: a torn record at offset %d in a segment that another follows", ErrCorruptLog, good)
		}
		if err := f.Truncate(good); err != nil {
			return 0, 0, err
		}
		if err := f.Sync(); err != nil {
			return 0, 0, err
		}
		logger.Warn("dropped a torn tail from the command log", "symbol", symbol, "bytes", tail)
	}
	// Writes go on at the end, after the last good record.
	_, err = f.Seek(0, io.SeekEnd)
	return good, h.version, err
}

// start begins the fsyncs at intervals, in rounds of the log's own if it
// shares none. The market's goroutine calls it before its first request.
func (l *cmdLog) start() {
	if l.rounds == nil && !l.everyBatch {
		l.rounds, l.own = newRounds(l.interval), true
	}
}

// sync has what was written fsynced: by the next round, or at once if every
// batch is.
func (l *cmdLog) sync() {
	if l.everyBatch {
		l.unsynced.Store(false)
		l.turn()
	} else {
		l.rounds.add(l)
	}
}

// write appends one batch's records: buf holds them back to back and
// ends[i] is where record i ends. It returns how many of them are wholly
// in the log, which after a failed or short write need not be all of them.
// It also returns the failure that leaves the durability of those records
// unknown: of the write or, if every batch is fsynced, of the fsync.
func (l *cmdLog) write(buf []byte, ends []int) (logged int, unsynced error) {
	l.unread = false
	if len(buf) == 0 || l.err() != nil {
		return 0, nil
	}
	n, err := l.file.Write(buf)
	if err != nil {
		n = max(n, l.taken(buf))
	}
	for logged < len(ends) && ends[logged] <= n {
		logged++
	}
	l.size += int64(n)
	l.records += uint64(logged)
	if err != nil {
		l.fail("write", err)
	}
	if n > 0 {
		l.mark.Store(l.records) // before unsynced is read, as a round clears it before it reads mark
		if !l.unsynced.Load() {
			l.unsynced.Store(true)
			if !l.everyBatch || err == nil {
				l.sync()
			}
		}
	}
	if l.everyBatch || err != nil {
		return logged, l.err()
	}
	if l.size >= l.segSize/2 && l.next.CompareAndSwap(nextNone, nextWanted) {
		go l.turn()
	}
	return logged, nil
}

// taken returns how many bytes of buf are at the end of the segment after a
// write of it failed: Linux can fail a write whose bytes it has taken, as when
// the file system turns read-only (D122). What cannot be read counts as not
// there, and sets unread.
func (l *cmdLog) taken(buf []byte) int {
	f, ok := l.file.(io.ReaderAt)
	if !ok {
		l.unread = true
		return 0
	}
	got := make([]byte, len(buf))
	n, err := f.ReadAt(got, l.size)
	l.unread = err != nil && !errors.Is(err, io.EOF)
	for i := range n {
		if got[i] != buf[i] {
			return i
		}
	}
	return n
}

// rotate seals the segment once it has reached the segment size and holds
// a record: the next segment begins at the record after the last, so an
// empty one would take its own name. With interval fsyncs it writes the next
// segment's header to <symbol>.next, which a turn created ahead, goes on in
// it and leaves the rest of the seal to another turn (finishSeal); with no
// next segment ready yet it seals after a later batch, or with sealAtSize
// waits for it. If every batch is fsynced it does every step itself (D072).
// A failure stops the log.
func (l *cmdLog) rotate() {
	if l.size < l.segSize || l.records < l.first || l.err() != nil {
		return
	}
	start := time.Now()
	if l.everyBatch {
		l.rotateNow()
	} else {
		if l.next.Load() != nextReady {
			if !l.sealAtSize {
				return
			}
			for l.next.Load() != nextReady && l.err() == nil {
				time.Sleep(10 * time.Microsecond)
			}
			if l.err() != nil {
				return
			}
		}
		first := l.records + 1
		header := appendSegHeader(nil, l.symbol, l.index, l.layout, first)
		f := l.nextFile
		if _, err := f.Write(header); err != nil {
			l.fail("rotate", err)
			return
		}
		l.next.Store(nextNone)
		if l.trace != nil {
			l.trace("seal", filepath.Base(segPath(l.dir, l.symbol, l.first)))
		}
		l.pending.Store(&sealJob{old: l.file, first: l.first, file: f, nextFirst: first})
		l.file, l.first, l.size = f, first, int64(len(header))
		go l.turn() // the name waits for no round
	}
	if l.err() == nil && l.onSeal != nil {
		l.onSeal(l.symbol, time.Since(start))
	}
}

// rotateNow seals the segment on the caller's goroutine: it fsyncs the
// segment, begins the next one and closes the sealed one.
func (l *cmdLog) rotateNow() {
	if err := l.trace.step("fsync", segPath(l.dir, l.symbol, l.first), l.fsync(l.file)); err != nil {
		l.fail("fsync", err)
		return
	}
	sealed, old := l.first, l.file
	err := l.begin()
	if err == nil {
		err = old.Close()
	}
	if err != nil {
		l.fail("rotate", err)
		return
	}
	l.unsynced.Store(false)
	l.synced.set(l.records)
	if l.notify != nil {
		l.notify(sealed, l.first)
	}
}

// begin creates the segment of the record after the last, fsyncs the
// directory and has writes go on in the segment.
func (l *cmdLog) begin() error {
	first := l.records + 1
	path := segPath(l.dir, l.symbol, first)
	header := appendSegHeader(nil, l.symbol, l.index, l.layout, first)
	err := l.trace.step("create", path, l.places.hold(func() error { return createLog(path, header) }))
	if err == nil {
		err = l.trace.step("syncdir", l.dir, l.places.hold(func() error { return syncDir(l.dir) }))
	}
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0) // without O_APPEND (D027)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		_ = f.Close() // err is the one to report
		return err
	}
	l.file, l.hfile, l.first, l.size, l.version = f, f, first, int64(len(header)), logVersion
	return nil
}

// renew has writes go on in a segment of this version if an earlier one
// made the last segment. An engine of that version then refuses the
// directory by the new segment's header, and no segment it wrote records to
// changes (D092). One without a record would have the new one's name, so
// the new one takes its place. renew returns how to undo it, also with an
// error, and nil if it did nothing.
func (l *cmdLog) renew() (undo func() error, err error) {
	if l.version == logVersion {
		return nil, nil
	}
	path := segPath(l.dir, l.symbol, l.records+1)
	if l.records >= l.first {
		l.rotateNow()
		return func() error { return os.Remove(path) }, l.err()
	}
	old, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Windows replaces no file that is open like this one.
	if err = l.file.Close(); err == nil {
		err = l.begin()
	}
	return func() error { return createLog(path, old) }, err
}

// finishSeal is a turn's part of a seal: it fsyncs the sealed segment
// and closes it, fsyncs the next one, names it and fsyncs the directory,
// so that the name is durable only after every record before it. After a
// failure it gives no name, as records may be missing in the sealed segment
// though its fsync succeeds. The steps share one place, as each holds a
// thread while it runs (D068).
func (l *cmdLog) finishSeal(job *sealJob) error {
	l.hfile = job.file
	err := l.places.hold(func() error {
		err := l.trace.step("fsync", segPath(l.dir, l.symbol, job.first), l.syncFile(job.old))
		err = errors.Join(err, job.old.Close())
		if err == nil && l.lost {
			err = l.err()
		}
		if err == nil {
			err = l.trace.step("fsync", nextPath(l.dir, l.symbol), l.syncFile(job.file))
		}
		if err == nil {
			path := segPath(l.dir, l.symbol, job.nextFirst)
			err = l.trace.step("rename", path, os.Rename(nextPath(l.dir, l.symbol), path))
		}
		if err == nil {
			err = l.trace.step("syncdir", l.dir, syncDir(l.dir))
		}
		return err
	})
	if err == nil && l.notify != nil {
		l.notify(job.first, job.nextFirst)
	}
	return err
}

// createNext creates <symbol>.next empty, fsyncs it and the directory, and
// leaves it open in nextFile, under one place. It never empties a file that
// is there. It opens the file through an os.Root, which on Windows opens a
// file that can be renamed while open, as finishSeal renames it.
func (l *cmdLog) createNext() error {
	return l.places.hold(func() error {
		r, err := os.OpenRoot(l.dir)
		if err != nil {
			return err
		}
		f, err := r.OpenFile(filepath.Base(nextPath(l.dir, l.symbol)), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
		err = errors.Join(err, r.Close())
		if err == nil {
			err = f.Sync()
		}
		if err == nil {
			err = syncDir(l.dir)
		}
		if err != nil {
			if f != nil {
				_ = f.Close() // err is the one to report
			}
			return err
		}
		l.nextFile = f
		return nil
	})
}

// turn puts on disk what was written: it finishes a pending seal or fsyncs
// the segment, and then creates the next segment if it is wanted. The
// rounds take turns at a log, and so does a goroutine of its own after a
// seal and once the next segment is wanted. A failure stops the log, also
// while its market is idle.
func (l *cmdLog) turn() {
	l.turning.Lock()
	defer l.turning.Unlock()
	if l.closed {
		return
	}
	// mark is read before pending, never after: a seal stored between the two
	// leaves records in another file than the one fsynced here, and a mark
	// read after it would count them as on disk. TestSealDuringATurn seals in
	// inTurn, so inTurn stays between the two.
	mark := l.mark.Load()
	if l.inTurn != nil {
		l.inTurn()
	}
	op, err := "fsync", error(nil)
	if job := l.pending.Load(); job != nil {
		op, err = "seal", l.finishSeal(job)
		l.pending.Store(nil)
	} else {
		err = l.fsync(l.hfile)
	}
	if err != nil {
		l.lost = true
	}
	// An fsync after a failed one can succeed without the lost writes.
	if !l.lost {
		l.synced.set(mark)
	}
	// The segment of a seal not yet finished is still named <symbol>.next,
	// so the next one waits for the turn that finishes it. After a failure
	// no turn does, and no next segment may be created in the place of that
	// one (D120).
	if err == nil && l.err() == nil && l.next.Load() == nextWanted && l.pending.Load() == nil {
		if op, err = "create the next segment", l.createNext(); err == nil {
			l.next.Store(nextReady)
		}
	}
	if err != nil {
		l.fail(op, err)
	}
}

// writeAhead has the system start to write the segment, so that the fsyncs
// of a round of many logs have less to wait for. The system may tell a
// failure to find room for the data here and not again at the fsync, so it
// counts as one of the fsync.
func (l *cmdLog) writeAhead() {
	l.turning.Lock()
	defer l.turning.Unlock()
	if l.closed {
		return
	}
	if err := startWrites(l.hfile); err != nil {
		l.lost = true
		l.fail("start the writes", err)
	}
}

// fsync flushes segment f, once it has a place.
func (l *cmdLog) fsync(f logFile) error {
	return l.places.hold(func() error { return l.syncFile(f) })
}

// syncFile flushes segment f and reports how long the flush took. The
// caller holds a place.
func (l *cmdLog) syncFile(f logFile) error {
	start := time.Now()
	err := f.Sync()
	if l.onSync != nil {
		l.onSync(l.symbol, time.Since(start))
	}
	return err
}

// fail records the first failed write or fsync. It is safe to call from any
// goroutine.
func (l *cmdLog) fail(op string, err error) {
	failed := fmt.Errorf("%w: %s: %s: %w", ErrLogFailed, l.symbol, op, err)
	if !l.failure.CompareAndSwap(nil, &failed) {
		return
	}
	l.synced.set(0)
	l.logger.Error("command log failed; the symbol accepts no more commands", "symbol", l.symbol, "err", err)
}

// err returns the failure that stopped the log, or nil while it works. It
// is safe to call from any goroutine.
func (l *cmdLog) err() error {
	if err := l.failure.Load(); err != nil {
		return *err
	}
	return nil
}

// close ends the turns at the log, flushes what they left without waiting
// for a round, closes the file, and removes a next segment created ahead. It
// returns the log's failure, if any, with that of the close.
func (l *cmdLog) close() error {
	// Not unsynced: a round may have cleared it and not have begun its turn.
	if !l.synced.has(l.records) || l.pending.Load() != nil {
		l.turn()
	}
	l.turning.Lock() // waits for a turn under way
	l.closed = true
	l.turning.Unlock()
	if l.own {
		l.rounds.stop()
	}
	err := l.file.Close()
	if l.next.Load() == nextReady {
		err = errors.Join(err, l.places.hold(func() error {
			return errors.Join(l.nextFile.Close(), os.Remove(nextPath(l.dir, l.symbol)))
		}))
	}
	return errors.Join(l.err(), err)
}
