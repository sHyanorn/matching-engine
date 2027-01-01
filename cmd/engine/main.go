// Command engine serves the matching engine over HTTP and WebSocket.
//
//	engine -keys FILE [flags]               serve
//	engine keygen [-keys FILE] ACCOUNT KEYFILE   make a key for ACCOUNT
//	engine backup [-data DIR] TO            copy the data directory of a running engine
//	engine healthcheck [-addr ADDR]         ask a running engine for /healthz
//	engine -version                         print the version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sHyanorn/matching-engine/internal/api"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/oe"
	"github.com/sHyanorn/matching-engine/internal/spin"
)

const defaultAddr = ":8080"

// version is set by the Dockerfile's build, which has no git history to
// take it from. It is empty in every other build.
var version string

// engineVersion returns version or, without it, what the go command
// recorded: the release that go install fetched, or for a build in a
// checkout its tag or a version made of the commit.
func engineVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && version == "" {
		return info.Main.Version
	}
	return version
}

func main() {
	var err error
	switch {
	case len(os.Args) > 1 && os.Args[1] == "healthcheck":
		err = healthcheck(os.Args[2:])
	case len(os.Args) > 1 && os.Args[1] == "keygen":
		err = keygen(os.Args[2:], os.Stdout)
	case len(os.Args) > 1 && os.Args[1] == "backup":
		err = backup(os.Args[2:], os.Stdout)
	default:
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = run(ctx, os.Args[1:], os.Stdout)
		stop()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, withOwner(err))
		os.Exit(1)
	}
}

// withOwner adds to a refused access to a file which user needs it. A
// directory of the host mounted into a container often belongs to another.
func withOwner(err error) error {
	var file *fs.PathError
	if uid := os.Getuid(); uid >= 0 && errors.As(err, &file) && errors.Is(file, fs.ErrPermission) {
		return fmt.Errorf("%w: the engine runs as user %d, to whom the directory must belong "+
			"(for one of the host mounted into a container: sudo chown -R %d:%d DIRECTORY)", err, uid, uid, os.Getgid())
	}
	return err
}

// healthcheck asks the engine listening on -addr for /healthz and fails
// unless it answers 200, for container health checks: the image has no
// shell or curl. A host left empty or unspecified means this machine.
func healthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr, "the engine's listen address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("healthcheck: unexpected argument %q, want flags only", fs.Arg(0))
	}
	host, port, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if host == "" || net.ParseIP(host).IsUnspecified() {
		host = "127.0.0.1"
	}
	client := http.Client{Timeout: 2 * time.Second}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/healthz"} // escapes an IPv6 zone
	resp, err := client.Get(u.String())
	if err != nil {
		return err
	}
	_ = resp.Body.Close() // the status is all that is needed
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: /healthz answered %s", resp.Status)
	}
	return nil
}

// oeMaxSymbols is how many symbols OE1 can name: one byte each (D067).
const oeMaxSymbols = 256

// symbolsFrom returns the symbols of -symbols-file if it is set, one per
// line with blank lines skipped, and those of -symbols otherwise. Setting
// both is an error.
func symbolsFrom(fs *flag.FlagSet, list, file string) ([]string, error) {
	if file == "" {
		return strings.Split(list, ","), nil
	}
	both := false
	fs.Visit(func(f *flag.Flag) { both = both || f.Name == "symbols" })
	if both {
		return nil, errors.New("engine: set -symbols or -symbols-file, not both")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("engine: -symbols-file: %w", err)
	}
	var symbols []string
	for line := range strings.Lines(string(data)) {
		if s := strings.TrimSpace(line); s != "" {
			symbols = append(symbols, s)
		}
	}
	return symbols, nil
}

// listSymbols names symbols for the start log: the first ten, and how many
// more there are.
func listSymbols(symbols []string) string {
	const shown = 10
	if len(symbols) <= shown {
		return strings.Join(symbols, ",")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(symbols[:shown], ","), len(symbols)-shown)
}

// run starts the engine and the HTTP server and serves until ctx ends, then
// shuts down gracefully: /healthz answers 503, the server stops accepting and
// finishes in-flight requests (up to -shutdown-timeout), WebSocket
// connections and OE1 sessions are closed, and the engine drains its queues,
// syncs and closes its logs. Before serving it writes one line, "listening on
// HOST:PORT", to stdout, then with -oe-addr "oe listening on HOST:PORT" and
// with -operator-addr "operator listening on HOST:PORT". Its listeners
// together hold no more connections than the limit on open files leaves room
// for, and close the others at once. With -version it prints the version and
// serves nothing.
func run(ctx context.Context, args []string, stdout io.Writer) (err error) {
	fs := flag.NewFlagSet("engine", flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr, "listen address")
	data := fs.String("data", "data", "directory for the command logs and snapshots")
	keysPath := fs.String("keys", "", "file of the keys that may place, cancel and look up orders, one \"ACCOUNT SHA256\" line per key (required; see keygen)")
	symbols := fs.String("symbols", "BTC-USD,ETH-USD", "comma-separated symbols; their order must not change between runs")
	symbolsFile := fs.String("symbols-file", "", "file of the symbols, one per line, in place of -symbols; their order must not change between runs")
	limitsFile := fs.String("limits-file", "", "file of limits on the price and quantity of new orders, one symbol per line: SYMBOL price=LOW:HIGH qty=LOW:HIGH")
	syncInterval := fs.Duration("sync-interval", engine.DefaultSyncInterval, "how often to fsync the command logs; negative: after every batch")
	queueSize := fs.Int("queue-size", 0, "capacity of each symbol's command queue; 0: 4096, or 1048576 divided among the symbols above 256")
	segmentSize := fs.Int64("segment-size", 0, "bytes at which a symbol's log segment is sealed and a snapshot of the symbol taken; 0: 64 MiB, or 1 GiB divided among the symbols above 16")
	retention := fs.Duration("client-id-retention", 24*time.Hour, "how long after an order has ended a retry with its client_id still gets it and places none, in the time of the command log; "+
		"0: for ever. A longer time set later does not bring back client_ids already dropped")
	trades := fs.Int("trades", 0, "how many recent trades each symbol holds; the operator loses those it has not read by then. 0: 100000, or 6400000 divided among the symbols above 64")
	maxStops := fs.Int("max-stops", engine.DefaultMaxStops, "how many stop orders an account can have parked on each symbol. A lower number set later leaves those that are parked")
	operatorAddr := fs.String("operator-addr", "", "address to serve the operator's routes on (docs/API.md), apart from the API; needs a key of the operator's in -keys; off if empty")
	allowSelfTrade := fs.Bool("allow-self-trade", false, "let an account's orders trade with each other, for a load test or a simulation with one key; otherwise a new order that reaches one of its own account is canceled")
	shutdownTimeout := fs.Duration("shutdown-timeout", 10*time.Second, "how long to wait for in-flight requests on shutdown")
	pprofAddr := fs.String("pprof", "", "address to serve net/http/pprof on, apart from the API; off if empty")
	oeAddr := fs.String("oe-addr", "", "address to serve OE1 binary order entry on (docs/API.md); off if empty")
	oeSpin := fs.Bool("oe-spin", false, "spin, lock and pin the OE1 path, Linux only, needs -oe-addr: each symbol's goroutine and each session's reader and writer "+
		"runs locked to an OS thread pinned to a CPU of its own, one per physical core, and polls instead of blocking. "+
		"Cores go to the symbols in order at start, then to each session's reader and writer as it logs in, at most GOMAXPROCS-1 of them; "+
		"a goroutine that finds none free runs as usual, and a session's cores are freed when its connection ends")
	showVersion := fs.Bool("version", false, "print the engine's version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("engine: unexpected argument %q, want flags only (backup, healthcheck and keygen only as the first argument)", fs.Arg(0))
	}
	if *showVersion {
		_, err := fmt.Fprintln(stdout, engineVersion())
		return err
	}
	if *oeSpin && *oeAddr == "" {
		return errors.New("engine: -oe-spin needs -oe-addr: it spins the OE1 path, which is off without it")
	}
	if *syncInterval == 0 {
		return errors.New("engine: -sync-interval 0 is no interval: -1ms fsyncs after every batch, before its answers")
	}
	if *maxStops == 0 {
		return fmt.Errorf("engine: -max-stops 0 is no number of stop orders: give 1 at least, or leave it out for %d", engine.DefaultMaxStops)
	}
	symbolList, err := symbolsFrom(fs, *symbols, *symbolsFile)
	if err != nil {
		return err
	}
	if *oeAddr != "" && len(symbolList) > oeMaxSymbols {
		return fmt.Errorf("engine: -oe-addr serves at most %d symbols, as OE1 names a symbol in one byte; %d configured", oeMaxSymbols, len(symbolList))
	}
	if *keysPath == "" {
		return errors.New("engine: -keys is required: orders and cancels need a key (make one with: engine keygen -keys FILE ACCOUNT KEYFILE)")
	}
	keys, err := auth.Load(*keysPath)
	if err != nil {
		return fmt.Errorf("engine: -keys: %w", err)
	}
	if *operatorAddr != "" && !keys.HasOperator() {
		return fmt.Errorf("engine: -operator-addr needs a key of the operator's, and %s has none (make one with: engine keygen -keys %s operator KEYFILE)", *keysPath, *keysPath)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	limits, err := readLimits(*limitsFile, symbolList)
	if err != nil {
		return err
	}
	if *limitsFile != "" {
		free := slices.DeleteFunc(slices.Clone(symbolList), func(s string) bool { _, ok := limits[s]; return ok })
		logger.Info("limits on new orders", "symbol_count", len(limits), "without_limits", listSymbols(free))
	}
	var spinPool *spin.Pool // nil without -oe-spin
	if *oeSpin {
		if spinPool, err = spin.New(logger); err != nil {
			return fmt.Errorf("engine: -oe-spin: %w", err)
		}
	}

	fsyncTimes := api.NewFsyncTimes()
	eng, err := engine.New(engine.Config{
		Symbols:           symbolList,
		DataDir:           *data,
		SyncInterval:      *syncInterval,
		QueueSize:         *queueSize,
		SegmentSize:       *segmentSize,
		ClientIDRetention: *retention,
		Trades:            *trades,
		MaxStops:          *maxStops,
		Limits:            limits,
		AllowSelfTrade:    *allowSelfTrade,
		Logger:            logger,
		OnSync:            fsyncTimes.Observe,
		Spin:              spinPool,
	})
	if err != nil {
		return err
	}
	// Last on every path: the engine closes once nothing can reach it.
	defer func() {
		if err = errors.Join(err, eng.Close()); err == nil {
			logger.Info("stopped")
		}
	}()
	accounts, err := eng.AccountsWithOrders(context.Background()) // a signal during the start ends the engine as one after it does
	if err != nil {
		return err
	}
	if keyless := keys.Keyless(accounts); len(keyless) > 0 {
		logger.Warn("these accounts have open or parked orders and no key, and their orders can still trade: give them a key, or cancel the orders on the operator's port",
			"account_count", len(keyless), "first_accounts", keyless[:min(len(keyless), 10)])
	}
	var conns *connLimit // nil where the platform has no limit on open files
	if n := eng.MaxConns(); n > 0 {
		conns = &connLimit{max: int64(n), logger: logger}
	}
	srv := api.New(eng, api.Options{Keys: keys, Logger: logger, FsyncTimes: fsyncTimes, Version: engineVersion()})
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	// The timeouts bound each request, so a stalled client cannot hold a
	// handler or delay shutdown. An order or cancel restarts the write
	// timeout once its result is ready, as a queued command is applied
	// however long it waited (D020). A WebSocket connection is hijacked,
	// which clears the timeouts; ws.go bounds its own writes.
	newServer := func(h http.Handler) *http.Server {
		return &http.Server{
			Handler:        h,
			ReadTimeout:    5 * time.Second,
			WriteTimeout:   5 * time.Second,
			IdleTimeout:    60 * time.Second,
			MaxHeaderBytes: 16 << 10,
		}
	}
	hs, ops := newServer(srv.Handler()), newServer(srv.OperatorHandler())
	var opsLn net.Listener
	if *operatorAddr != "" {
		if opsLn, err = net.Listen("tcp", *operatorAddr); err != nil {
			return errors.Join(err, ln.Close())
		}
		go func() {
			if err := ops.Serve(conns.listen(opsLn)); !errors.Is(err, http.ErrServerClosed) {
				logger.Error("operator listener failed", "err", err)
			}
		}()
		defer func() { _ = ops.Close() }() // before the engine closes
	}
	if *pprofAddr != "" {
		pl, err := net.Listen("tcp", *pprofAddr)
		if err != nil {
			return errors.Join(err, ln.Close())
		}
		// No write timeout: a CPU profile or trace streams for as long as
		// it was asked to run.
		ps := &http.Server{Handler: pprofHandler(), ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = ps.Serve(conns.listen(pl)) }() // ends with ps.Close
		defer func() { _ = ps.Close() }()
		logger.Info("serving pprof", "addr", pl.Addr().String())
	}
	var oeLn net.Listener
	var oeSrv *oe.Server
	if *oeAddr != "" {
		if oeLn, err = net.Listen("tcp", *oeAddr); err != nil {
			return errors.Join(err, ln.Close())
		}
		oeSrv = oe.NewServer(oe.ServerOptions{Engine: eng, Keys: keys, Counts: srv, Symbols: eng.Symbols(), Logger: logger, Spin: spinPool})
		go func() {
			if err := oeSrv.Serve(conns.listen(oeLn)); err != nil {
				logger.Error("oe listener failed", "err", err)
			}
		}()
		defer func() { _ = oeSrv.Close() }() // before the engine closes
	}
	if _, err := fmt.Fprintf(stdout, "listening on %s\n", ln.Addr()); err != nil {
		return errors.Join(err, ln.Close())
	}
	if oeLn != nil {
		if _, err := fmt.Fprintf(stdout, "oe listening on %s\n", oeLn.Addr()); err != nil {
			return errors.Join(err, ln.Close())
		}
		logger.Info("serving oe", "addr", oeLn.Addr().String())
	}
	if opsLn != nil {
		if _, err := fmt.Fprintf(stdout, "operator listening on %s\n", opsLn.Addr()); err != nil {
			return errors.Join(err, ln.Close())
		}
		logger.Info("serving the operator", "addr", opsLn.Addr().String())
	}
	logger.Info("listening", "version", engineVersion(), "addr", ln.Addr().String(), "symbols", listSymbols(symbolList), "data", *data)

	served := make(chan error, 1)
	go func() { served <- hs.Serve(conns.listen(ln)) }()
	select {
	case <-ctx.Done():
	case err := <-served: // the listener failed
		return err
	}

	logger.Info("shutting down")
	srv.BeginShutdown()
	if oeSrv != nil {
		oeSrv.BeginShutdown()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), *shutdownTimeout)
	defer cancel()
	err = errors.Join(hs.Shutdown(shutdownCtx), ops.Shutdown(shutdownCtx))
	srv.CloseStreams()
	if errServe := <-served; !errors.Is(errServe, http.ErrServerClosed) {
		err = errors.Join(err, errServe)
	}
	return err
}

func pprofHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}
