package engine_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// scripts/power-cut.sh runs TestPowerCut and TestAfterPowerCut by turns, as
// root on a file system of its own. Without -cut-mount both are skipped.
var (
	cutMount   = flag.String("cut-mount", "", "mount point of an ext4 or XFS to shut down; its directory d holds the data")
	cutState   = flag.String("cut-state", "", "file elsewhere for what was answered before the cut")
	cutSymbols = flag.Int("cut-symbols", 1000, "symbols to serve")
	cutRate    = flag.Float64("cut-rate", 20000, "commands a second; 0: as fast as answers allow")
	cutSegment = flag.Int64("cut-segment", 0, "segment size; small, so that logs seal their segments at the cut; 0: the default")
	cutAfter   = flag.Duration("cut-after", 2*time.Second, "when to cut")
)

// cutCounts is what TestPowerCut leaves for TestAfterPowerCut: how old each
// answered command was at the cut, by symbol, the oldest first, and how many
// records of each symbol counted as on disk just before it.
type cutCounts struct {
	Ages   [][]time.Duration
	Synced []uint64
}

func cutConfig() engine.Config {
	return engine.Config{Symbols: symbolNames(*cutSymbols), DataDir: filepath.Join(*cutMount, "d"), AllowSelfTrade: true, SegmentSize: *cutSegment, Logger: slog.New(slog.DiscardHandler)}
}

// cutAnswers notes when each command the engine logged was answered.
type cutAnswers struct {
	tokens chan struct{}
	began  time.Time
	mu     sync.Mutex
	sym    []int             // of each command sent
	at     [][]time.Duration // by symbol
}

func (s *cutAnswers) Reply(tag uint64, r engine.Reply) {
	now := time.Since(s.began)
	if !errors.Is(r.Err, engine.ErrLogFailed) {
		s.mu.Lock()
		s.at[s.sym[tag]] = append(s.at[s.sym[tag]], now)
		s.mu.Unlock()
	}
	<-s.tokens
}

func (s *cutAnswers) Flush() {}

// TestPowerCut serves the commands of BenchmarkEngineSymbols and, after
// -cut-after, has the kernel shut the file system down: from then on nothing
// reaches the disk, also what the system or the journal still held. The
// process ends without closing anything. What the disk has in a cache of its
// own is not lost, so the test does not show whether the kernel flushed it.
func TestPowerCut(t *testing.T) {
	if *cutMount == "" {
		t.Skip("-cut-mount is not set")
	}
	n := *cutSymbols
	streams, _ := symbolStreams(n, false)
	names := symbolNames(n)
	e, err := engine.New(cutConfig())
	if err != nil {
		t.Fatal(err)
	}
	mount, err := os.Open(*cutMount)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	stop := make(chan struct{})
	senders := make([]*cutAnswers, symbolSenders)
	for j := range senders {
		s := &cutAnswers{tokens: make(chan struct{}, senderWindow), began: began, sym: make([]int, len(streams[j])), at: make([][]time.Duration, n)}
		senders[j] = s
		go func() {
			ids := make([][]book.OrderID, n)
			for i := range ids {
				ids[i] = make([]book.OrderID, 1)
			}
			for i := range streams[j] {
				op := &streams[j][i]
				s.mu.Lock()
				s.sym[i] = int(op.sym)
				s.mu.Unlock()
				if *cutRate > 0 {
					time.Sleep(time.Duration(float64(i*symbolSenders+j)/(*cutRate)*1e9) - time.Since(began))
				}
				for {
					select {
					case <-stop:
						return
					case s.tokens <- struct{}{}:
					}
					var err error
					if op.cancel {
						err = e.SendCancel(s, uint64(i), engine.Account(j+1), ids[op.sym][op.order])
					} else {
						var id book.OrderID
						if id, err = e.SendOrder(s, uint64(i), engineOrder(engine.Account(j+1), names[op.sym], op)); err == nil {
							ids[op.sym] = append(ids[op.sym], id)
						}
					}
					if err == nil {
						break
					}
					<-s.tokens // ErrBusy: send it again
				}
			}
			panic("all commands sent before the cut")
		}()
	}
	time.Sleep(*cutAfter)
	synced := engine.Synced(e)
	cut := time.Since(began)
	const shutdown, noLogFlush = 0x8004587d, 2 // EXT4_IOC_SHUTDOWN, XFS_IOC_GOINGDOWN
	if err := unix.IoctlSetPointerInt(int(mount.Fd()), shutdown, noLogFlush); err != nil {
		t.Fatal(err)
	}
	close(stop)
	ages := make([][]time.Duration, n)
	for _, s := range senders {
		s.mu.Lock()
		for i, at := range s.at {
			for _, a := range at {
				if a <= cut {
					ages[i] = append(ages[i], cut-a)
				}
			}
		}
		s.mu.Unlock()
	}
	for _, a := range ages {
		slices.SortFunc(a, func(x, y time.Duration) int { return int(y - x) })
	}
	b, err := json.Marshal(cutCounts{ages, synced})
	if err == nil {
		err = os.WriteFile(*cutState, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(0) // as a power cut would, with the logs open
}

// TestAfterPowerCut starts the engine on what TestPowerCut left, after the
// file system was mounted again. Every record that counted as on disk must be
// there. It says how old the answered commands were that are gone.
func TestAfterPowerCut(t *testing.T) {
	if *cutMount == "" {
		t.Skip("-cut-mount is not set")
	}
	var before cutCounts
	b, err := os.ReadFile(*cutState)
	if err == nil {
		err = json.Unmarshal(b, &before)
	}
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(cutConfig())
	if err != nil {
		t.Fatalf("no start after the cut: %v", err)
	}
	answered, lost, oldest := 0, 0, time.Duration(0)
	for i, records := range engine.Records(e) {
		if synced := int(before.Synced[i]); records < synced {
			t.Errorf("symbol %d has %d records, %d counted as on disk", i, records, synced)
		}
		ages := before.Ages[i]
		answered += len(ages)
		if gone := ages[min(records, len(ages)):]; len(gone) > 0 {
			lost += len(gone)
			oldest = max(oldest, gone[0])
		}
	}
	if err := e.Close(); err != nil {
		t.Error(err)
	}
	if t.Failed() {
		return
	}
	fmt.Printf("CUT symbols %d answered %d lost %d oldest %.1f ms\n", *cutSymbols, answered, lost, float64(oldest)/1e6)
	os.Exit(0) // once, whatever TestMain does
}
