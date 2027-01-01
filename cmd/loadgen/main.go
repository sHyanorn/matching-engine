// Command loadgen offers the SPEC §9 order flow to a running engine at a
// fixed rate and reports the latency distribution (docs/BENCHMARKS.md).
//
// Latency counts from the time each request was due, so it covers the
// whole path from a REST order to the trade push on the WebSocket, and any
// wait for a free connection. A run is valid only if the target rate was
// met, every request succeeded and every trade was pushed once and in
// order (check.go); loadgen exits with an error otherwise.
//
// With -oe it measures the round trip of OE1 Pings instead. With -oe and
// -orders it sends the same flow over one OE1 session and times each command
// from its due time to its Done (oe.go). With -http, the engine's HTTP
// address, it also checks the rise of the engine's trades counter against the
// trade Events in the replies, and -push subscribes to the trade stream, times
// from each order's due time to its first trade push and checks the pushes as
// the REST mode does (oe_check.go).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"runtime/pprof"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("loadgen", flag.ContinueOnError)
	var cfg config
	keyFile := fs.String("key-file", "", "file holding the key to present, in hex, as engine keygen writes it (required)")
	fs.StringVar(&cfg.addr, "addr", "localhost:8080", "engine address")
	fs.StringVar(&cfg.symbol, "symbol", "BTC-USD", "symbol to trade")
	symbolsFile := fs.String("symbols-file", "", "over REST: file of symbols, one per line, that new orders go to in turn, in place of -symbol; each one's trades are checked")
	fs.Float64Var(&cfg.rate, "rate", 50_000, "requests per second")
	fs.DurationVar(&cfg.warmup, "warmup", 10*time.Second, "how long to run before measuring")
	fs.DurationVar(&cfg.duration, "duration", 30*time.Second, "how long to measure")
	fs.IntVar(&cfg.conns, "conns", 64, "keep-alive connections")
	fs.Uint64Var(&cfg.seed, "seed", 1, "seed of the order flow")
	fs.Float64Var(&cfg.sd, "sd", 5, "standard deviation of prices around the mid, in ticks")
	fs.StringVar(&cfg.oeAddr, "oe", "", "send Pings, or with -orders orders, over one OE1 session to this address instead of orders over REST")
	fs.BoolVar(&cfg.orders, "orders", false, "with -oe: send the order flow instead of Pings")
	fs.StringVar(&cfg.httpAddr, "http", "", "with -orders: the engine's HTTP address, to check the rise of its trades counter against the replies")
	fs.BoolVar(&cfg.push, "push", false, "with -orders and -http: also time each order's trade push and check the pushes; the stream reader's CPU is then in the run's latencies")
	fs.BoolVar(&cfg.spin, "spin", true, "with -oe: spin the pacing thread, and on Linux the reading one, pinned to CPUs, instead of sleeping")
	fs.DurationVar(&cfg.maxSendLag, "max-send-lag", 10*time.Microsecond, "with -oe: the largest p99.9 send lag of a valid run")
	out := fs.String("out", "", "file to write the JSON report to")
	cpuProfile := fs.String("cpuprofile", "", "file to write loadgen's own CPU profile to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("loadgen: unexpected argument %q, want flags only", fs.Arg(0))
	}
	set := map[string]bool{} // the flags given, whatever their values
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if err := checkFlows(cfg, set); err != nil {
		return err
	}
	if *symbolsFile != "" {
		if set["symbol"] || cfg.oeAddr != "" {
			return errors.New("loadgen: -symbols-file is for REST runs and replaces -symbol: set neither -symbol nor -oe with it")
		}
		data, err := os.ReadFile(*symbolsFile)
		if err != nil {
			return fmt.Errorf("loadgen: -symbols-file: %w", err)
		}
		for line := range strings.Lines(string(data)) {
			if s := strings.TrimSpace(line); s != "" {
				cfg.symbols = append(cfg.symbols, s)
			}
		}
		if len(cfg.symbols) == 0 {
			return errors.New("loadgen: -symbols-file lists no symbol")
		}
	}
	// The comparisons are written so that NaN fails them.
	requests := cfg.rate * (cfg.warmup + cfg.duration).Seconds()
	if !(cfg.rate > 0) || cfg.duration <= 0 || cfg.warmup < 0 || cfg.conns <= 0 || !(cfg.sd >= 0) || !(requests < math.MaxInt32) {
		return fmt.Errorf("loadgen: -rate %v, -duration %v, -conns %d, -warmup %v, -sd %v (%.0f requests): want -rate, -duration and -conns above 0, -warmup and -sd not below 0, and under 2^31 requests",
			cfg.rate, cfg.duration, cfg.conns, cfg.warmup, cfg.sd, requests)
	}
	if *keyFile == "" {
		return errors.New("loadgen: -key-file is required: the engine takes orders, cancels and OE1 logins only with a key")
	}
	key, err := auth.ReadKeyFile(*keyFile)
	if err != nil {
		return fmt.Errorf("loadgen: -key-file: %w", err)
	}
	cfg.key = key
	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			return err
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			return errors.Join(err, f.Close())
		}
		defer func() {
			pprof.StopCPUProfile()
			_ = f.Close() // a short profile shows when it is read
		}()
	}
	measureFn := measure
	if cfg.oeAddr != "" {
		measureFn = measureOE
	}
	r, err := measureFn(ctx, cfg)
	if err != nil {
		return err
	}
	if err := printReport(stdout, r); err != nil {
		return err
	}
	if *out != "" {
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
			return err
		}
	}
	if !r.Valid {
		return fmt.Errorf("loadgen: invalid run: %s", strings.Join(r.Problems, "; "))
	}
	return nil
}

// checkFlows checks the flags that choose what an OE1 session carries and
// what is checked against the engine's HTTP side. set holds the names of the
// flags that were given.
func checkFlows(cfg config, set map[string]bool) error {
	switch {
	case cfg.orders && cfg.oeAddr == "":
		return errors.New("loadgen: -orders without -oe: the REST mode always sends the order flow")
	case cfg.push && !cfg.orders:
		return errors.New("loadgen: -push without -orders: only the order flow trades")
	case cfg.push && cfg.httpAddr == "":
		return errors.New("loadgen: -push without -http: the trade stream is on the engine's HTTP address")
	case cfg.httpAddr != "" && !cfg.orders:
		return errors.New("loadgen: -http without -orders: only the order flow over -oe has trades to check")
	}
	if cfg.oeAddr != "" && !cfg.orders {
		for _, name := range []string{"seed", "sd"} {
			if set[name] {
				return fmt.Errorf("loadgen: -%s with -oe: Pings have no random part, only -orders uses it", name)
			}
		}
	}
	return nil
}

var latencyRows = []struct{ key, name string }{
	{"trade_push", "order to trade push"},
	{"pong", "request to pong"},
	{"reply", "request to reply"},
	{"service", "service time"},
	{"send_lag", "send lag"},
	{"hiccup", "loadgen hiccup"},
}

func printReport(w io.Writer, r report) error {
	counts := make([]string, 0, len(r.Outcomes))
	for k, n := range r.Outcomes {
		counts = append(counts, fmt.Sprintf("%s %d", k, n))
	}
	slices.Sort(counts)
	var b strings.Builder
	title := r.Symbol
	switch r.Mode {
	case "oe":
		title = "OE1 Pings"
	case "oe_orders":
		title = "OE1 orders on " + r.Symbol
	}
	fmt.Fprintf(&b, "%s: target %.0f/s, achieved %.0f/s over %gs after %gs warmup, ", title, r.TargetRate, r.Achieved, r.Duration, r.Warmup)
	format := "%-20s %9d %8.0f %8.0f %8.0f %8.0f %8.0f %8.0f\n"
	if r.Mode == "" {
		fmt.Fprintf(&b, "%d connections\n", r.Conns)
	} else {
		fmt.Fprintf(&b, "one session, spin %v, reader spins %v, pinned to CPUs %v\n", r.Spin, r.SpinRead, r.Pinned)
		format = "%-20s %9d %8.1f %8.1f %8.1f %8.1f %8.1f %8.1f\n" // round trips of tens of microseconds
	}
	fmt.Fprintf(&b, "%s\n", strings.Join(counts, ", "))
	switch r.Mode {
	case "":
		fmt.Fprintf(&b, "trades: %d in replies, %d pushed, counter rose %d\n", r.Trades.Replies, r.Trades.Pushes, r.Trades.Metric)
	case "oe_orders":
		// The pushes were read with -push, which has the row trade_push, and
		// the counter with -http, which sets CounterRead. The line names what
		// was read, so that a rise of 0 shows that the check ran.
		_, pushed := r.Latency["trade_push"]
		fmt.Fprintf(&b, "trades: %d in replies", r.Trades.Replies)
		if pushed {
			fmt.Fprintf(&b, ", %d pushed", r.Trades.Pushes)
		}
		if r.CounterRead {
			fmt.Fprintf(&b, ", counter rose %d", r.Trades.Metric)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "%-20s %9s %8s %8s %8s %8s %8s %8s\n", "latency (µs)", "count", "p50", "p90", "p99", "p99.9", "p99.99", "max")
	for _, row := range latencyRows {
		s, ok := r.Latency[row.key]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, format, row.name, s.Count, s.P50, s.P90, s.P99, s.P999, s.P9999, s.Max)
	}
	if r.Valid {
		b.WriteString("valid\n")
	} else {
		fmt.Fprintf(&b, "invalid: %s\n", strings.Join(r.Problems, "; "))
	}
	_, err := io.WriteString(w, b.String())
	return err
}
