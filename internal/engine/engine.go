package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/spin"
)

// Errors returned by the Engine. Callers compare with errors.Is.
var (
	ErrUnknownSymbol = errors.New("engine: unknown symbol")
	ErrUnknownOrder  = errors.New("engine: unknown order")
	// ErrOrderFinished is returned for a cancel or an amend of the caller's
	// own order that has already finished and is still in the history, and for a new
	// order whose client_id names a finished order no longer in it.
	ErrOrderFinished = errors.New("engine: order finished")
	ErrClosed        = errors.New("engine: closed")
	// ErrBusy is returned at once when a symbol's command queue is full
	// (SPEC §4: backpressure); the caller may retry later.
	ErrBusy        = errors.New("engine: busy, command queue full")
	ErrClientIDLen = fmt.Errorf("engine: client_id longer than %d bytes", MaxClientIDLen)
	// ErrClientIDReused is returned for a new order whose account and
	// client_id name an order with another symbol, side, type, tif, price,
	// stop price or quantity (D063).
	ErrClientIDReused = errors.New("engine: client_id names an order with other parameters")
	// ErrAmendStale is returned for an amend whose number is not the next of
	// its order (D126). Nothing was applied.
	ErrAmendStale = errors.New("engine: not the next amend of the order")
	// ErrWouldTrade is returned for an amend that would make a post_only
	// order trade, which stays as it was (D127).
	ErrWouldTrade = errors.New("engine: the amend would make a post_only order trade")
	// ErrStopReached is returned for an amend of a parked order to a stop
	// price that the last trade has reached, and ErrAmendMismatch for one that
	// does not fit its order (D136). The order stays as it was.
	ErrStopReached   = errors.New("engine: the last trade has reached that stop price")
	ErrAmendMismatch = errors.New("engine: a parked order takes an amend with a stop price, and with a price only if it is a limit order; any other order takes one with a price and no stop price")
	// ErrTooManyStops is returned for a new stop order of an account that has
	// Config.MaxStops parked on the symbol (D143). Nothing was applied.
	ErrTooManyStops = errors.New("engine: too many stop orders")
	// ErrHalted is returned for a new order or an amend on a symbol the
	// operator has halted (D093). Nothing was applied.
	ErrHalted = errors.New("engine: the symbol is halted and takes no new orders, only cancels")
	// ErrLogFailed reports that a symbol's command log could not be
	// written or synced. The symbol accepts no more commands. A command
	// answered with it and no events was not applied, but if the log could
	// not be read back either it can hold the command, and the next start
	// applies it (D122). One answered with it and its events was applied, but
	// whether it is durable is unknown (see Config.SyncInterval). So is an
	// order placed before and sent again with its client_id, which is
	// answered with it and its status (D123).
	ErrLogFailed = errors.New("engine: command log failed")
	// ErrDataDirInUse is returned by New when another engine, in this
	// process or another, has the data directory open (D028). Platforms
	// with neither flock nor LockFileEx do not lock it.
	ErrDataDirInUse = errors.New("engine: data directory is in use by another engine")
)

// MaxClientIDLen is the longest client_id the engine accepts.
const MaxClientIDLen = 64

// InvalidError reports a command that failed [book.Command.Validate], or a
// new order or an amend outside its symbol's limits. The engine answers it without
// logging or applying the command (D009), so it consumes no Seq.
type InvalidError struct {
	Reason book.Reason
	Limits Limits // of the symbol of a new order or an amend
}

// Error names the reason, and the range of a price or quantity out of it.
func (e *InvalidError) Error() string {
	msg := "engine: invalid command: " + e.Reason.String()
	if e.Reason == book.ReasonInvalidTIF {
		msg += ": gtc, ioc, fok or post_only, and with a stop price gtc for a limit order and ioc for a market order"
	}
	if e.Reason == book.ReasonInvalidStopPrice {
		msg += fmt.Sprintf(": the stop price is %d to %d ticks, and left out for an order without one", e.Limits.MinPrice, e.Limits.MaxPrice)
	}
	if e.Reason == book.ReasonInvalidPrice {
		msg += fmt.Sprintf(": the price is %d to %d ticks for a limit order and an amend, and 0 or left out for a market order", e.Limits.MinPrice, e.Limits.MaxPrice)
	}
	if e.Reason == book.ReasonInvalidQty {
		msg += fmt.Sprintf(": the quantity is %d to %d lots", e.Limits.MinQty, e.Limits.MaxQty)
	}
	return msg
}

// Config configures an Engine. Symbols and DataDir are required.
type Config struct {
	// Symbols lists the symbols the engine serves, one book each. A
	// symbol's index in this list is part of every order ID issued for
	// it and is recorded in its command log, so the order must not change
	// between runs. New refuses a DataDir that holds a symbol left out of
	// the list (D080).
	Symbols []string

	// DataDir holds each symbol's command log, <symbol>.log and its
	// segments (D072), and its newest snapshot (D073). It is created if
	// missing; New restores the snapshots and replays the logs after them.
	// One engine at a time can use it.
	DataDir string

	// SegmentSize is the size in bytes at which a symbol's log segment is
	// sealed and the next begun. With interval fsyncs the next segment is
	// created ahead, and a segment that is full before it is ready is
	// sealed after a later batch. The default is 64 MiB up to 16 symbols,
	// and above that 1 GiB divided among the symbols (D072). A size that
	// does not hold a segment header and one record is refused.
	SegmentSize int64

	// SyncInterval is how often a symbol's log is fsynced after writes
	// to it (default 10ms). Each batch is written to the operating system
	// before it is applied, so a process crash loses nothing. The fsyncs
	// run beside the symbol's goroutine, which goes on with later commands
	// meanwhile, so a machine crash may lose the commands taken since the
	// last fsync that has ended began (D031). With
	// more than 100 symbols one round of fsyncs serves all logs (D110) and
	// takes longer: with 1,000 symbols 99% of the commands were on disk
	// within 13 ms at 20,000 a second and 322 ms at full load
	// (bench-results/many-symbols). A negative value fsyncs after every
	// batch, before its replies (D017).
	SyncInterval time.Duration

	// QueueSize is the capacity of each symbol's request queue. The
	// default is 4,096 up to 256 symbols, and above that 1,048,576 divided
	// among the symbols (D067).
	QueueSize int

	// MaxBatch is how many queued requests a symbol's goroutine takes at
	// once (default 256).
	MaxBatch int

	// Clock returns the time stamped on each command, in Unix nanoseconds
	// (default the system clock). It is called once per command, on the
	// goroutine of the command's symbol, before the command is logged.
	// Tests replace it for fixed values and rely on that to stall a book
	// (internal/testclock).
	Clock func() int64

	// History is how many finished orders each symbol remembers for
	// Order. The default is 100,000 up to 256 symbols, and above that
	// 25,600,000 divided among the symbols (D067). The memory for them is
	// taken as orders finish. Open orders are always known (D022).
	History int

	// Trades is how many recent trades each symbol holds for Trades and
	// SettledTrades. The default is 100,000 up to 64 symbols, and above that
	// 6,400,000 divided among the symbols (D091). The memory for them is
	// taken as they come.
	Trades int

	// MaxStops is how many parked stop orders an account can have on each
	// symbol. A new one above that gets ErrTooManyStops (D143). The default is
	// DefaultMaxStops.
	MaxStops int

	// Limits bounds the new orders of the symbols it names. A symbol
	// without an entry has NoLimits (D094).
	Limits map[string]Limits

	// AllowSelfTrade lets an account's orders trade with each other.
	// Without it a new order stops at a resting order of its own account
	// (D095). Account 0 stands for no account, and its orders always can.
	AllowSelfTrade bool

	// ClientIDRetention is how long after an order has ended its client_id
	// still names it, so that a retry gets the order and places none. It is
	// measured in the time of the command log, the timestamps from Clock
	// (D079). 0 is for ever.
	ClientIDRetention time.Duration

	// Logger receives the engine's logs: at startup a command log that
	// was not found or lost a torn tail, the files a crash left, a
	// directory converted from an earlier version and what was recovered, a
	// symbol's log failure, once, a failed snapshot, and a failed order-ID
	// reservation and its recovery (default: discarded).
	Logger *slog.Logger

	// OnSync, if set, gets the duration of every fsync of a symbol's log,
	// failed ones included. It is called on the goroutine that ran the
	// fsync, which waits for it, so it must be quick.
	OnSync func(symbol string, took time.Duration)

	// Spin, if not nil, has each symbol's goroutine spin while the pool has
	// a core free for it, taking cores in the order of Symbols: it polls its
	// queue instead of blocking. A goroutine that finds no core free runs as
	// it would without a pool. The cores go back when the goroutines end.
	Spin *spin.Pool

	// onReplay, if set, receives the events of every command replayed
	// from the logs by New. Tests use it to compare replays.
	onReplay func(symbol string, evs []book.Event)

	// onSnapshot, if set, is called by the snapshotter after each snapshot
	// it took, with the records the snapshot covers and its failure.
	onSnapshot func(symbol string, covered uint64, err error)

	// remove removes the files a snapshot covers (default: os.Remove).
	// Tests keep them elsewhere to replay them.
	remove func(path string) error

	// onSeal, if set, gets the time each seal of a segment held its
	// symbol's goroutine. Benchmarks use it.
	onSeal func(symbol string, took time.Duration)

	// clocks reads the system clock and the monotonic one (default: the
	// process's). Tests set the first ahead.
	clocks func() (wall, passed time.Duration)

	// sealAtSize has a full segment wait for the next segment created
	// ahead, so that segments are sealed at the segment size. Tests use it.
	sealAtSize bool

	// trace, if set, is told of each step whose order D072 and D074 rest
	// on, once it is done: the seal of a segment on its symbol's
	// goroutine, the fsyncs, renames, directory fsyncs and removals of a
	// seal's turn, of the snapshotter and of a start, and the links and
	// files an upgrade makes. Tests check the order.
	trace tracer
}

// tracer is Config.trace: op is "seal", "fsync", "rename", "syncdir",
// "remove", "link" or "create", and name is the base name of the file the
// step changed or made durable, the directory's for "syncdir".
type tracer func(op, name string)

// step tells t of op on path if err is nil, and returns err.
func (t tracer) step(op, path string, err error) error {
	if t != nil && err == nil {
		t(op, filepath.Base(path))
	}
	return err
}

// DefaultSyncInterval is the default of Config.SyncInterval.
const DefaultSyncInterval = 10 * time.Millisecond

// DefaultMaxStops is the default of Config.MaxStops.
const DefaultMaxStops = 500

// The defaults of QueueSize and History keep the engine-wide totals of 256
// symbols when there are more, and that of Trades the total of 64 (D067,
// D091).
const (
	maxDefaultQueueSize = 4096
	maxDefaultHistory   = 100_000
	maxDefaultTrades    = 100_000
	totalQueued         = 256 * maxDefaultQueueSize
	totalHistory        = 256 * maxDefaultHistory
	totalTrades         = 64 * maxDefaultTrades
)

// defaultQueueSize is the queue capacity of each of n symbols by default.
func defaultQueueSize(n int) int { return min(maxDefaultQueueSize, totalQueued/n) }

// defaultHistory is how many finished orders each of n symbols remembers
// by default.
func defaultHistory(n int) int { return min(maxDefaultHistory, totalHistory/n) }

// defaultTrades is how many trades each of n symbols holds by default.
func defaultTrades(n int) int { return min(maxDefaultTrades, totalTrades/n) }

const defaultMaxBatch = 256

var symbolPattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._-]{0,31}$`)

// validSymbol says whether s can be a symbol. IsLocal rejects a log name
// that this Windows maps to a device, such as CON.log or NUL.log.
func validSymbol(s string) bool {
	return symbolPattern.MatchString(s) && filepath.IsLocal(s+".log")
}

// normalize rejects an invalid Config and fills in the defaults.
func (c *Config) normalize() error {
	if len(c.Symbols) == 0 {
		return errors.New("engine: no symbols configured")
	}
	if len(c.Symbols) > MaxSymbols {
		return fmt.Errorf("engine: %d symbols, at most %d", len(c.Symbols), MaxSymbols)
	}
	seen := make(map[string]bool, len(c.Symbols))
	for _, s := range c.Symbols {
		if !validSymbol(s) {
			return fmt.Errorf("engine: invalid symbol %q, want a match of %s that is a valid file name with .log added", s, symbolPattern)
		}
		if seen[s] {
			return fmt.Errorf("engine: duplicate symbol %q", s)
		}
		seen[s] = true
	}
	for s, l := range c.Limits {
		if !seen[s] {
			return fmt.Errorf("engine: limits for %q, which is not a configured symbol", s)
		}
		if err := l.Validate(); err != nil {
			return fmt.Errorf("engine: limits for %q: %w", s, err)
		}
	}
	if c.DataDir == "" {
		return errors.New("engine: no data directory configured")
	}
	if c.QueueSize < 0 {
		return fmt.Errorf("engine: negative QueueSize %d", c.QueueSize)
	}
	if c.QueueSize == 0 {
		c.QueueSize = defaultQueueSize(len(c.Symbols))
	}
	if c.SyncInterval == 0 {
		c.SyncInterval = DefaultSyncInterval
	}
	if c.History < 0 {
		return fmt.Errorf("engine: negative History %d", c.History)
	}
	if c.History == 0 {
		c.History = defaultHistory(len(c.Symbols))
	}
	if c.Trades < 0 {
		return fmt.Errorf("engine: negative Trades %d", c.Trades)
	}
	if c.Trades == 0 {
		c.Trades = defaultTrades(len(c.Symbols))
	}
	if c.MaxStops < 0 {
		return fmt.Errorf("engine: negative MaxStops %d", c.MaxStops)
	}
	if c.MaxStops == 0 {
		c.MaxStops = DefaultMaxStops
	}
	if c.ClientIDRetention < 0 {
		return fmt.Errorf("engine: negative ClientIDRetention %v", c.ClientIDRetention)
	}
	if c.SegmentSize < 0 {
		return fmt.Errorf("engine: negative SegmentSize %d", c.SegmentSize)
	}
	if c.SegmentSize == 0 {
		c.SegmentSize = defaultSegmentSize(len(c.Symbols))
	}
	if least := minSegmentSize(c.Symbols); c.SegmentSize < least {
		return fmt.Errorf("engine: SegmentSize %d is below %d bytes, a segment header and one record", c.SegmentSize, least)
	}
	if c.MaxBatch < 0 {
		return fmt.Errorf("engine: negative MaxBatch %d", c.MaxBatch)
	}
	if c.MaxBatch == 0 {
		c.MaxBatch = defaultMaxBatch
	}
	if c.Clock == nil {
		c.Clock = func() int64 { return time.Now().UnixNano() }
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.DiscardHandler)
	}
	if c.remove == nil {
		c.remove = os.Remove
	}
	if c.clocks == nil {
		c.clocks = systemClocks()
	}
	return nil
}

// openFiles is the most files a process serving an engine of n symbols
// holds open apart from its network connections: two for each symbol, its
// segment and the next one, created ahead or not yet closed after a seal
// (D072), one for each fsync place, which opens the directory to fsync it,
// and 28 of the engine's own and of the process: the lock, the
// snapshotter's file, the order ID reservation's, the three standard
// streams, two of the network poller, two of the runtime, up to four
// listeners and a connection each is refusing, two for each of the four
// /metrics requests the API answers at once, one under /proc and the data
// directory, and two to spare.
func openFiles(n int) uint64 { return 2*uint64(n) + maxSyncs + 28 }

// minConns is how many network connections the limit on open files must
// leave room for beside openFiles for New to start.
const minConns = 32

// checkOpenFiles refuses n symbols where the process may open fewer files
// than they need with minConns network connections. It returns how many
// connections the limit leaves room for, 0 where the platform has none: a
// server that accepts no more leaves every symbol's log the files it needs.
func checkOpenFiles(n int) (int, error) {
	limit, ok := openFileLimit()
	if !ok {
		return 0, nil
	}
	need := openFiles(n)
	if limit < need+minConns {
		return 0, fmt.Errorf("engine: %d symbols need up to %d open files and room for %d network connections, %d in all, and the limit on open files (RLIMIT_NOFILE) is %d: "+
			"raise it, with ulimit -n or LimitNOFILE in a systemd unit, or serve fewer symbols", n, need, minConns, need+minConns, limit)
	}
	return int(min(limit-need, math.MaxInt32)), nil
}

// Engine runs one order book per symbol, each on its own goroutine that
// owns the book and processes requests one at a time (D003), so books need
// no locks and every book's result is deterministic. All Engine methods are
// safe for concurrent use.
type Engine struct {
	markets    []*market
	bySymbol   map[string]*market
	lastIssued atomic.Uint64 // last counter value issued for an order ID
	reserved   atomic.Uint64 // highest counter value durably reserved (D021)
	reserve    sync.Mutex    // serializes extending the reservation
	// reserveErr is the error of the last attempt to extend the
	// reservation, or nil if it succeeded.
	reserveErr atomic.Pointer[error]
	ids        idStore
	layout     idLayout // of the order IDs, the data directory's (D070)
	names      *clientIDs
	// allowSelfTrade is Config.AllowSelfTrade.
	allowSelfTrade bool
	snaps          *snapshotter
	followers      followers
	feeder         feeder
	guard          *guard
	rounds         *rounds // that all logs share, or nil (D110)
	logger         *slog.Logger
	maxConns       int // see MaxConns
	dataDir        string
	clockSteps     atomic.Uint64
	stopClock      chan struct{} // closed by Close
	lock           *os.File      // held on DataDir until Close (D028)
	unlock         sync.Once
	errLock        error // of releasing lock

	// mu guards closed and the sends to market queues, so Close never
	// closes a queue while a send to it is in progress.
	mu     sync.RWMutex
	closed bool
	wg     sync.WaitGroup
}

// New locks cfg.DataDir, restores each symbol's newest snapshot from it and
// replays the command log after it, then starts one goroutine per symbol
// and the snapshotter. Order IDs continue
// after the highest one found in the logs or reserved before (D021). If
// another engine has the directory, New returns ErrDataDirInUse having
// read or written nothing in it.
func New(cfg Config) (*Engine, error) {
	began := time.Now()
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	maxConns, err := checkOpenFiles(len(cfg.Symbols))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}
	lock, err := lockDir(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	e := &Engine{
		bySymbol: make(map[string]*market, len(cfg.Symbols)),
		ids:      idStore{path: filepath.Join(cfg.DataDir, "ids")},
		names:    newClientIDs(int64(cfg.ClientIDRetention)),
		lock:     lock,
		logger:   cfg.Logger,
		maxConns: maxConns,
		dataDir:  cfg.DataDir,

		stopClock:      make(chan struct{}),
		feeder:         feeder{wake: make(chan struct{}, 1)},
		allowSelfTrade: cfg.AllowSelfTrade,
	}
	// A failed start removes the logs and segments it created, which hold
	// only a header: one left behind would bind its symbol to this
	// attempt's index and reject the corrected configuration. It puts back
	// the logs it upgraded, so that an older engine reads them as before.
	var created, upgraded []string
	var renewed []func() error // undo a segment each
	fail := func(err error) (*Engine, error) {
		for _, m := range e.markets {
			_ = m.log.close() // err is the error to report
		}
		// Logs first, durably, as a log without its segment is refused (D081).
		for _, kind := range []string{".log", ".seg"} {
			for _, path := range created {
				if filepath.Ext(path) == kind {
					_ = cfg.trace.step("remove", path, os.Remove(path))
				}
			}
			if len(created) > 0 {
				_ = cfg.trace.step("syncdir", cfg.DataDir, syncDir(cfg.DataDir))
			}
		}
		for _, undo := range renewed {
			_ = undo()
		}
		_ = undoUpgrade(cfg.DataDir, upgraded) // err is the one to report
		if len(renewed)+len(upgraded) > 0 {
			_ = syncDir(cfg.DataDir)
		}
		_ = unlockDir(lock)
		return nil, err
	}
	// DataDir's own entry must survive a machine crash too.
	if err := syncDir(filepath.Dir(filepath.Clean(cfg.DataDir))); err != nil {
		return fail(err)
	}
	// An ids file without a symbol's log points at a wrong volume or a
	// deleted log, unless the symbol is new to this directory.
	_, statErr := os.Stat(e.ids.path)
	hasState := statErr == nil
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		return fail(err)
	}
	e.layout, err = dirLayout(cfg.DataDir, cfg.Symbols, files)
	if err != nil {
		return fail(err)
	}
	if n := len(cfg.Symbols); n > e.layout.maxSymbols() {
		return fail(fmt.Errorf("engine: the data directory's order IDs hold the symbol in %d bits, as v0.1.0 made them, "+
			"so it serves at most %d symbols; %d configured: use a new data directory for more", e.layout, e.layout.maxSymbols(), n))
	}
	e.feeder.e = e
	if e.guard, err = loadGuard(e, cfg.DataDir, cfg.Logger); err != nil {
		return fail(err)
	}
	created, upgraded, err = prepareLogs(cfg.DataDir, cfg.Symbols, e.layout, files, cfg.Logger, cfg.trace)
	if err != nil {
		return fail(err)
	}
	if err := putOnDisk(cfg.DataDir, cfg.Symbols, files, cfg.Logger, cfg.trace); err != nil {
		return fail(err)
	}
	isNew := make(map[string]bool, len(created))
	for _, path := range created {
		isNew[path] = true
	}
	places := make(chan struct{}, maxSyncs)
	e.snaps = newSnapshotter(cfg.DataDir, e.layout, cfg.Symbols, cfg, places)
	var maxCounter, replayed uint64
	var open int
	var halted []string
	for i, s := range cfg.Symbols {
		m, covered, segs, err := openMarket(cfg.DataDir, s, i, e.layout, files[i], cfg, places, e.names)
		if err != nil {
			return fail(err)
		}
		m.snaps, m.followers, m.feeder = e.snaps, &e.followers, &e.feeder
		e.snaps.opened(i, covered, segs)
		path := segPath(cfg.DataDir, s, 1)
		if isNew := isNew[path]; isNew && hasState {
			cfg.Logger.Warn("the data directory was used before and has no log of this symbol, which starts with an empty book: expected if you have just added it; "+
				"otherwise its log was deleted or this is the wrong directory", "symbol", s, "path", path)
		} else if isNew {
			cfg.Logger.Info("command log not found; starting with an empty book", "symbol", s, "path", path)
		}
		e.markets = append(e.markets, m)
		e.bySymbol[s] = m
		maxCounter = max(maxCounter, m.counter)
		replayed += m.log.records - covered
		open += len(m.orders.open)
		m.countOpen()
		if m.halted.Load() {
			halted = append(halted, s)
		}
	}
	start, err := e.ids.load()
	if err != nil {
		return fail(err)
	}
	if !hasState && maxCounter > 0 {
		cfg.Logger.Warn("the data directory has no ids file, as an incomplete copy: order IDs go on after the highest in the logs", "path", e.ids.path)
	}
	start = max(start, maxCounter)
	e.lastIssued.Store(start)
	e.reserved.Store(start)
	if err := e.extendReservation(start); err != nil {
		return fail(err)
	}
	// Last, as it is what an earlier version refuses the directory for.
	undos := make([]func() error, len(e.markets))
	err = inParallel(len(e.markets), func(i int) (err error) {
		undos[i], err = e.markets[i].log.renew()
		return err
	})
	renewed = slices.DeleteFunc(undos, func(undo func() error) bool { return undo == nil })
	if err != nil {
		return fail(err)
	}
	if n := len(renewed); n > 0 {
		cfg.Logger.Info("converted the data directory of an earlier version; an older engine can no longer open it", "symbol_count", n)
	}
	cfg.Logger.Info("recovered", "symbol_count", len(cfg.Symbols), "open_orders", open, "commands_replayed", replayed, "took", time.Since(began).String())
	if len(halted) > 0 {
		cfg.Logger.Warn("these symbols are halted and take no new orders, as the operator left them", "symbols", halted)
	}
	fsyncs := "before every answer"
	if cfg.SyncInterval > 0 {
		fsyncs = "each log on its own"
		if len(cfg.Symbols) > maxOwnRounds {
			fsyncs = "all logs in rounds"
			e.rounds = newRounds(cfg.SyncInterval)
			for _, m := range e.markets {
				m.log.rounds = e.rounds
			}
		}
	}
	cfg.Logger.Info("how the logs are fsynced", "way", fsyncs, "sync_interval", cfg.SyncInterval.String())
	for _, m := range e.markets {
		core := reserveCore(cfg.Spin, m.symbol) // here, so that the symbols take cores in order
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			m.run(core)
		}()
	}
	e.wg.Go(func() { e.watchClock(cfg.clocks) })
	e.wg.Go(e.feeder.run)
	e.snaps.start()
	if err := e.guard.finish(); err != nil {
		return nil, errors.Join(err, e.Close())
	}
	return e, nil
}

// reserveCore takes the core of symbol's goroutine from pool. Without a pool
// it is nil and no name is built for the log.
func reserveCore(pool *spin.Pool, symbol string) *spin.Lease {
	if pool == nil {
		return nil
	}
	return pool.Reserve("symbol " + symbol)
}

// Close stops accepting requests, lets every symbol's goroutine finish the
// requests already queued, fsync and close its log, and waits for them to
// stop. It drops the snapshot being taken, if any, and waits for the
// snapshotter; then it unlocks the data directory. It returns any log
// error. Every call, concurrent or later, waits for the shutdown and
// returns the same error.
func (e *Engine) Close() error {
	e.mu.Lock()
	if !e.closed {
		e.closed = true
		close(e.stopClock)
		for _, m := range e.markets {
			close(m.in)
		}
	}
	e.mu.Unlock()
	e.snaps.close()
	e.wg.Wait()
	e.unlock.Do(func() {
		if e.rounds != nil {
			e.rounds.stop() // the logs are closed
		}
		e.errLock = unlockDir(e.lock)
	})
	var errs []error
	for _, m := range e.markets {
		errs = append(errs, m.closeErr)
	}
	return errors.Join(append(errs, e.errLock)...)
}

// Account identifies who sent a command. The engine logs it with every
// command, and only the account that placed an order may cancel it (D061).
// The API takes it from the key a client presents (D060); the engine gives
// no value a special meaning.
type Account uint32

// NewOrder is a client's new order. The engine assigns its ID and
// timestamp.
type NewOrder struct {
	Account  Account
	Symbol   string
	Side     book.Side
	Type     book.OrderType
	TIF      book.TIF
	Price    book.Price
	Qty      book.Qty
	ClientID string
	// StopPrice, if it is not 0, parks the order until a trade reaches it
	// (D135).
	StopPrice book.Price
}

// Result is the outcome of a command that reached its book: the order ID
// it concerns, the events the book emitted for that order, in order, and its
// status afterwards (the zero OrderStatus if the engine does not
// know the order). Events is shared with event subscribers and must not
// be modified. FirstTrade is the ID of the first trade among them, 0 if
// there is none, and the next ones follow it by one.
//
// If the command triggered parked orders, Events ends before the first of
// them, as they are for their owners to know (D138). What they did to the
// command's own order is in Status. Trades counts all trades of the command,
// theirs included.
type Result struct {
	OrderID    book.OrderID
	Events     []book.Event
	FirstTrade uint64
	Trades     int
	Status     OrderStatus
}

// PlaceOrder assigns the next order ID, validates the order and submits it
// to its symbol's book, then waits until it has been applied. A command
// that fails validation returns an *InvalidError and is not applied; if the
// symbol's queue is full, PlaceOrder returns ErrBusy at once. ctx bounds
// only the submission: if it is already done PlaceOrder submits nothing,
// and once the order is queued PlaceOrder waits for its result (D020). See
// ErrLogFailed for what a log failure means.
//
// Within an account, a client_id names one order, across restarts, until
// Config.ClientIDRetention after the order has ended (D063, D079). An order
// whose account and client_id already name an order is not placed again:
// PlaceOrder returns that order's ID and status and no events, or
// ErrOrderFinished with its ID if the history no longer holds it. If the
// two differ in symbol, side, type, tif, price, stop price or quantity, it
// returns ErrClientIDReused with its ID. If the log has failed since the order was
// placed, its status comes with ErrLogFailed (D123).
func (e *Engine) PlaceOrder(ctx context.Context, o NewOrder) (Result, error) {
	m, cmd, err := e.prepareOrder(ctx, o)
	if err != nil {
		return Result{OrderID: cmd.OrderID}, err
	}
	resp, err := e.send(ctx, m, request{kind: reqCommand, cmd: cmd, account: o.Account, clientID: o.ClientID}, orBusy)
	id := cmd.OrderID
	if resp.id != 0 {
		id = resp.id
	}
	return Result{OrderID: id, Events: resp.events, FirstTrade: resp.firstTrade, Trades: resp.trades, Status: resp.status}, err
}

// CancelOrder submits a cancel of order id, sent by account, to the symbol
// the ID was issued for and waits until it has been handled, with ctx and
// errors as for PlaceOrder. The cancel is logged, and reaches the book only
// if the order rests and account placed it (D061). Otherwise it changes
// nothing, makes no event and returns ErrOrderFinished, with the order's
// status, for account's own finished order that is still in the history
// (see Config.History), and ErrUnknownOrder for any other ID, so another
// account's order answers as one that does not exist. An ID this engine
// cannot have issued returns ErrUnknownOrder without being logged.
func (e *Engine) CancelOrder(ctx context.Context, account Account, id book.OrderID) (Result, error) {
	m, cmd, err := e.prepareCancel(id)
	if err != nil {
		return Result{OrderID: id}, err
	}
	resp, err := e.send(ctx, m, request{kind: reqCommand, cmd: cmd, account: account}, orBusy)
	return Result{OrderID: id, Events: resp.events, Status: resp.status}, err
}

// Amend gives an open order of Account the price Price and the quantity Qty
// in all, what has traded included. Number counts the order's amends: 1 for
// the first, and always one more than OrderStatus.Amends.
type Amend struct {
	Account Account
	OrderID book.OrderID
	Price   book.Price
	Qty     book.Qty
	Number  uint32
	// StopPrice is that of a parked order, and 0 for any other (D136).
	StopPrice book.Price
}

// AmendOrder submits an amend and waits until it has been handled, with ctx
// and errors as for PlaceOrder and, for an order that is finished or not the
// account's, as for CancelOrder. The package book says what becomes of the
// order's place, and when it trades or ends.
//
// The number makes it safe to send an amend again (D126). One that was done
// already is not done twice: AmendOrder returns the order's status and no
// events, also while the symbol is halted, and nothing is logged. One that
// asks for the price and quantity the order has is done without an event, and
// uses its number up. An amend that would make a post_only order trade returns
// ErrWouldTrade and uses its number up: sent again it is refused again, also
// when it would no longer trade. ErrStopReached and ErrAmendMismatch do the
// same. Any other number than the next returns ErrAmendStale. After an error the
// order is as it was, unless the log has failed, and except after those three
// the number is still the next one.
func (e *Engine) AmendOrder(ctx context.Context, a Amend) (Result, error) {
	m, cmd, err := e.prepareAmend(a)
	if err != nil {
		return Result{OrderID: a.OrderID}, err
	}
	resp, err := e.send(ctx, m, request{kind: reqCommand, cmd: cmd, account: a.Account, amend: a.Number}, orBusy)
	return Result{OrderID: a.OrderID, Events: resp.events, FirstTrade: resp.firstTrade, Trades: resp.trades, Status: resp.status}, err
}

// Depth is an L2 snapshot of one book: up to the requested number of
// levels per side, best first, as of the event with Seq LastSeq and the
// trade with ID LastTrade, each 0 if there is none yet, and whether the
// symbol is halted.
type Depth struct {
	Bids, Asks []book.Level
	LastSeq    uint64
	LastTrade  uint64
	Halted     bool
}

// Depth returns up to n levels of each side of symbol's book, taken by the
// book's own goroutine between two commands.
func (e *Engine) Depth(ctx context.Context, symbol string, n int) (Depth, error) {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return Depth{}, ErrUnknownSymbol
	}
	return read(ctx, e, m, func() Depth { return m.depth(n) })
}

// Order returns the status of order id: always for a resting order, and
// for one of the most recently finished orders of its symbol (see
// Config.History). It returns false for any other ID.
func (e *Engine) Order(ctx context.Context, id book.OrderID) (OrderStatus, bool, error) {
	m, ok := e.marketOf(id)
	if !ok {
		return OrderStatus{}, false, nil
	}
	type result struct {
		status OrderStatus
		found  bool
	}
	r, err := read(ctx, e, m, func() (r result) {
		r.status, r.found = m.orders.lookup(id)
		return r
	})
	return r.status, r.found, err
}

// SymbolOf returns the symbol an order ID was issued for, if the engine
// can have issued it.
func (e *Engine) SymbolOf(id book.OrderID) (string, bool) {
	m, ok := e.marketOf(id)
	if !ok {
		return "", false
	}
	return m.symbol, true
}

// Symbols returns the configured symbols, in order.
func (e *Engine) Symbols() []string {
	s := make([]string, len(e.markets))
	for i, m := range e.markets {
		s[i] = m.symbol
	}
	return s
}

// MaxConns returns how many network connections the process may hold open
// so that none takes a file a symbol's log needs: the limit on open files
// less what the engine and the process need, at least 32. It returns 0
// where the platform has no such limit. A server accepts no more.
func (e *Engine) MaxConns() int { return e.maxConns }

// ReservationErr returns why the last attempt to reserve order IDs failed,
// or nil if it succeeded. While it fails, every new order fails; each new
// order tries again, and the first that succeeds clears it (D021).
func (e *Engine) ReservationErr() error {
	if err := e.reserveErr.Load(); err != nil {
		return *err
	}
	return nil
}

// LogErr returns the error that stopped symbol's command log, which wraps
// ErrLogFailed, or nil while the log works or if symbol is unknown. Once
// set it stays until a restart: the symbol accepts no more commands.
func (e *Engine) LogErr(symbol string) error {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return nil
	}
	return m.log.err()
}

// SnapshotErr returns why the last snapshot of symbol failed, or nil if it
// succeeded, none was taken yet or symbol is unknown. The segments it would
// have covered are kept, and the symbol's next sealed segment brings
// another try (D073).
func (e *Engine) SnapshotErr(symbol string) error {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return nil
	}
	return e.snaps.err(m.index)
}

// RemovalErr returns why files that durable snapshots of symbol cover could
// not be removed, while any of them remain, or nil. The symbol's next
// snapshot tries again, and the next start removes those left (D074).
func (e *Engine) RemovalErr(symbol string) error {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return nil
	}
	return e.snaps.removalErr(m.index)
}

// QueueLen returns how many requests wait in symbol's queue.
func (e *Engine) QueueLen(symbol string) (int, bool) {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return 0, false
	}
	return len(m.in), true
}

// OpenOrderCount returns how many orders rested in symbol's book after its last
// batch of requests, without asking the symbol's goroutine. The parked orders
// are not among them (D138).
func (e *Engine) OpenOrderCount(symbol string) int64 {
	m, ok := e.bySymbol[symbol]
	if !ok {
		return 0
	}
	return m.openOrders.Load()
}

// ClientIDCount returns how many client_ids of every account name an order.
func (e *Engine) ClientIDCount() int {
	e.names.mu.Lock()
	defer e.names.mu.Unlock()
	return len(e.names.names)
}

// DataBytes returns the size of the files in the data directory.
func (e *Engine) DataBytes() (n int64, err error) {
	entries, err := os.ReadDir(e.dataDir)
	for _, entry := range entries {
		// On Windows the entry's own size lags behind while a file is open.
		info, err := os.Stat(filepath.Join(e.dataDir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed since
		}
		if err != nil {
			return 0, err
		}
		n += info.Size()
	}
	return n, err
}

// marketOf returns the market an order ID was issued for, if the engine
// can have issued it.
func (e *Engine) marketOf(id book.OrderID) (*market, bool) {
	i := e.layout.symbol(id)
	if c := e.layout.counter(id); c == 0 || c > e.lastIssued.Load() || i >= len(e.markets) {
		return nil, false
	}
	return e.markets[i], true
}

// nextID issues the next order-ID counter value, first extending the
// durable reservation if the value lies beyond it (D021).
func (e *Engine) nextID() (uint64, error) {
	counter := e.lastIssued.Add(1)
	if counter <= e.reserved.Load() {
		return counter, nil
	}
	e.reserve.Lock()
	defer e.reserve.Unlock()
	if counter > e.reserved.Load() {
		// Not once closed: Close unlocks DataDir, and another engine may
		// own the ids file by then.
		e.mu.RLock()
		defer e.mu.RUnlock()
		if e.closed {
			return 0, ErrClosed
		}
		err := e.extendReservation(counter)
		e.noteReservation(err)
		if err != nil {
			return 0, err
		}
	}
	return counter, nil
}

// extendReservation durably reserves the block after from. The caller
// holds e.reserve, or no other goroutine runs yet.
func (e *Engine) extendReservation(from uint64) error {
	high := max(from, e.reserved.Load()) + idBlock
	if err := e.ids.store(high); err != nil {
		return fmt.Errorf("engine: reserving order IDs: %w", err)
	}
	e.reserved.Store(high)
	return nil
}

// noteReservation records how extending the reservation ended, for
// ReservationErr, and logs when it starts or stops failing.
func (e *Engine) noteReservation(err error) {
	var last *error
	if err != nil {
		last = &err
	}
	switch prev := e.reserveErr.Swap(last); {
	case prev == nil && err != nil:
		e.logger.Error("order ID reservation failed; new orders fail until it succeeds", "err", err)
	case prev != nil && err == nil:
		e.logger.Info("order ID reservation succeeded again")
	}
}

// queueFull says what send does when m's queue is full.
type queueFull bool

const (
	orBusy queueFull = true  // return ErrBusy: commands (backpressure)
	orWait queueFull = false // wait for room until ctx ends: queries
)

// read runs f on m's goroutine, between two commands, and returns what f
// returns. If ctx ends first, read returns its error and f may still run
// later. So f must return what it finds and write to no variable of its
// caller, named results among them: a return statement writes those.
func read[T any](ctx context.Context, e *Engine, m *market, f func() T) (T, error) {
	found := new(T)
	if _, err := e.send(ctx, m, request{kind: reqRead, read: func() { *found = f() }}, orWait); err != nil {
		var none T
		return none, err // found is f's from here on
	}
	return *found, nil
}

// send queues r on m and waits for its response.
func (e *Engine) send(ctx context.Context, m *market, r request, full queueFull) (response, error) {
	if err := ctx.Err(); err != nil {
		// Checked first: a select with a ready queue and a done context
		// would pick either case at random.
		return response{}, err
	}
	r.reply = make(chan response, 1)
	if full == orBusy {
		if err := e.enqueue(m, r); err != nil {
			return response{}, err
		}
		// A queued command is always applied (Close drains the queue), so
		// its result is waited for rather than lost to ctx (D020).
		resp := <-r.reply
		return resp, resp.err
	}
	if err := e.enqueueWait(ctx, m, r); err != nil {
		return response{}, err
	}
	select {
	case resp := <-r.reply:
		return resp, resp.err
	case <-ctx.Done():
		return response{}, ctx.Err()
	}
}
