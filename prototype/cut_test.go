package engine_test

import (
	"encoding/gob"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

var (
	cutDir   = flag.String("cut-dir", "", "data directory")
	cutMnt   = flag.String("cut-mnt", "", "mount point to shut down")
	cutState = flag.String("cut-state", "", "file outside the mount")
	cutAfter = flag.Duration("cut-after", 2*time.Second, "")
	cutN     = flag.Int("cut-symbols", 1, "")
	cutRate  = flag.Float64("cut-rate", 0, "")
	cutSync  = flag.Duration("cut-sync", 0, "")
	cutSeg   = flag.Int64("cut-seg", 0, "")
	cutLog   = flag.String("cut-log", "own", "")
)

type cutSender struct {
	mu     sync.Mutex
	tokens chan struct{}
	syms   []int32
	ans    [][]int64 // by symbol: when each logged command was answered
	t0     time.Time
	failed int
}

func (s *cutSender) Reply(tag uint64, r engine.Reply) {
	if errors.Is(r.Err, engine.ErrLogFailed) {
		s.mu.Lock()
		s.failed++
		s.mu.Unlock()
	} else {
		now := int64(time.Since(s.t0))
		s.mu.Lock()
		s.ans[s.syms[tag]] = append(s.ans[s.syms[tag]], now)
		s.mu.Unlock()
	}
	<-s.tokens
}
func (s *cutSender) Flush() {}

type cutSaved struct {
	Cut int64
	Ans [][]int64
}

func TestCut(t *testing.T) {
	if *cutDir == "" {
		t.Skip()
	}
	n := *cutN
	streams, _ := symbolStreams(n, false)
	names := symbolNames(n)
	e, err := engine.New(engine.Config{Symbols: names, DataDir: *cutDir, AllowSelfTrade: true, SyncInterval: *cutSync, SegmentSize: *cutSeg})
	if err != nil {
		t.Fatal(err)
	}
	unix.Sync()
	if *cutLog != "own" {
		engine.ProbeLogs(e, *cutLog, 1, 0)
	}
	t0 := time.Now()
	s := make([]*cutSender, symbolSenders)
	var stopAll = make(chan struct{})
	for j := range s {
		s[j] = &cutSender{tokens: make(chan struct{}, senderWindow), syms: make([]int32, len(streams[j])), ans: make([][]int64, n), t0: t0}
		go func() {
			ids := make([][]book.OrderID, n)
			for k := range ids {
				ids[k] = make([]book.OrderID, 1)
			}
			a := engine.Account(j + 1)
			for i := range streams[j] {
				select {
				case <-stopAll:
					return
				default:
				}
				op := &streams[j][i]
				s[j].syms[i] = int32(op.sym)
				if *cutRate > 0 {
					due := time.Duration((float64(i*symbolSenders+j) + 1) / *cutRate * 1e9)
					if d := due - time.Since(t0); d > 0 {
						time.Sleep(d)
					}
				}
				for {
					s[j].tokens <- struct{}{}
					var err error
					if op.cancel {
						err = e.SendCancel(s[j], uint64(i), a, ids[op.sym][op.order])
					} else {
						var id book.OrderID
						if id, err = e.SendOrder(s[j], uint64(i), engineOrder(a, names[op.sym], op)); err == nil {
							ids[op.sym] = append(ids[op.sym], id)
						}
					}
					if err == nil {
						break
					}
					<-s[j].tokens
					if !errors.Is(err, engine.ErrBusy) {
						return
					}
				}
			}
		}()
	}
	time.Sleep(*cutAfter)
	mnt, err := os.Open(*cutMnt)
	if err != nil {
		t.Fatal(err)
	}
	cut := int64(time.Since(t0))
	if err := unix.IoctlSetPointerInt(int(mnt.Fd()), 0x8004587d, 2); err != nil { // EXT4_IOC_SHUTDOWN, no log flush
		t.Fatal(err)
	}
	after := int64(time.Since(t0))
	close(stopAll)
	time.Sleep(50 * time.Millisecond)
	all := make([][]int64, n)
	for _, x := range s {
		x.mu.Lock()
		for k := range all {
			for _, v := range x.ans[k] {
				if v <= cut {
					all[k] = append(all[k], v)
				}
			}
		}
		x.mu.Unlock()
	}
	for _, a := range all {
		sort.Slice(a, func(i, j int) bool { return a[i] < a[j] })
	}
	f, _ := os.Create(*cutState)
	if err := gob.NewEncoder(f).Encode(cutSaved{cut, all}); err != nil {
		t.Fatal(err)
	}
	f.Close()
	fmt.Printf("CUT at %v, ioctl took %v\n", time.Duration(cut), time.Duration(after-cut))
	os.Exit(0)
}

func TestCutCheck(t *testing.T) {
	if *cutDir == "" {
		t.Skip()
	}
	f, err := os.Open(*cutState)
	if err != nil {
		t.Fatal(err)
	}
	var sv cutSaved
	if err := gob.NewDecoder(f).Decode(&sv); err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(engine.Config{Symbols: symbolNames(*cutN), DataDir: *cutDir, AllowSelfTrade: true, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		fmt.Printf("CHECK symbols=%d START REFUSED: %.300v\n", *cutN, err)
		return
	}
	rec := e.Records()
	answered, lost, symsLost := 0, 0, 0
	var oldest int64 // age of the oldest answered command that is gone
	firstLost, lastKept := int64(1<<62), int64(0)
	var ages []int64
	for i, a := range sv.Ans {
		answered += len(a)
		k := int(rec[i])
		if k < len(a) {
			symsLost++
			lost += len(a) - k
			oldest = max(oldest, sv.Cut-a[k])
			firstLost = min(firstLost, a[k])
			for _, v := range a[k:] {
				ages = append(ages, sv.Cut-v)
			}
		}
		if k = min(k, len(a)); k > 0 {
			lastKept = max(lastKept, a[k-1])
		}
	}
	keptAfter := 0 // commands kept although answered after the first one lost
	for i, a := range sv.Ans {
		for _, v := range a[:min(int(rec[i]), len(a))] {
			if v > firstLost {
				keptAfter++
			}
		}
	}
	sort.Slice(ages, func(i, j int) bool { return ages[i] < ages[j] })
	p := func(q float64) time.Duration {
		if len(ages) == 0 {
			return 0
		}
		return time.Duration(ages[int(q*float64(len(ages)-1))]).Round(100 * time.Microsecond)
	}
	fmt.Printf("CHECK symbols=%d answered=%d lost=%d in %d symbols; age of a lost one p50 %v p99 %v oldest %v; kept though answered after the first lost: %d\n",
		*cutN, answered, lost, symsLost, p(.5), p(.99), time.Duration(oldest).Round(100*time.Microsecond), keptAfter)
	e.Close()
}
