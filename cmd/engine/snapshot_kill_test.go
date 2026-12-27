package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// linkSegments hard-links every segment of symbol that appears in dir into twin
// until stop is closed, so that the records the engine removes stay
// replayable. It signals tmp when a snapshot's temporary file appears, snap
// when a new snapshot does and next while a next segment created ahead is
// there.
func linkSegments(dir, twin string, stop <-chan struct{}, tmp, snap, next chan<- struct{}) error {
	linked, snaps := map[string]bool{}, map[string]bool{}
	signal := func(c chan<- struct{}) {
		select {
		case c <- struct{}{}:
		default:
		}
	}
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, symbol+".") {
				continue // of an idle symbol
			}
			switch {
			case strings.HasSuffix(name, ".seg") && !linked[name]:
				err := os.Link(filepath.Join(dir, name), filepath.Join(twin, name))
				if errors.Is(err, fs.ErrNotExist) {
					continue // removed already: seen again, or never needed
				}
				if err != nil {
					return err
				}
				linked[name] = true
			case strings.HasSuffix(name, ".snap.tmp"):
				signal(tmp)
			case strings.HasSuffix(name, ".snap") && !snaps[name]:
				snaps[name] = true
				signal(snap)
			case strings.HasSuffix(name, ".next"):
				signal(next)
			}
		}
		time.Sleep(200 * time.Microsecond)
	}
}

// TestKillDuringSnapshot kills the engine twenty times while orders trade, with
// segments of 16 KiB so that it seals segments and takes snapshots all the
// time: at random moments, once a snapshot's temporary file appears, once a
// new snapshot appears and while a next segment created ahead is there.
// Every acknowledged command must survive every kill, as floor.check says,
// and no order or amend sent again be done twice. The startup logs must
// show a kill that left a snapshot's temporary file, one that left files a
// snapshot covers and one that left a next segment, which the start
// removes; up to 100 kills are made for them. At the end a start from the
// data directory must equal a start that replays every record the engine
// wrote, kept in hard links.
func TestKillDuringSnapshot(t *testing.T) { eachWay(t, killDuringSnapshot) }

func killDuringSnapshot(t *testing.T, idle []string) {
	const (
		traders  = 8
		kills    = 20
		maxKills = 100
	)
	bin := buildEngine(t)
	dir, twin := t.TempDir(), t.TempDir()
	f, flags := newFloor(t, traders, idle, symbol)
	flags = append(flags, "-segment-size", "16384")
	stop, watched := make(chan struct{}), make(chan error, 1)
	tmpSeen, snapSeen, nextSeen := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	go func() { watched <- linkSegments(dir, twin, stop, tmpSeen, snapSeen, nextSeen) }()
	var once sync.Once
	var watchErr error
	stopWatching := func() error {
		once.Do(func() { close(stop); watchErr = <-watched })
		return watchErr
	}
	t.Cleanup(func() { _ = stopWatching() })

	r := rand.New(rand.NewPCG(1, 2))
	// What the start of each process removed, which the kill before it
	// left, read once the process has ended.
	leftTmp, leftCovered, leftNext, namedNext := 0, 0, 0, 0
	removed := func(p *process) {
		for line := range strings.Lines(p.stderr.String()) {
			switch {
			case strings.Contains(line, "removed a temporary file a crash left") && strings.Contains(line, ".snap.tmp"):
				leftTmp++
			case strings.Contains(line, "removed the files a snapshot covers"):
				leftCovered++
			case strings.Contains(line, "removed a next segment a crash left"):
				leftNext++
			case strings.Contains(line, "named the next segment a crash left"):
				namedNext++
			}
		}
	}
	for k := 0; k < kills || (k < maxKills && (leftTmp == 0 || leftCovered == 0 || leftNext == 0)); k++ {
		p := startProcess(t, bin, dir, flags...)
		f.settle(t, p)
		f.check(t, p)
		if t.Failed() {
			t.Fatalf("after %d kills", k)
		}
		// Drain the signals of the last run.
		select {
		case <-tmpSeen:
		default:
		}
		select {
		case <-snapSeen:
		default:
		}
		select {
		case <-nextSeen:
		default:
		}
		_, traded := f.run(t, p)
		// Past the twenty, only kills at what no start has removed yet.
		var wait <-chan struct{}
		switch {
		case k >= kills && leftTmp == 0, k < kills && k%4 == 1:
			wait = tmpSeen
		case k >= kills && leftCovered == 0, k < kills && k%4 == 2:
			wait = snapSeen
		case k >= kills, k%4 == 3:
			wait = nextSeen
		}
		select {
		case <-wait:
		case <-time.After(time.Duration(50+r.IntN(300)) * time.Millisecond):
		}
		p.kill(t)
		traded()
		removed(p)
	}

	// Every acknowledged command survived.
	p := startProcess(t, bin, dir, flags...)
	f.settle(t, p)
	f.check(t, p)
	f.checkEveryOrder(t, p.base)
	p.kill(t)
	removed(p)
	if leftTmp == 0 || leftCovered == 0 || leftNext == 0 {
		t.Fatalf("starts removed a snapshot's temporary file %d times, files a snapshot covers %d times and a next segment %d times, want each", leftTmp, leftCovered, leftNext)
	}
	if f.halted == 0 {
		t.Error("no start found the symbol halted")
	}
	t.Logf("%d starts found the symbol halted", f.halted)
	t.Logf("%d orders and %d trades checked; starts removed a snapshot's temporary file %d times, files a snapshot covers %d times and a next segment %d times, and named a next segment %d times", len(f.byID), len(f.tape[symbol]), leftTmp, leftCovered, leftNext, namedNext)

	// The start from the snapshot equals the replay of every record.
	if err := stopWatching(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{symbol + ".log", "ids"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = os.WriteFile(filepath.Join(twin, name), b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	snap, full := startCopy(t, dir, idle...), startCopy(t, twin)
	defer func() {
		if err := errors.Join(snap.Close(), full.Close()); err != nil {
			t.Error(err)
		}
	}()
	ctx := context.Background()
	d1, err1 := snap.Depth(ctx, symbol, 1<<20)
	d2, err2 := full.Depth(ctx, symbol, 1<<20)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(d1) != fmt.Sprint(d2) {
		t.Fatalf("the start from the snapshot has depth %v, the replay of every record %v", d1, d2)
	}
	t1, last1, err1 := snap.LastTrades(ctx, symbol, 1<<20)
	t2, last2, err2 := full.LastTrades(ctx, symbol, 1<<20)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	if last1 != last2 || !slices.Equal(t1, t2) {
		t.Fatalf("the start from the snapshot has %d trades up to %d, the replay of every record %d up to %d, or others", len(t1), last1, len(t2), last2)
	}
	for id := range f.byID {
		s1, ok1, err1 := snap.Order(ctx, book.OrderID(id))
		s2, ok2, err2 := full.Order(ctx, book.OrderID(id))
		if err := errors.Join(err1, err2); err != nil {
			t.Fatal(err)
		}
		if ok1 != ok2 || s1 != s2 {
			t.Fatalf("order %d: %+v, %v from the snapshot, %+v, %v from every record", id, s1, ok1, s2, ok2)
		}
	}
}

// startCopy starts an engine in this process on a copy of the files of dir.
func startCopy(t *testing.T, dir string, idle ...string) *engine.Engine {
	t.Helper()
	cp := t.TempDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "LOCK" {
			continue // Windows can hold it locked a while after a kill
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err == nil {
			err = os.WriteFile(filepath.Join(cp, e.Name()), b, 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	e, err := engine.New(engine.Config{Symbols: append([]string{symbol}, idle...), DataDir: cp})
	if err != nil {
		t.Fatal(err)
	}
	return e
}
