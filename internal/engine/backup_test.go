package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
)

// TestBackupUnderLoad takes backups one after the other of an engine whose
// symbols seal a segment of 1 KiB and take a snapshot all the time, and that
// its operator halts and resumes. A start from each must hold every command
// answered before the backup began, and each symbol's state must be exactly
// the one that its first records, as many as the backup holds, lead to, the
// halt and the accounts of the trades among it (D082, D093).
func TestBackupUnderLoad(t *testing.T) {
	const backups = 60
	twin := t.TempDir()
	symbols := []string{"A", "B", "C"}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true, History: 100, Trades: 100}
	keepIn(&cfg, twin)
	var snapshots atomic.Int64
	cfg.onSnapshot = func(string, uint64, error) { snapshots.Add(1) }
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	answered := make([]atomic.Uint64, len(symbols)) // the Seq of the last event an answer told of
	for i, s := range symbols {
		g := newTraffic(s, i, layout16, uint64(i))
		wg.Go(func() {
			for n := 1; !stop.Load(); n++ {
				if halt := n%100 == 0; halt || n%100 == 20 {
					if err := e.Halt(t.Context(), s, halt); err != nil {
						t.Error(err)
						return
					}
				}
				res, err := g.send(e, 1)
				if err != nil && !errors.Is(err, ErrHalted) {
					t.Error(err)
					return
				}
				for _, r := range res {
					answered[i].Store(r.Events[len(r.Events)-1].Seq)
				}
			}
		})
	}
	defer wg.Wait()
	defer stop.Store(true)

	type state struct {
		records uint64
		dump    []byte
	}
	copied := make([][]state, len(symbols))
	halted := 0
	parent := t.TempDir()
	for k := range backups {
		var before []uint64
		for i := range answered {
			before = append(before, answered[i].Load())
		}
		to := filepath.Join(parent, fmt.Sprint(k))
		info, err := Backup(cfg.DataDir, to)
		if err != nil {
			t.Fatalf("backup %d: %v", k, err)
		}
		c, err := New(Config{Symbols: symbols, DataDir: to, History: 100, Trades: 100})
		if err != nil {
			t.Fatalf("start from backup %d: %v", k, err)
		}
		mustClose(t, c)
		open := 0
		for i, m := range c.markets {
			if seq := m.book.LastSeq(); seq < before[i] {
				t.Fatalf("backup %d ends at Seq %d of %s; Seq %d was answered before it began", k, seq, m.symbol, before[i])
			}
			copied[i] = append(copied[i], state{m.log.records, dumpMarket(m)})
			open += len(m.orders.open)
			if m.halted.Load() {
				halted++
			}
		}
		if info.Symbols != len(symbols) || info.OpenOrders != open {
			t.Fatalf("backup %d says %+v; the start from it has %d symbols and %d open orders", k, info, len(symbols), open)
		}
		if err := os.RemoveAll(to); err != nil {
			t.Fatal(err)
		}
	}
	stop.Store(true)
	wg.Wait()
	waitSnapshots(t, e)
	mustClose(t, e)
	if n := snapshots.Load(); n < backups {
		t.Errorf("%d snapshots during %d backups, want more", n, backups)
	}
	if halted == 0 || halted == backups*len(symbols) {
		t.Errorf("%d of %d copied symbols are halted, want some of them", halted, backups*len(symbols))
	}
	if left := dirContents(t, parent); len(left) > 0 {
		t.Errorf("left beside the backups: %v", slices.Sorted(maps.Keys(left)))
	}

	// The states that the whole logs go through.
	whole := wholeLog(t, cfg.DataDir, twin)
	files, err := scanDir(whole, symbols)
	if err != nil {
		t.Fatal(err)
	}
	limits := cfg
	if err := limits.normalize(); err != nil {
		t.Fatal(err)
	}
	for i, s := range symbols {
		m := newMarket(s, i, layout16, limits, newClientIDs(0))
		var n uint64
		check := func() {
			for len(copied[i]) > 0 && copied[i][0].records == n {
				if !bytes.Equal(copied[i][0].dump, dumpMarket(m)) {
					t.Errorf("%s: a backup of %d records has another state than their replay", s, n)
				}
				copied[i] = copied[i][1:]
			}
		}
		check()
		for _, first := range files[i].segs {
			if err := eachRecord(segPath(whole, s, first), s, i, first, func(rec logRecord) error {
				defer check()
				n++
				return m.replay(rec, nil)
			}); err != nil {
				t.Fatal(err)
			}
		}
		if len(copied[i]) > 0 {
			t.Errorf("%s: a backup holds %d records, the log %d", s, copied[i][0].records, n)
		}
	}
}

// eachRecord hands every record of the segment at path to fn.
func eachRecord(path, symbol string, index int, first uint64, fn func(logRecord) error) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	r := bytes.NewReader(b)
	h, err := readSegHeader(r, symbol, index, first)
	if err != nil {
		return err
	}
	_, _, err = readRecords(r, h.size, int64(len(b)), fn)
	return err
}

// TestBackupOfALargeDirectory backs up more symbols than a backup holds open
// at once, and compares the files. Only the ID reservation is another (D153).
func TestBackupOfALargeDirectory(t *testing.T) {
	var symbols []string
	for i := range 2*backupBatch + 1 {
		symbols = append(symbols, fmt.Sprintf("S%03d", i))
	}
	dir, _ := makeDataDir(t, symbols...)
	to := filepath.Join(t.TempDir(), "copy")
	info, err := Backup(dir, to)
	if err != nil {
		t.Fatal(err)
	}
	n := len(symbols)
	if want := (BackupInfo{Symbols: n, OpenOrders: n, Commands: uint64(n)}); info != want {
		t.Errorf("info %+v, want %+v", info, want)
	}
	var reserved [2]uint64
	var files [2]map[string]string
	for i, d := range []string{dir, to} {
		if reserved[i], err = (idStore{path: filepath.Join(d, "ids")}).load(); err != nil {
			t.Fatal(err)
		}
		files[i] = dirContents(t, d)
		delete(files[i], "ids")
	}
	if !maps.Equal(files[0], files[1]) {
		t.Error("the backup differs from the directory")
	}
	if want := [2]uint64{idBlock, idBlock + backupIDs}; reserved != want {
		t.Errorf("reserved order IDs %d, want %d", reserved, want)
	}
}

// TestRestoredBackupRepeatsNoID: an engine goes on after a backup of it, and
// after a restart, past more than one block of order IDs. The first ID of a
// start from the backup is above all that were given out until then. So it is
// with a backup of that engine too, and with the symbol in 8 bits (D153).
func TestRestoredBackupRepeatsNoID(t *testing.T) {
	ctx := context.Background()
	for layout, dir := range map[idLayout]string{layout16: t.TempDir(), layout8: logV2Dir(t)} {
		var last book.OrderID // the highest given out
		for restores := range 3 {
			backup := filepath.Join(t.TempDir(), "copy")
			for restarts := range 2 {
				e, err := New(Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: dir})
				if err != nil {
					t.Fatal(err)
				}
				place := func() book.OrderID {
					res, err := e.PlaceOrder(ctx, limitOrder("ETH-USD", book.Buy, 100, 1))
					if err != nil {
						t.Fatal(err)
					}
					return res.OrderID
				}
				if id := place(); id <= last {
					t.Errorf("symbol in %d bits, %d restores, then %d restarts: the first ID is %d, and up to %d were given out before", layout, restores, restarts, id, last)
				}
				if restarts == 0 {
					if _, err := Backup(dir, backup); err != nil {
						t.Fatal(err)
					}
				}
				for range idBlock { // invalid orders take IDs without being logged
					if _, err := e.PlaceOrder(ctx, limitOrder("ETH-USD", book.Buy, 100, 0)); err == nil {
						t.Fatal("an order of qty 0 was accepted")
					}
				}
				last = max(last, place())
				mustClose(t, e)
			}
			dir = backup
		}
	}
}

// TestBackupDuringUpgrade takes backups while an engine starts for the first
// time on a data directory of v0.2.1, until it serves. A start from each has
// what v0.2.1 said.
func TestBackupDuringUpgrade(t *testing.T) {
	for range 10 {
		dir, said := v021Dir(t)
		serves := make(chan *Engine)
		go func() {
			e, err := New(Config{Symbols: v021Symbols, DataDir: dir})
			if err != nil {
				t.Error(err)
			}
			serves <- e
		}()
		var e *Engine
		for n := 0; e == nil && !t.Failed(); n++ {
			select {
			case e = <-serves: // and one more backup
			default:
			}
			checkBackupV021(t, fmt.Sprintf("backup %d", n), dir, said)
		}
		if e == nil {
			e = <-serves
		}
		if e != nil {
			mustClose(t, e)
		}
	}
}

// checkBackupV021 backs up dir, in which v0.2.1 worked, and checks that a
// start from the copy has what v0.2.1 said.
func checkBackupV021(t *testing.T, label, dir string, said v021) {
	t.Helper()
	to := filepath.Join(t.TempDir(), "copy")
	if _, err := Backup(dir, to); err != nil {
		t.Errorf("%s: %v", label, err)
		return
	}
	e, err := New(Config{Symbols: v021Symbols, DataDir: to})
	if err != nil {
		t.Errorf("%s: a start from it: %v", label, err)
		return
	}
	checkV021(t, label, e, said)
	mustClose(t, e)
}

// TestBackupRefusals: a backup that cannot be made says why, leaves the data
// directory as it was and nothing of its own.
func TestBackupRefusals(t *testing.T) {
	good, _ := makeDataDir(t, "A", "B")
	damaged := maps.Clone(dirContents(t, good))
	b := []byte(damaged[segPath("", "B", 1)])
	b[len(b)-20] ^= 1
	damaged[segPath("", "B", 1)] = string(b) + string(b[len(b)-recordSize-1:])
	noA := maps.Clone(dirContents(t, good))
	delete(noA, "A.log")
	delete(noA, segPath("", "A", 1))
	noSeg := maps.Clone(dirContents(t, good))
	delete(noSeg, segPath("", "B", 1))
	badIDs := maps.Clone(dirContents(t, good))
	badIDs["ids"] = "damaged"
	cutShort := filepath.Join(t.TempDir(), "copy")
	if err := os.Mkdir(cutShort+".partial", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		dir  string
		to   string
		want string
	}{
		{"an existing target", good, t.TempDir(), "exists"},
		{"a backup cut short", good, cutShort, "copy.partial exists: a backup was cut short there"},
		{"no data directory", filepath.Join(t.TempDir(), "none"), "", "none"},
		{"an empty directory", t.TempDir(), "", "holds no symbol's log"},
		{"a directory of v0.1.0", logV2Dir(t), "", "is of version 2"},
		{"no first symbol", writeDir(t, noA), "", "no log of the symbol at index 0"},
		{"a damaged record", writeDir(t, damaged), "", "no start is possible from the copy"},
		{"no segment", writeDir(t, noSeg), "", "no segment"},
		{"a damaged ids file", writeDir(t, badIDs), "", "ids is 7 bytes, want 12"},
	} {
		parent := t.TempDir()
		to := tc.to
		if to == "" {
			to = filepath.Join(parent, "copy")
		}
		var before map[string]string
		if _, err := os.Stat(tc.dir); err == nil {
			before = dirContents(t, tc.dir)
		}
		if _, err := Backup(tc.dir, to); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Backup err = %v, want it to mention %q", tc.name, err, tc.want)
		}
		if left := dirContents(t, parent); len(left) > 0 {
			t.Errorf("%s: left %v", tc.name, slices.Sorted(maps.Keys(left)))
		}
		if before != nil && !maps.Equal(before, dirContents(t, tc.dir)) {
			t.Errorf("%s: the data directory changed", tc.name)
		}
	}
	// A file listed and gone is an error, once a second list still has it.
	root, err := os.OpenRoot(good)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }() // only read from
	if _, err := openSymbol(root, "A", symbolFiles{segs: []uint64{1, 9}}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a segment that is gone: %v, want ErrNotExist", err)
	}
}

// TestBackupChecksSpace: a backup that does not fit with room to spare is
// refused before it copies anything. Where the free space is not known it is
// made.
func TestBackupChecksSpace(t *testing.T) {
	dir, _ := makeDataDir(t, "A", "B")
	var size uint64
	for name, content := range dirContents(t, dir) {
		if name != "ids" {
			size += uint64(len(content))
		}
	}
	for _, tc := range []struct {
		name  string
		free  uint64
		known bool
		ok    bool
	}{
		{"enough", spaceFor(size), true, true},
		{"a byte short", spaceFor(size) - 1, true, false},
		{"not known", 0, false, true},
	} {
		parent := t.TempDir()
		_, err := backup(dir, filepath.Join(parent, "copy"), func(part string) (uint64, bool) {
			if left := dirContents(t, part); len(left) > 0 {
				t.Errorf("%s: %d files were copied before the check", tc.name, len(left))
			}
			return tc.free, tc.known
		})
		if tc.ok {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "has 67.1 MB free, and a copy of 0.0 MB needs 67.1 MB") {
			t.Errorf("%s: Backup err = %v, want both sizes", tc.name, err)
		}
		if left := dirContents(t, parent); len(left) > 0 {
			t.Errorf("%s: left %v", tc.name, slices.Sorted(maps.Keys(left)))
		}
	}
	if got := spaceFor(1 << 30); got != 2<<30 {
		t.Errorf("a copy of 1 GiB needs %d bytes, want 2 GiB", got)
	}
	free, ok := freeSpace(dir)
	if known := slices.Contains([]string{"darwin", "linux", "windows"}, runtime.GOOS); ok != known || known && free == 0 {
		t.Errorf("freeSpace = %d, %t on %s", free, ok, runtime.GOOS)
	}
}

// TestFileOnItsWayOut: the engine removes a file while a backup looks for it.
// To the backup it is there or it does not exist, on every system.
func TestFileOnItsWayOut(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	says, longest := map[string]int{}, time.Duration(0)
	for i := range 3000 {
		name := fmt.Sprint(i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		removed := make(chan error, 1)
		go func() { removed <- os.Remove(filepath.Join(dir, name)) }()
		var refused time.Time
		for begun := time.Now(); time.Since(begun) < time.Second; {
			var err error
			if i%2 == 0 {
				_, err = root.Stat(name)
			} else if f, oerr := root.Open(name); oerr != nil {
				err = oerr
			} else {
				_ = f.Close()
			}
			if errors.Is(err, fs.ErrNotExist) {
				if !refused.IsZero() {
					longest = max(longest, time.Since(refused))
				}
				break
			}
			if err != nil {
				says[fmt.Sprintf("%T %v, permission %v", errors.Unwrap(err), errors.Unwrap(err), errors.Is(err, fs.ErrPermission))]++
				if refused.IsZero() {
					refused = time.Now()
				}
			}
		}
		if err := <-removed; err != nil {
			says["the engine: "+errors.Unwrap(err).Error()]++
		}
	}
	if len(says) > 0 {
		t.Errorf("a file that is being removed: %v, for %v at most", says, longest)
	}
}
