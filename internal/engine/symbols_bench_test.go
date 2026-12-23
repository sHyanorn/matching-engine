package engine_test

import (
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"runtime"
	"runtime/pprof"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/flow"
)

// The benchmarks of D069: throughput and memory from 1 to 10,000 symbols.
// bench-results/symbols/run.sh runs each case in a process of its own.

var idleTime = flag.Duration("idle-time", time.Minute, "how long BenchmarkEngineIdle measures")

// segmentSize is for the measurement of D075, which runs
// BenchmarkEngineSymbols with small segments.
var segmentSize = flag.Int64("segment-size", 0, "Config.SegmentSize of the engines of BenchmarkEngineSymbols (0: the default); above 0 it also reports how long each seal held its symbol")

// symbolCounts are the symbol counts of D069.
var symbolCounts = []int{1, 10, 100, 1_000, 3_000, 10_000}

const (
	symbolsPass    = 1 << 20 // commands in one pass
	symbolSenders  = 2       // senders to the engine, each with its own stream
	senderWindow   = 1024    // commands a sender has sent and not had answered
	restingTotal   = 4_000_000
	restingLevels  = 1_000 // price levels per side, as BenchmarkRestingOrders
	symbolsFlowSD  = 5
	zipfS, zipfV   = 1.1, 1
	symbolsSeedTag = 0x5e
)

// symbolOp is one command of a stream: a new order or a cancel of the
// order with the given number in the flow of its symbol and stream.
type symbolOp struct {
	sym    int32
	order  int32
	price  int32
	qty    int16
	buy    bool
	cancel bool
}

// symbolStreams returns symbolSenders streams that make up one pass of
// symbolsPass commands of the SPEC §9 flow over n symbols. In each stream a
// command's symbol is drawn uniformly or by Zipf (zipf), and each symbol
// has a flow of its own. orders[j][s] counts the new orders of stream j on
// symbol s.
func symbolStreams(n int, zipf bool) (streams [][]symbolOp, orders [][]int32) {
	streams = make([][]symbolOp, symbolSenders)
	orders = make([][]int32, symbolSenders)
	for j := range streams {
		r := rand.New(rand.NewPCG(uint64(j), symbolsSeedTag))
		var z *rand.Zipf
		if zipf && n > 1 {
			z = rand.NewZipf(r, zipfS, zipfV, uint64(n-1))
		}
		gens := make([]*flow.Generator, n)
		ops := make([]symbolOp, symbolsPass/symbolSenders)
		orders[j] = make([]int32, n)
		for i := range ops {
			s := 0
			switch {
			case z != nil:
				s = int(z.Uint64())
			case n > 1:
				s = r.IntN(n)
			}
			if gens[s] == nil {
				gens[s] = flow.New(uint64(j)<<32|uint64(s), symbolsFlowSD)
			}
			op := gens[s].Next()
			ops[i] = symbolOp{sym: int32(s), order: int32(op.Order), price: int32(op.Price), qty: int16(op.Qty), buy: op.Buy, cancel: op.Cancel}
			if !op.Cancel {
				orders[j][s]++
			}
		}
		streams[j] = ops
	}
	return streams, orders
}

func symbolCases(b *testing.B, run func(b *testing.B, n int, zipf bool)) {
	for _, n := range symbolCounts {
		for _, d := range []string{"uniform", "zipf"} {
			b.Run(fmt.Sprintf("S=%d/dist=%s", n, d), func(b *testing.B) { run(b, n, d == "zipf") })
		}
	}
}

// BenchmarkSymbols applies one pass to fresh books on one goroutine, the
// commands of the streams taken in turn. ns/op is one pass.
func BenchmarkSymbols(b *testing.B) {
	symbolCases(b, func(b *testing.B, n int, zipf bool) {
		streams, _ := symbolStreams(n, zipf)
		buf := make([]book.Event, 0, 256)
		var trades int
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			books := make([]*book.Book, n)
			for s := range books {
				books[s] = book.New()
			}
			b.StartTimer()
			for i := range streams[0] {
				for j := range streams {
					op := &streams[j][i]
					buf = books[op.sym].Apply(bookCommand(j, op), buf[:0])
					for _, e := range buf {
						if e.Kind == book.EventTrade {
							trades++
						}
					}
				}
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(b.N)*symbolsPass/b.Elapsed().Seconds(), "cmds/s")
		b.ReportMetric(float64(trades)/float64(b.N)/symbolsPass, "trades/cmd")
	})
}

// bookCommand is op of stream j as a book command. An order's ID is its
// number in the flow of its symbol and stream, times the number of
// streams, plus j: unique in its book.
func bookCommand(j int, op *symbolOp) book.Command {
	id := book.OrderID(op.order)*symbolSenders + book.OrderID(j)
	if op.cancel {
		return book.Command{Kind: book.CommandCancel, OrderID: id}
	}
	side := book.Sell
	if op.buy {
		side = book.Buy
	}
	return book.Command{Kind: book.CommandNewOrder, OrderID: id, Side: side, Type: book.Limit, TIF: book.GTC, Price: book.Price(op.price), Qty: book.Qty(op.qty)}
}

// symbolNames returns n symbol names.
func symbolNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("S%05d", i)
	}
	return names
}

// windowSender sends commands to an engine with up to senderWindow of them
// unanswered, and retries a command the engine is too busy to queue.
type windowSender struct {
	e      *engine.Engine
	tokens chan struct{}
	busy   int
}

func newWindowSender(e *engine.Engine) *windowSender {
	return &windowSender{e: e, tokens: make(chan struct{}, senderWindow)}
}

func (s *windowSender) Reply(uint64, engine.Reply) { <-s.tokens }
func (s *windowSender) Flush()                     {}

// order sends o and returns its ID.
func (s *windowSender) order(o engine.NewOrder) (book.OrderID, error) {
	for {
		s.tokens <- struct{}{}
		id, err := s.e.SendOrder(s, 0, o)
		if !errors.Is(err, engine.ErrBusy) {
			return id, err
		}
		<-s.tokens
		s.busy++
		runtime.Gosched()
	}
}

// cancel sends a cancel of order id by account a.
func (s *windowSender) cancel(a engine.Account, id book.OrderID) error {
	for {
		s.tokens <- struct{}{}
		err := s.e.SendCancel(s, 0, a, id)
		if !errors.Is(err, engine.ErrBusy) {
			return err
		}
		<-s.tokens
		s.busy++
		runtime.Gosched()
	}
}

// wait returns once every command sent has been answered.
func (s *windowSender) wait() {
	for range senderWindow {
		s.tokens <- struct{}{}
	}
	for range senderWindow {
		<-s.tokens
	}
}

// runSenders runs send(j, sender) for each of symbolSenders senders at
// once, waits for every answer and returns the busy answers.
func runSenders(e *engine.Engine, send func(j int, s *windowSender) error) (busy int, err error) {
	var wg sync.WaitGroup
	senders := make([]*windowSender, symbolSenders)
	errs := make([]error, symbolSenders)
	for j := range senders {
		senders[j] = newWindowSender(e)
		wg.Go(func() {
			errs[j] = send(j, senders[j])
			senders[j].wait()
		})
	}
	wg.Wait()
	for j, s := range senders {
		busy += s.busy
		if err == nil {
			err = errs[j]
		}
	}
	return busy, err
}

// symbolsEngine starts an engine with names on dir and counts its fsyncs,
// with segments of -segment-size; seals, if not nil, gets the time of each
// seal of a segment.
func symbolsEngine(b *testing.B, names []string, dir string, syncs *atomic.Int64, seals *sealTimes) *engine.Engine {
	b.Helper()
	cfg := engine.Config{
		Symbols: names, DataDir: dir, SegmentSize: *segmentSize, AllowSelfTrade: true, // each sender has one account
		OnSync: func(string, time.Duration) { syncs.Add(1) },
	}
	if seals != nil {
		engine.OnSeal(&cfg, seals.add)
	}
	e, err := engine.New(cfg)
	if err != nil {
		b.Fatal(err)
	}
	return e
}

// sealTimes holds how long each seal of a segment held its symbol.
type sealTimes struct {
	mu   sync.Mutex
	took []time.Duration
}

func (s *sealTimes) add(_ string, took time.Duration) {
	s.mu.Lock()
	s.took = append(s.took, took)
	s.mu.Unlock()
}

// report reports the seals per pass of passes and, if there were any, the
// 50th and 99th percentiles and the most they took, in milliseconds.
func (s *sealTimes) report(b *testing.B, passes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.ReportMetric(float64(len(s.took))/float64(passes), "seals")
	if len(s.took) == 0 {
		return
	}
	slices.Sort(s.took)
	at := func(p int) float64 { // nearest rank
		return s.took[(len(s.took)*p+99)/100-1].Seconds() * 1e3
	}
	b.ReportMetric(at(50), "seal-p50-ms")
	b.ReportMetric(at(99), "seal-p99-ms")
	b.ReportMetric(at(100), "seal-max-ms")
}

// BenchmarkEngineSymbols sends one pass to a fresh engine from
// symbolSenders senders, each with its own stream and account. ns/op is
// one pass, from the first send to the last answer. Besides cmds/s it
// reports, per pass, the CPU seconds of the process, GC cycles, fsyncs and
// busy answers while the pass ran, the threads the process made (Go does
// not end its threads, so this is the peak), and the seconds New took to
// start the engine, Close to close it, and New to replay its logs. With
// -segment-size it also reports the seals of segments per pass and how
// long they held their symbols (sealTimes.report).
func BenchmarkEngineSymbols(b *testing.B) {
	symbolCases(b, func(b *testing.B, n int, zipf bool) {
		streams, orders := symbolStreams(n, zipf)
		names := symbolNames(n)
		var cpu, startS, closeS, replayS float64
		var gcs uint32
		var syncs atomic.Int64
		var fsyncs int64
		var busy int
		var seals *sealTimes
		if *segmentSize > 0 {
			seals = new(sealTimes)
		}
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			dir := b.TempDir()
			t0 := time.Now()
			e := symbolsEngine(b, names, dir, &syncs, seals)
			startS += time.Since(t0).Seconds()
			ids := make([][][]book.OrderID, symbolSenders)
			for j := range ids {
				ids[j] = make([][]book.OrderID, n)
				for s := range ids[j] {
					ids[j][s] = make([]book.OrderID, 1, orders[j][s]+1)
				}
			}
			cpu0, gc0, syncs0 := cpuSeconds(), numGC(), syncs.Load()
			b.StartTimer()
			nb, err := runSenders(e, func(j int, s *windowSender) error {
				a := engine.Account(j + 1)
				for i := range streams[j] {
					op := &streams[j][i]
					if op.cancel {
						if err := s.cancel(a, ids[j][op.sym][op.order]); err != nil {
							return err
						}
						continue
					}
					id, err := s.order(engineOrder(a, names[op.sym], op))
					if err != nil {
						return err
					}
					ids[j][op.sym] = append(ids[j][op.sym], id)
				}
				return nil
			})
			b.StopTimer()
			if err != nil {
				b.Fatal(err)
			}
			cpu += cpuSeconds() - cpu0
			gcs += numGC() - gc0
			fsyncs += syncs.Load() - syncs0
			busy += nb
			t1 := time.Now()
			if err := e.Close(); err != nil {
				b.Fatal(err)
			}
			closeS += time.Since(t1).Seconds()
			t2 := time.Now()
			e = symbolsEngine(b, names, dir, &syncs, nil)
			replayS += time.Since(t2).Seconds()
			if err := e.Close(); err != nil {
				b.Fatal(err)
			}
		}
		per := float64(b.N)
		b.ReportMetric(per*symbolsPass/b.Elapsed().Seconds(), "cmds/s")
		b.ReportMetric(cpu/per, "cpu-s")
		b.ReportMetric(float64(gcs)/per, "gcs")
		b.ReportMetric(float64(threadsMade()), "threads")
		b.ReportMetric(float64(fsyncs)/per, "fsyncs")
		b.ReportMetric(float64(busy)/per, "busy")
		b.ReportMetric(startS/per, "start-s")
		b.ReportMetric(closeS/per, "close-s")
		b.ReportMetric(replayS/per, "replay-s")
		if seals != nil {
			seals.report(b, b.N)
		}
	})
}

func engineOrder(a engine.Account, symbol string, op *symbolOp) engine.NewOrder {
	o := engine.NewOrder{Account: a, Symbol: symbol, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: book.Price(op.price), Qty: book.Qty(op.qty)}
	if op.buy {
		o.Side = book.Buy
	}
	return o
}

// restingCommand is the i-th order of restingTotal spread over n books:
// order i goes to book i%n, where it is the (i/n)-th order of a book of
// BenchmarkRestingOrders, outside the flow's prices and restingLevels
// levels deep on each side.
func restingCommand(i, n int) (sym int, cmd book.Command) {
	k := i / n
	side, p := book.Buy, book.Price(flow.Mid-1_000-k/2%restingLevels)
	if k%2 == 1 {
		side, p = book.Sell, book.Price(flow.Mid+1_000+k/2%restingLevels)
	}
	return i % n, book.Command{Kind: book.CommandNewOrder, OrderID: book.OrderID(1 + k), Side: side, Type: book.Limit, TIF: book.GTC, Price: p, Qty: 10}
}

func memoryCases(b *testing.B, run func(b *testing.B, n, orders int)) {
	for _, n := range symbolCounts {
		b.Run(fmt.Sprintf("S=%d/shape=resting", n), func(b *testing.B) { run(b, n, restingTotal) })
		b.Run(fmt.Sprintf("S=%d/shape=empty", n), func(b *testing.B) { run(b, n, 0) })
	}
}

// reportMemory reports the live heap held since before (after a full
// collection), the stacks in use and the process's resident memory.
func reportMemory(b *testing.B, before uint64, orders int) {
	held := liveHeapBytes() - before
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	b.ReportMetric(float64(held)/(1<<20), "heap-MiB")
	if orders > 0 {
		b.ReportMetric(float64(held)/float64(orders), "B/order")
	}
	b.ReportMetric(float64(m.StackInuse)/(1<<20), "stack-MiB")
	b.ReportMetric(float64(rssBytes())/(1<<20), "rss-MiB")
}

// BenchmarkSymbolsMemory builds n books and rests restingTotal orders over
// them, or none (empty), and reports the memory they hold.
func BenchmarkSymbolsMemory(b *testing.B) {
	memoryCases(b, func(b *testing.B, n, orders int) {
		for range b.N {
			before := liveHeapBytes()
			books := make([]*book.Book, n)
			for s := range books {
				books[s] = book.New()
			}
			buf := make([]book.Event, 0, 8)
			for i := range orders {
				s, cmd := restingCommand(i, n)
				buf = books[s].Apply(cmd, buf[:0])
			}
			b.StopTimer()
			reportMemory(b, before, orders)
			runtime.KeepAlive(books)
			b.StartTimer()
		}
	})
}

// BenchmarkEngineSymbolsMemory starts an engine with n symbols and rests
// restingTotal orders over them from symbolSenders senders, or none
// (empty), and reports the memory the engine holds.
func BenchmarkEngineSymbolsMemory(b *testing.B) {
	memoryCases(b, func(b *testing.B, n, orders int) {
		names := symbolNames(n)
		var syncs atomic.Int64
		for range b.N {
			before := liveHeapBytes()
			e := symbolsEngine(b, names, b.TempDir(), &syncs, nil)
			_, err := runSenders(e, func(j int, s *windowSender) error {
				for i := j; i < orders; i += symbolSenders {
					sym, cmd := restingCommand(i, n)
					o := engine.NewOrder{Symbol: names[sym], Side: cmd.Side, Type: cmd.Type, TIF: cmd.TIF, Price: cmd.Price, Qty: cmd.Qty}
					if _, err := s.order(o); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				b.Fatal(err)
			}
			b.StopTimer()
			reportMemory(b, before, orders)
			b.ReportMetric(float64(threadsMade()), "threads")
			if err := e.Close(); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
	})
}

// BenchmarkEngineIdle starts an engine with 10,000 symbols, rests one
// order on each, waits for their fsyncs to finish and then reports the CPU
// the process uses in -idle-time with no commands, and the fsyncs in it.
func BenchmarkEngineIdle(b *testing.B) {
	const n = 10_000
	b.Run(fmt.Sprintf("S=%d", n), func(b *testing.B) {
		names := symbolNames(n)
		var syncs atomic.Int64
		var cpu, wall float64
		var fsyncs int64
		for range b.N {
			e := symbolsEngine(b, names, b.TempDir(), &syncs, nil)
			base := syncs.Load()
			_, err := runSenders(e, func(j int, s *windowSender) error {
				for i := j; i < n; i += symbolSenders {
					o := engine.NewOrder{Symbol: names[i], Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: flow.Mid + 1_000, Qty: 10}
					if _, err := s.order(o); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				b.Fatal(err)
			}
			// Each symbol's one write makes one fsync, through the places of
			// D068. The window starts once they have all finished, or after
			// a minute; the fsyncs metric counts any that fall in it.
			for limit := time.Now().Add(time.Minute); syncs.Load() < base+n && time.Now().Before(limit); {
				time.Sleep(10 * time.Millisecond)
			}
			// The timers set with the last fsyncs fire once more and stop.
			time.Sleep(100 * time.Millisecond)
			cpu0, syncs0, t0 := cpuSeconds(), syncs.Load(), time.Now()
			time.Sleep(*idleTime)
			cpu += cpuSeconds() - cpu0
			wall += time.Since(t0).Seconds()
			fsyncs += syncs.Load() - syncs0
			if err := e.Close(); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(cpu/float64(b.N), "cpu-s")
		b.ReportMetric(cpu/wall, "cores")
		b.ReportMetric(float64(fsyncs)/float64(b.N), "fsyncs")
	})
}

func liveHeapBytes() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func numGC() uint32 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.NumGC
}

// threadsMade is how many OS threads the process has made.
func threadsMade() int { return pprof.Lookup("threadcreate").Count() }
