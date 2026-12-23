package engine

import (
	"crypto/sha256"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/sHyanorn/matching-engine/internal/flow"
)

// The restart measurement of D075. bench-results/restart/run.sh writes each
// set with TestWriteRestartSet, checks it with TestRestartMatchesReplay and
// times BenchmarkRestart on it, each in a process of its own.

var (
	restartDir     = flag.String("restart-dir", "", "the set TestWriteRestartSet writes and TestRestartMatchesReplay checks, or the data directory BenchmarkRestart starts on")
	restartSymbols = flag.Int("restart-symbols", 1, "symbols in the set")
	restartK       = flag.Int("restart-k", 1, "segments the snapshot of the set covers")
	restartRecs    = flag.Int("restart-records", 0, "records in each symbol's segments the snapshot covers, in place of those of D075")
	restartLast    = flag.Int("restart-tail", 0, "with -restart-records, records in each symbol's last segment")
	restartFlow    = flag.String("restart-flow", "capped", "flow of the set: capped, uncapped, or named (capped with a client_id on every order)")
)

// A set divides these among its symbols.
const (
	restartSegment = 1 << 20 // records in a segment
	restartTail    = 1 << 17 // records after the snapshot
	restartResting = 200_000 // the cap of the capped flow
)

func restartSymbolNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("S%05d", i)
	}
	return names
}

// restartBook is what flow.Capped reads of a market.
type restartBook struct{ m *market }

func (b restartBook) Resting() int { return len(b.m.orders.open) }

func (b restartBook) Rests(order int) bool {
	_, ok := b.m.book.Order(b.m.layout.orderID(uint64(order), b.m.index))
	return ok
}

// restartRecords returns the records of m's flow, in which the order
// numbered n has the counter n. Symbol i draws its flow from seed i+1 with
// sd 5; capped flows hold at most restartResting/symbols orders resting,
// and the named flow gives every order of symbol i account i+1 and the
// client_id c<n>.
func restartRecords(m *market, name string, symbols int) (func(ts int64) logRecord, error) {
	var g interface{ Next() flow.Op }
	seed := uint64(m.index) + 1
	switch name {
	case "capped", "named":
		g = flow.NewCapped(seed, 5, restartResting/symbols, restartBook{m})
	case "uncapped":
		g = flow.New(seed, 5)
	default:
		return nil, fmt.Errorf("unknown flow %q", name)
	}
	return func(ts int64) logRecord {
		op := g.Next()
		c := flowCommand(op, ts)
		c.OrderID = m.layout.orderID(uint64(op.Order), m.index)
		rec := logRecord{cmd: c}
		if name == "named" {
			rec.account = Account(1 + m.index) // so that no two symbols share a name
			if !op.Cancel {
				rec.cmd.Owner, rec.cmd.AllowSelfTrade = uint32(rec.account), true
				rec.clientID = "c" + strconv.Itoa(op.Order)
			}
		}
		return rec
	}, nil
}

// TestWriteRestartSet writes a set of D075 to -restart-dir. With S symbols,
// each symbol's log has k segments of 2^20/S records and a last one of
// 2^17/S, or those of -restart-records and -restart-tail. full holds every
// segment; snap holds the snapshot of the first k and the last. The records
// are those the engine logs for the flow, and the snapshot is the one the
// snapshotter takes of them.
func TestWriteRestartSet(t *testing.T) {
	if *restartDir == "" {
		t.Skip("no -restart-dir")
	}
	n, k := *restartSymbols, uint64(*restartK)
	seg, tail := uint64(restartSegment/n), uint64(restartTail/n)
	if *restartRecs > 0 {
		seg, tail = uint64(*restartRecs), uint64(*restartLast)
	}
	full, snap := filepath.Join(*restartDir, "full"), filepath.Join(*restartDir, "snap")
	for _, d := range []string{full, snap} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Symbols: restartSymbolNames(n), DataDir: full}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	write := func(path string, b []byte) {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	names := newClientIDs(int64(cfg.ClientIDRetention))
	covered := k * seg
	var resting, snapBytes, logBytes int
	for i, s := range cfg.Symbols {
		m := newMarket(s, i, layout16, cfg, names)
		next, err := restartRecords(m, *restartFlow, n)
		if err != nil {
			t.Fatal(err)
		}
		var data []byte
		first := uint64(1)
		for r := uint64(1); r <= covered+tail; r++ {
			if len(data) == 0 {
				first, data = r, appendSegHeader(data, s, i, layout16, r)
			}
			rec := next(int64(r))
			if err := m.replay(rec, nil); err != nil {
				t.Fatal(err)
			}
			data = appendRecord(data, rec)
			if r == covered {
				b, err := m.appendSnapshot(nil, covered)
				if err != nil {
					t.Fatal(err)
				}
				write(snapPath(snap, s, covered), b)
				snapBytes += len(b)
			}
			if r <= covered && r%seg == 0 || r == covered+tail {
				write(segPath(full, s, first), data)
				if r > covered {
					write(segPath(snap, s, first), data)
				}
				logBytes += len(data)
				data = data[:0]
			}
		}
		resting += len(m.orders.open)
	}
	t.Logf("set: %d symbols, flow %s, %d segments of %d records and %d after them, %d resting orders, %d client_id names, %d bytes of log, %d of snapshots",
		n, *restartFlow, k, seg, tail, resting, len(names.names), logBytes, snapBytes)
}

// TestRestartMatchesReplay starts an engine on the snapshots of the set
// in -restart-dir and one on its whole log. Every symbol must have the same
// state, client_id names and order counter in both (D075).
func TestRestartMatchesReplay(t *testing.T) {
	if *restartDir == "" {
		t.Skip("no -restart-dir")
	}
	n := *restartSymbols
	snap := restartDigests(t, filepath.Join(*restartDir, "snap"), n)
	full := restartDigests(t, filepath.Join(*restartDir, "full"), n)
	var diff []string
	for i, s := range restartSymbolNames(n) {
		if snap[i] != full[i] {
			diff = append(diff, s)
		}
	}
	if len(diff) > 0 {
		t.Fatalf("%d of %d symbols start from the snapshot in another state than a replay of every record gives: %v", len(diff), n, diff[:min(len(diff), 10)])
	}
	t.Logf("every symbol of %d starts from the snapshots as from every record", n)
}

// restartDigests starts an engine on dir and returns a digest of each
// symbol's state, client_id names and order counter.
func restartDigests(t *testing.T, dir string, n int) [][sha256.Size]byte {
	t.Helper()
	cfg := restartConfig(t, dir, n)
	restore := keepSnapshots(t, dir)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	restore()
	digests := make([][sha256.Size]byte, n)
	for i, m := range e.markets {
		if err := m.book.CheckInvariants(); err != nil {
			t.Fatalf("%s: %v", m.symbol, err)
		}
		b := binary.LittleEndian.AppendUint64(dumpMarket(m), m.counter)
		b = fmt.Append(b, namesOf(m))
		digests[i] = sha256.Sum256(b)
	}
	return digests
}

// restartConfig is the configuration of a start on a set's directory: the
// default but for keeping the files a snapshot covers. Every symbol must
// have a segment in dir, so that a wrong directory is not timed as an
// empty start.
func restartConfig(tb testing.TB, dir string, n int) Config {
	tb.Helper()
	cfg := Config{Symbols: restartSymbolNames(n), DataDir: dir, remove: func(string) error { return nil }}
	files, err := scanDir(dir, cfg.Symbols)
	if err != nil {
		tb.Fatal(err)
	}
	for i, s := range cfg.Symbols {
		if len(files[i].segs) == 0 {
			tb.Fatalf("%s: no segment of %s", dir, s)
		}
	}
	return cfg
}

// keepSnapshots returns a function that removes the snapshots taken in dir
// since, so that each start finds dir as the set had it.
func keepSnapshots(tb testing.TB, dir string) func() {
	tb.Helper()
	before, err := filepath.Glob(filepath.Join(dir, "*.snap"))
	if err != nil {
		tb.Fatal(err)
	}
	return func() {
		after, err := filepath.Glob(filepath.Join(dir, "*.snap"))
		if err != nil {
			tb.Fatal(err)
		}
		for _, path := range after {
			if !slices.Contains(before, path) {
				if err := os.Remove(path); err != nil {
					tb.Fatal(err)
				}
			}
		}
	}
}

// BenchmarkRestart starts an engine on the data directory -restart-dir,
// a set's snap or full, and closes it. ns/op is the time New took.
func BenchmarkRestart(b *testing.B) {
	if *restartDir == "" {
		b.Skip("no -restart-dir")
	}
	cfg := restartConfig(b, *restartDir, *restartSymbols)
	for range b.N {
		b.StopTimer()
		restore := keepSnapshots(b, *restartDir)
		b.StartTimer()
		e, err := New(cfg)
		b.StopTimer()
		if err != nil {
			b.Fatal(err)
		}
		if err := e.Close(); err != nil {
			b.Fatal(err)
		}
		restore()
		b.StartTimer()
	}
}
