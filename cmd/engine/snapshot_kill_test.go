package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// snapWorker is one client of TestKillDuringSnapshot, kept across the
// engine's restarts. It sends one request at a time on its own price
// level: new orders, each named by a client_id of its own, and cancels of
// its open orders.
type snapWorker struct {
	side   string
	price  int64
	name   string
	sent   int                    // new orders sent
	want   map[uint64]orderStatus // the last acknowledged status of each order
	open   []uint64
	failed string // the first reply that was neither 200 nor a transport error

	// The request in flight when the engine was killed, if any: the new
	// order named pendingName, or the cancel of pendingCancel.
	pendingName   string
	pendingQty    int64
	pendingCancel uint64
}

func (w *snapWorker) order(name string, qty int64) string {
	return orderJSON(w.side, w.price, qty, name)
}

// settle learns what the request in flight at the kill did: the order is
// sent again under its name, which answers with the order if it was placed
// and places it if not, and the cancelled order is looked up.
func (w *snapWorker) settle(t *testing.T, c *http.Client, base string) {
	t.Helper()
	if w.pendingName != "" {
		r := place(t, c, base, w.order(w.pendingName, w.pendingQty))
		w.want[r.Order.OrderID] = r.Order
		w.open = append(w.open, r.Order.OrderID)
	}
	if id := w.pendingCancel; id != 0 {
		var got orderStatus
		decode(t, getOrder(t, c, base, id), &got)
		if got.Status == "canceled" {
			w.want[id] = got
			w.open = w.open[1:]
		}
	}
	w.pendingName, w.pendingCancel = "", 0
}

// run sends requests until one gets no reply.
func (w *snapWorker) run(c *http.Client, base string) {
	for i := 0; ; i++ {
		if i%4 == 3 && len(w.open) > 0 {
			id := w.open[0]
			o := deleteOrder(c, base, id)
			if o.err != nil {
				w.pendingCancel = id
				return
			}
			var r orderReply
			if o.status != http.StatusOK || json.Unmarshal(o.body, &r) != nil {
				w.failed = fmt.Sprintf("DELETE %d: %d %s", id, o.status, o.body)
				return
			}
			w.want[id] = r.Order
			w.open = w.open[1:]
			continue
		}
		w.sent++
		name, qty := fmt.Sprintf("%s-%d", w.name, w.sent), int64(1+w.sent%7)
		o := post(c, base, w.order(name, qty))
		if o.err != nil {
			w.pendingName, w.pendingQty = name, qty
			return
		}
		var r orderReply
		if o.status != http.StatusOK || json.Unmarshal(o.body, &r) != nil {
			w.failed = fmt.Sprintf("POST: %d %s", o.status, o.body)
			return
		}
		w.want[r.Order.OrderID] = r.Order
		w.open = append(w.open, r.Order.OrderID)
	}
}

// linkSegments hard-links every segment that appears in dir into twin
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

// TestKillDuringSnapshot kills the engine twenty times under load, with
// segments of 16 KiB so that it seals segments and takes snapshots all the
// time: at random moments, once a snapshot's temporary file appears, once a
// new snapshot appears and while a next segment created ahead is there.
// Every acknowledged command must survive every kill. The startup logs must
// show a kill that left a snapshot's temporary file, one that left files a
// snapshot covers and one that left a next segment, which the start
// removes; up to 100 kills are made for them. At the end a start from the
// data directory must equal a start that replays every record the engine
// wrote, kept in hard links.
func TestKillDuringSnapshot(t *testing.T) {
	const (
		workers  = 8
		kills    = 20
		maxKills = 100
	)
	bin := buildEngine(t)
	dir, twin := t.TempDir(), t.TempDir()
	flags := []string{"-segment-size", "16384"}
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

	ws := make([]*snapWorker, workers)
	for i := range ws {
		ws[i] = &snapWorker{side: "buy", price: 1000 + int64(i), name: fmt.Sprintf("k%d", i), want: map[uint64]orderStatus{}}
		if i%2 == 1 {
			ws[i].side, ws[i].price = "sell", 9000+int64(i)
		}
	}
	client := newClient(t, true)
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
		for _, w := range ws {
			w.settle(t, client, p.base)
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
		var wg sync.WaitGroup
		for _, w := range ws {
			wg.Go(func() { w.run(newClient(t, true), p.base) })
		}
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
		waitGroup(t, &wg, "workers")
		for _, w := range ws {
			if w.failed != "" {
				t.Fatalf("worker %s: %s", w.name, w.failed)
			}
		}
		removed(p)
	}

	// Every acknowledged command survived.
	p := startProcess(t, bin, dir, flags...)
	orders := 0
	for _, w := range ws {
		w.settle(t, client, p.base)
		for id, want := range w.want {
			var got orderStatus
			decode(t, getOrder(t, client, p.base, id), &got)
			if got != want {
				t.Fatalf("order after the kills\n got %+v\nwant %+v", got, want)
			}
		}
		orders += len(w.want)
	}
	p.kill(t)
	removed(p)
	if leftTmp == 0 || leftCovered == 0 || leftNext == 0 {
		t.Fatalf("starts removed a snapshot's temporary file %d times, files a snapshot covers %d times and a next segment %d times, want each", leftTmp, leftCovered, leftNext)
	}
	t.Logf("%d orders checked; starts removed a snapshot's temporary file %d times, files a snapshot covers %d times and a next segment %d times, and named a next segment %d times", orders, leftTmp, leftCovered, leftNext, namedNext)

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
	snap, full := startCopy(t, dir), startCopy(t, twin)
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
	var maxID uint64
	for _, w := range ws {
		for id := range w.want {
			maxID = max(maxID, id)
		}
	}
	for c := uint64(1); c <= maxID>>16; c++ {
		id := book.OrderID(c << 16)
		s1, ok1, err1 := snap.Order(ctx, id)
		s2, ok2, err2 := full.Order(ctx, id)
		if err := errors.Join(err1, err2); err != nil {
			t.Fatal(err)
		}
		if ok1 != ok2 || s1 != s2 {
			t.Fatalf("order %d: %+v, %v from the snapshot, %+v, %v from every record", id, s1, ok1, s2, ok2)
		}
	}
}

// startCopy starts an engine in this process on a copy of the files of dir.
func startCopy(t *testing.T, dir string) *engine.Engine {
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
	e, err := engine.New(engine.Config{Symbols: []string{symbol}, DataDir: cp})
	if err != nil {
		t.Fatal(err)
	}
	return e
}
