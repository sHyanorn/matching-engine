package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// copyDir copies the files of src into a new directory and returns it.
func copyDir(t *testing.T, src string) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range dirContents(t, src) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// keepSegments has the engine of cfg keep the files its snapshots cover,
// so that a test that removes the snapshots can replay the whole log.
func keepSegments(cfg *Config) { cfg.remove = func(string) error { return nil } }

// removeSnapshots removes every snapshot in dir.
func removeSnapshots(t *testing.T, dir string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.snap"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// logFiles returns dirContents of dir without its snapshots and ids file.
func logFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := dirContents(t, dir)
	maps.DeleteFunc(files, func(name, _ string) bool { return name == "ids" || strings.HasSuffix(name, ".snap") })
	return files
}

// segmentRecords returns how many whole records segment path of symbol at
// index holds.
func segmentRecords(t *testing.T, path, symbol string, index int, first uint64) uint64 {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r := bytes.NewReader(b)
	h, err := readSegHeader(r, symbol, index, first)
	if err != nil {
		t.Fatal(err)
	}
	var n uint64
	if _, torn, err := readRecords(r, h.size, int64(len(b)), func(logRecord) error { n++; return nil }); err != nil || torn {
		t.Fatalf("%s: torn %v, %v", path, torn, err)
	}
	return n
}

// TestLogRotates runs traffic on two symbols with segments of 4 KiB, keeping
// the segments snapshots cover, with interval fsyncs and with an fsync of
// every batch, whose seals take another path (D072). Each log must be split
// into segments, each
// sealed one at least 4 KiB, numbered by their first records without a gap,
// and with the snapshots removed a restart must replay them to the state
// and events of the run, leaving every segment as it was.
func TestLogRotates(t *testing.T) {
	t.Run("interval", func(t *testing.T) { testLogRotates(t, 0) })
	t.Run("every batch", func(t *testing.T) { testLogRotates(t, -1) })
}

func testLogRotates(t *testing.T, syncInterval time.Duration) {
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SegmentSize: 4096, SyncInterval: syncInterval, sealAtSize: true}
	keepSegments(&cfg)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var events [][]book.Event
	for i, s := range cfg.Symbols {
		results, _ := randomTraffic(t, e, s, uint64(i+1), 1500)
		events = append(events, stream(t, results))
	}
	live := closeAndDump(t, e, cfg.DataDir, events)
	removeSnapshots(t, cfg.DataDir)
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range cfg.Symbols {
		segs := files[i].segs
		if len(segs) < 5 || segs[0] != 1 {
			t.Fatalf("%s: segments %v, want at least 5 from record 1", s, segs)
		}
		for k, first := range segs {
			path := segPath(cfg.DataDir, s, first)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			n := segmentRecords(t, path, s, i, first)
			if k < len(segs)-1 && (info.Size() < 4096 || first+n != segs[k+1]) {
				t.Errorf("%s: segment of record %d holds %d bytes and %d records, the next starts at %d", s, first, info.Size(), n, segs[k+1])
			}
		}
	}
	before := logFiles(t, cfg.DataDir)
	if diff := differing(cfg.Symbols, live, replayScale(t, cfg)); len(diff) > 0 {
		t.Fatalf("the replay differs from the run on %v", diff)
	}
	if !maps.Equal(before, logFiles(t, cfg.DataDir)) {
		t.Fatal("the replay changed the log")
	}
}

// TestSegmentRefusals: a segment missing before the last, a torn record in
// a segment that another follows, and a segment header that disagrees with
// its name stop New, which never starts with part of a log.
func TestSegmentRefusals(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true}
	keepSegments(&cfg)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	randomTraffic(t, e, "A", 1, 300)
	mustClose(t, e)
	removeSnapshots(t, cfg.DataDir)
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	segs := files[0].segs
	if len(segs) < 4 {
		t.Fatalf("segments %v, want at least 4", segs)
	}
	seg := func(k int) string { return segPath("", "A", segs[k]) }
	for _, tc := range []struct {
		name   string
		change func(files map[string]string)
		want   string
	}{
		{"first segment missing", func(f map[string]string) { delete(f, seg(0)) }, "starts at record"},
		{"middle segment missing", func(f map[string]string) { delete(f, seg(1)) }, "starts at record"},
		{"torn record in a sealed segment", func(f map[string]string) { f[seg(1)] = f[seg(1)][:len(f[seg(1)])-3] }, "another follows"},
		{"zero tail in a sealed segment", func(f map[string]string) { f[seg(2)] += string(make([]byte, 20)) }, "another follows"},
		{"first record in the header", func(f map[string]string) {
			b := []byte(f[seg(2)])
			binary.LittleEndian.PutUint64(b[len(appendHeader(nil, "A", 0, layout16)):], segs[2]+1)
			f[seg(2)] = string(b)
		}, "gives its first record as"},
		{"version 3 header in segment 2", func(f map[string]string) {
			b := []byte(f[seg(1)])
			binary.LittleEndian.PutUint16(b[len(logMagic):], 3)
			f[seg(1)] = string(b)
		}, "a version 3 header in the segment of record"},
	} {
		contents := dirContents(t, cfg.DataDir)
		tc.change(contents)
		dir := t.TempDir()
		for name, b := range contents {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		e, err := New(Config{Symbols: cfg.Symbols, DataDir: dir, SegmentSize: 1024, sealAtSize: true})
		if err == nil {
			mustClose(t, e)
		}
		if !errors.Is(err, ErrCorruptLog) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: New err = %v, want ErrCorruptLog mentioning %q", tc.name, err, tc.want)
		}
	}
}

// TestUpgradeFromLogV2AndM10 starts on a data directory of version 2 logs
// and on one that M10 made, of version 3 logs. Each log becomes segment 1
// as it is, beside a new log of the directory's ID layout; every order
// keeps its ID and status, a retry of each named order gets its ID back, and
// the log goes on into new segments that a restart replays. A start that a
// crash interrupted after renames, as on a file system with no hard links,
// with no new log yet and its temporary file left, ends in the same
// state.
func TestUpgradeFromLogV2AndM10(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		dir    string
		layout idLayout
	}{{"logv2", layout8}, {"m10", layout16}} {
		src := filepath.Join("testdata", tc.dir)
		old := dirContents(t, src)
		id := func(counter uint64, sym int) book.OrderID { return tc.layout.orderID(counter, sym) }
		symbols := []string{"BTC-USD", "ETH-USD"}
		named := []struct {
			o     NewOrder
			id    book.OrderID
			state OrderState
		}{
			{NewOrder{Account: 1, Symbol: "BTC-USD", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 10000, Qty: 5, ClientID: "a-1"}, id(1, 0), StateOpen},
			{NewOrder{Account: 2, Symbol: "BTC-USD", Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 9990, Qty: 2, ClientID: "a-1"}, id(3, 0), StateFilled},
			{NewOrder{Account: 1, Symbol: "ETH-USD", Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 3000, Qty: 2, ClientID: "a-2"}, id(2, 1), StateOpen},
			{NewOrder{Account: 1, Symbol: "ETH-USD", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 2990, Qty: 1, ClientID: "a-3"}, id(5, 1), StateOpen},
		}
		if tc.dir == "m10" { // M10 numbered them in the order placed
			named[1].id, named[2].id = id(2, 0), id(4, 1)
		}

		// upgrade starts an engine on dir, checks it and returns the state
		// of every symbol after more orders, which seal segment 1.
		upgrade := func(dir string) scaleState {
			t.Helper()
			cfg := Config{Symbols: symbols, DataDir: dir, SegmentSize: 256, sealAtSize: true, Clock: func() int64 { return 1 }}
			keepSegments(&cfg)
			e, err := New(cfg)
			if err != nil {
				t.Fatalf("%s: %v", tc.dir, err)
			}
			for i, s := range symbols {
				marker, err1 := os.ReadFile(logPath(dir, s))
				seg, err2 := os.ReadFile(segPath(dir, s, 1))
				if err := errors.Join(err1, err2); err != nil {
					t.Error(err)
				}
				if !bytes.Equal(marker, appendHeader(nil, s, i, tc.layout)) || string(seg) != old[s+".log"] {
					t.Errorf("%s, %s: the log is not segment 1 as it was beside a version %d log", tc.dir, s, logVersion)
				}
			}
			for _, n := range named {
				r, err := e.PlaceOrder(ctx, n.o)
				if errors.Is(err, ErrOrderFinished) && n.state != StateOpen {
					err = nil
				}
				if err != nil || r.OrderID != n.id || len(r.Events) != 0 || (n.state == StateOpen && r.Status.State != StateOpen) {
					t.Errorf("%s: retry of %q by account %d = order %d %v with %d events, %v; want order %d %v", tc.dir, n.o.ClientID, n.o.Account, r.OrderID, r.Status.State, len(r.Events), err, n.id, n.state)
				}
			}
			for i := range 20 {
				o := limitOrder(symbols[i%2], book.Buy, book.Price(100+i), 1)
				o.Account = 1
				if r, err := e.PlaceOrder(ctx, o); err != nil || tc.layout.symbol(r.OrderID) != i%2 {
					t.Fatalf("%s: new order = %d, %v", tc.dir, r.OrderID, err)
				}
			}
			st := closeAndDump(t, e, dir, make([][]book.Event, len(symbols)))
			got, err := scanDir(dir, symbols)
			if err != nil {
				t.Fatal(err)
			}
			for i, s := range symbols {
				if len(got[i].segs) < 2 {
					t.Errorf("%s, %s: segments %v, want segment 1 sealed", tc.dir, s, got[i].segs)
				}
			}
			for i, d := range replayScale(t, cfg).dumps {
				if !bytes.Equal(d, st.dumps[i]) {
					t.Errorf("%s, %s: a restart differs from the run", tc.dir, symbols[i])
				}
			}
			return st
		}
		clean := upgrade(copyDir(t, src))

		dir := copyDir(t, src)
		for _, s := range symbols {
			if err := os.Rename(logPath(dir, s), segPath(dir, s, 1)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(logPath(dir, symbols[0])+".tmp", []byte("MECMD"), 0o644); err != nil {
			t.Fatal(err)
		}
		if diff := differing(symbols, clean, upgrade(dir)); len(diff) > 0 {
			t.Errorf("%s: the interrupted upgrade differs on %v", tc.dir, diff)
		}
	}
}

// TestUpgradeOrder: an upgrade links each log of version 2 or 3 to its first
// segment and fsyncs the directory before a new log takes an old log's name,
// and fsyncs the directory once they have, so that a crash at any step leaves
// each symbol its old log or a new one beside its first segment. The first
// segment is on disk before the next is made. TestCrashPoints starts from
// each of those states.
func TestUpgradeOrder(t *testing.T) {
	var st steps
	dir := copyDir(t, filepath.Join("testdata", "logv2"))
	e, err := New(Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir, trace: st.trace})
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	got, d := st.take(), filepath.Base(dir)
	want := []string{"link BTC-USD.0000000000000001.seg", "link ETH-USD.0000000000000001.seg", "syncdir " + d,
		"create BTC-USD.log", "create ETH-USD.log", "syncdir " + d}
	slices.Sort(got[3:5]) // created at once
	if !slices.Equal(got[:len(want)], want) {
		t.Fatalf("steps\n%s\nwant them to begin with\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Then each symbol, all at once, goes on in a new segment.
	for _, s := range []string{"BTC-USD", "ETH-USD"} {
		i := slices.Index(got, "fsync "+s+".0000000000000001.seg")
		j := slices.IndexFunc(got[len(want):], func(step string) bool { return strings.HasPrefix(step, "create "+s) }) + len(want)
		if i < len(want) || j < i || slices.Index(got[j:], "syncdir "+d) < 0 {
			t.Errorf("%s: steps\n%s\nwant its first segment fsynced, the next one created and the directory fsynced", s, strings.Join(got, "\n"))
		}
	}
}

// TestFailedUpgradeLeavesDirectory: a start that fails after it upgraded
// a data directory of version 2 logs puts them back, so the directory
// is as it was and an older engine reads it as before (D066), with hard
// links and on a file system with none.
func TestFailedUpgradeLeavesDirectory(t *testing.T) {
	files := dirContents(t, filepath.Join("testdata", "logv2"))
	h, err := readHeaderFile(filepath.Join("testdata", "logv2", "ETH-USD.log"), "ETH-USD", 1)
	if err != nil {
		t.Fatal(err)
	}
	b := []byte(files["ETH-USD.log"])
	b[h.size+10] ^= 0xff // in the first record, which others follow
	files["ETH-USD.log"] = string(b)
	defer func() { link = os.Link }()
	for _, links := range []bool{true, false} {
		if !links {
			link = func(string, string) error { return errInjected }
		}
		dir := writeDir(t, files)
		e, err := New(Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir})
		if err == nil {
			mustClose(t, e)
		}
		if !errors.Is(err, ErrCorruptLog) {
			t.Fatalf("hard links %v: New err = %v, want ErrCorruptLog", links, err)
		}
		if got := dirContents(t, dir); !maps.Equal(got, files) {
			t.Errorf("hard links %v: after the failed start the directory holds %v, want %v", links, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(files)))
		}
	}
}

// TestSegmentHoldsARecord: a SegmentSize that cannot hold a segment header
// and one record is refused. A segment that holds only its header is not
// sealed even where it reaches the size, as the next segment would take its
// name: with an fsync of every batch, a batch with no record between two
// orders seals nothing, so no snapshot is refused, and leaves both orders to
// a restart.
func TestSegmentHoldsARecord(t *testing.T) {
	header := int64(len(appendSegHeader(nil, "A", 0, layout16, 1)))
	for _, size := range []int64{8, header + recordSize - 1} {
		if e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: size}); err == nil {
			mustClose(t, e)
			t.Errorf("New with SegmentSize %d started, want it refused", size)
		} else if !strings.Contains(err.Error(), "SegmentSize") {
			t.Errorf("New with SegmentSize %d: %v, want a refusal naming SegmentSize", size, err)
		}
	}

	ctx := context.Background()
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: -1, SegmentSize: header + recordSize}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.markets[0].log.segSize = header // reached by a segment's header alone
	var ids []book.OrderID
	for i, price := range []book.Price{100, 99} {
		if i == 1 {
			if _, err := e.Depth(ctx, "A", 10); err != nil { // a batch with no record
				t.Fatal(err)
			}
			waitSnapshots(t, e)
			if err := e.SnapshotErr("A"); err != nil {
				t.Errorf("after a batch with no record: SnapshotErr %v, want no seal and no snapshot refused", err)
			}
		}
		o := limitOrder("A", book.Buy, price, 5)
		o.Account = 1
		r, err := e.PlaceOrder(ctx, o)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.OrderID)
		waitSnapshots(t, e)
	}
	mustClose(t, e)
	e, err = New(cfg)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	defer mustClose(t, e)
	for _, id := range ids {
		if st, found, err := e.Order(ctx, id); err != nil || !found || st.State != StateOpen {
			t.Errorf("after the restart order %d: found %v, %+v, %v; want it resting", id, found, st, err)
		}
	}
}

// TestTurnFailureNamesItsStep: a log stopped by a turn names the step that
// failed. Here <symbol>.next is a directory, so the turn fails to create the
// next segment.
func TestTurnFailureNamesItsStep(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }() // the log's failure
	if err := os.Mkdir(nextPath(cfg.DataDir, "A"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := newTraffic("A", 0, layout16, 2)
	for start := time.Now(); e.LogErr("A") == nil; {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the log did not fail in 10s")
		}
		if _, err := g.send(e, 1); err != nil && !errors.Is(err, ErrLogFailed) {
			t.Fatal(err)
		}
	}
	if err := e.LogErr("A"); !strings.Contains(err.Error(), ": create the next segment: ") {
		t.Errorf("LogErr %v, want it to name the creation of the next segment", err)
	}
}

// failedSyncs is a segment whose fsyncs fail once fail is set, and which
// counts its closes.
type failedSyncs struct {
	*os.File
	fail   atomic.Bool
	closes atomic.Int32
}

func (f *failedSyncs) Sync() error {
	if f.fail.Load() {
		return errInjected
	}
	return f.File.Sync()
}

func (f *failedSyncs) Close() error {
	f.closes.Add(1)
	return f.File.Close()
}

// TestFailedSealClosesSegment: a seal whose fsync of the sealed segment
// fails stops the log, naming the seal, and closes that segment.
func TestFailedSealClosesSegment(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, SyncInterval: time.Hour, sealAtSize: true}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = e.Close() }() // the log's failure
	m := e.markets[0]
	f := &failedSyncs{File: m.log.file.(*os.File)}
	m.log.file, m.log.hfile = f, f
	g := newTraffic("A", 0, layout16, 6)
	// Half a segment, and the next one ready: the fsyncs before the seal
	// are done.
	for {
		info, err := os.Stat(segPath(cfg.DataDir, "A", 1))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() >= cfg.SegmentSize/2 {
			break
		}
		if _, err := g.send(e, 1); err != nil {
			t.Fatal(err)
		}
	}
	for start := time.Now(); m.log.next.Load() != nextReady; time.Sleep(time.Millisecond) {
		if time.Since(start) > time.Minute {
			t.Fatal("the next segment was not ready a minute after the segment was half full")
		}
	}
	f.fail.Store(true)
	for start := time.Now(); e.LogErr("A") == nil; {
		if time.Since(start) > time.Minute {
			t.Fatal("the log did not fail in a minute")
		}
		if _, err := g.send(e, 1); err != nil && !errors.Is(err, ErrLogFailed) {
			t.Fatal(err)
		}
	}
	if err := e.LogErr("A"); !strings.Contains(err.Error(), ": seal: ") {
		t.Errorf("LogErr %v, want it to name the seal", err)
	}
	if n := f.closes.Load(); n != 1 {
		t.Errorf("the sealed segment was closed %d times, want once", n)
	}
}

// heldSyncs is a segment whose fsyncs wait, while hold is set, until
// release is closed. With failOnce the first to end fails and those after it
// succeed, as Linux has them do.
type heldSyncs struct {
	*os.File
	hold     atomic.Bool
	waiting  atomic.Bool
	release  chan struct{}
	failOnce atomic.Bool
}

func (h *heldSyncs) Sync() error {
	if h.hold.Load() {
		h.waiting.Store(true)
		<-h.release
		if h.failOnce.Swap(false) {
			return errInjected
		}
	}
	return h.File.Sync()
}

// TestFailedSyncKeepsNextSegment: an fsync of a full segment takes long and
// then fails. Meanwhile the symbol seals that segment and fills more than
// half of the next one, which is still named <symbol>.next. No later step may
// empty that file, nor give it its name, as records may be missing on disk
// before it: a restart finds every order answered (D120). The fsync that
// fails is that of the seal, or one before the seal.
func TestFailedSyncKeepsNextSegment(t *testing.T) {
	for name, interval := range map[string]time.Duration{"of the seal": time.Hour, "before the seal": time.Millisecond} {
		t.Run(name, func(t *testing.T) { failedSyncKeepsNext(t, interval) })
	}
}

func failedSyncKeepsNext(t *testing.T, interval time.Duration) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, SyncInterval: interval}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	l := e.markets[0].log
	h := &heldSyncs{File: l.file.(*os.File), release: make(chan struct{})}
	h.failOnce.Store(true)
	l.file, l.hfile = h, h
	place := func(n int) {
		t.Helper()
		for range n {
			if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, 100, 1)); err != nil {
				t.Fatal(err)
			}
		}
	}
	full := int(cfg.SegmentSize/recordSize) + 1
	place(full * 3 / 4)
	waitFor(t, "the next segment", func() bool { return l.next.Load() == nextReady })
	h.hold.Store(true)
	if interval < time.Hour {
		place(1)
		waitFor(t, "an fsync before the seal", h.waiting.Load)
	}
	place(full)
	close(h.release)
	if interval < time.Hour {
		waitFor(t, "the failed fsync to be taken up", func() bool { return e.LogErr("A") != nil })
	}
	live, err := e.Depth(context.Background(), "A", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); !errors.Is(err, errInjected) {
		t.Fatalf("Close = %v, want the failed fsync", err)
	}
	if _, err := os.Stat(nextPath(cfg.DataDir, "A")); err != nil {
		t.Errorf("the segment after the failed fsync did not keep its name: %v", err)
	}
	sameDepth(t, cfg, live)
}

// TestSealDuringATurn: a segment is sealed, and the next one written to, while
// a turn of the log is between its reads. The records in the next one do not
// count as on disk before that has been fsynced (D110).
func TestSealDuringATurn(t *testing.T) {
	e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, SyncInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	l := e.markets[0].log
	place := func() {
		if _, err := e.PlaceOrder(context.Background(), limitOrder("A", book.Buy, 100, 1)); err != nil {
			t.Error(err)
		}
	}
	for range 15 {
		place()
	}
	waitFor(t, "the next segment", func() bool { return l.next.Load() == nextReady })
	next := &heldSyncs{File: l.nextFile.(*os.File), release: make(chan struct{})}
	next.hold.Store(true)
	var sealed uint64 // records up to the seal
	l.turning.Lock()  // the turn that created it is done
	l.nextFile = next
	l.inTurn = func() {
		l.inTurn = nil // the turn holds the lock
		for l.pending.Load() == nil {
			place()
		}
		sealed = l.pending.Load().nextFirst - 1
		for range 3 {
			place()
		}
	}
	l.turning.Unlock()
	turned := make(chan struct{})
	go func() {
		l.turn()
		close(turned)
	}()
	waitFor(t, "the fsync of the next segment", next.waiting.Load)
	if l.synced.has(sealed + 1) {
		t.Errorf("a record of the next segment counts as on disk before its fsync")
	}
	close(next.release)
	<-turned
	mustClose(t, e)
	if !l.synced.has(sealed + 3) {
		t.Error("closed with records that do not count as on disk")
	}
}

// TestSealWaitsForNoFsync: with interval fsyncs a symbol's goroutine waits
// for no fsync at a seal. While every fsync of the full segment waits, it
// seals the segment into the next one, which was created ahead, and
// answers every order; the seal after that waits for the fsyncs, and
// the log replays to the same book (D072).
func TestSealWaitsForNoFsync(t *testing.T) {
	var seals atomic.Int64
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SegmentSize: 1024, onSeal: func(string, time.Duration) { seals.Add(1) }}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := e.markets[0]
	h := &heldSyncs{File: m.log.file.(*os.File), release: make(chan struct{})}
	m.log.file, m.log.hfile = h, h
	var once sync.Once
	release := func() { once.Do(func() { close(h.release) }) }
	defer func() {
		release()
		mustClose(t, e)
	}()
	g := newTraffic("A", 0, layout16, 11)
	// Half a segment, after which the next one is created.
	for {
		info, err := os.Stat(segPath(cfg.DataDir, "A", 1))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() >= cfg.SegmentSize/2 {
			break
		}
		if _, err := g.send(e, 1); err != nil {
			t.Fatal(err)
		}
	}
	for start := time.Now(); m.log.next.Load() != nextReady; time.Sleep(time.Millisecond) {
		if err := m.log.err(); err != nil {
			t.Fatalf("before the next segment was ready: %v", err)
		}
		if time.Since(start) > time.Minute {
			t.Fatal("the next segment was not ready a minute after the segment was half full")
		}
	}

	h.hold.Store(true)
	sent := make(chan error, 1)
	go func() {
		_, err := g.send(e, int(3*cfg.SegmentSize/recordSize))
		sent <- err
	}()
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("orders not answered in 10s while the segment's fsyncs waited: a seal waited for them")
	}
	if n := seals.Load(); n != 1 {
		t.Fatalf("%d seals while the fsyncs waited, want 1", n)
	}
	release()
	for seals.Load() < 2 {
		if _, err := g.send(e, 1); err != nil {
			t.Fatal(err)
		}
	}
	want, err := e.Depth(context.Background(), "A", 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	sameDepth(t, cfg, want)
}
