package engine

import (
	"bytes"
	"errors"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestIncompleteCopies starts on copies of a data directory that lack some
// files. A copy whose files show that records are gone is refused and left
// as it is. One that reads as a right directory starts, with the records it
// holds; the reference names these cases (D081).
func TestIncompleteCopies(t *testing.T) {
	twin := t.TempDir()
	cfg := Config{Symbols: []string{"A", "ZETA"}, DataDir: t.TempDir(), SegmentSize: 1024, sealAtSize: true, Clock: func() int64 { return 7 }}
	keepIn(&cfg, twin)
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g := newTraffic("ZETA", 1, layout16, 9)
	for range 60 {
		if _, err := g.send(e, 5); err != nil {
			t.Fatal(err)
		}
		waitSnapshots(t, e) // so that each sealed segment gets a snapshot of its own
	}
	mustClose(t, e)
	all := dirContents(t, twin)
	maps.Copy(all, dirContents(t, cfg.DataDir))
	old, err := scanDir(twin, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	now, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	segs := slices.Concat(old[1].segs, now[1].segs)
	n := len(segs)
	if n < 6 {
		t.Fatalf("segments %v, want at least 6", segs)
	}
	seg := func(k int) string { return segPath("", "ZETA", segs[k]) }
	// The directory while a snapshot is written: an older snapshot and the
	// three segments after it.
	snap := snapPath("", "ZETA", segs[n-3]-1)
	base := []string{"A.log", segPath("", "A", 1), "ids", "ZETA.log", snap, seg(n - 3), seg(n - 2), seg(n - 1)}
	upTo := func(k int) []string {
		names := []string{"A.log", segPath("", "A", 1), "ids", "ZETA.log"}
		for i := range k {
			names = append(names, seg(i))
		}
		return names
	}
	pick := func(names []string, without ...string) map[string]string {
		m := map[string]string{}
		for _, name := range names {
			if b, ok := all[name]; !ok {
				t.Fatalf("no file %s", name)
			} else if !slices.Contains(without, name) {
				m[name] = b
			}
		}
		return m
	}
	withNext := func(m map[string]string) map[string]string {
		m["ZETA.next"] = all[seg(n-1)]
		return m
	}
	const lost = "holds files of ZETA and no segment of its log"
	const isNew = "has no log of this symbol"
	for _, tc := range []struct {
		name    string
		files   map[string]string
		refusal string
		want    map[string]string // what a whole replay starts from
		warning string
	}{
		{name: "whole", files: pick(base), want: pick(upTo(n))},
		{name: "every segment and the snapshot", files: pick(base, snap, seg(n-3), seg(n-2), seg(n-1)), refusal: lost},
		{name: "all but the next segment", files: withNext(pick(base, "ZETA.log", snap, seg(n-3), seg(n-2), seg(n-1))), refusal: lost},
		{name: "every segment", files: pick(base, seg(n-3), seg(n-2), seg(n-1)), refusal: lost},
		{name: "every segment, and a next one left", files: withNext(pick(base, seg(n-3), seg(n-2), seg(n-1))), refusal: lost},
		{name: "the snapshot", files: pick(base, snap), refusal: "the segments before it end at 0"},
		{name: "the segment after the snapshot", files: pick(base, seg(n-3)), refusal: "no segment starts at record"},
		{name: "a middle segment", files: pick(base, seg(n-2)), refusal: "the segments before it end at"},
		{name: "the .log file", files: pick(base, "ZETA.log"), want: pick(upTo(n))},
		{name: "the ids file", files: pick(base, "ids"), want: pick(upTo(n)), warning: "has no ids file"},
		// No start can tell these from a right directory.
		{name: "the newest segment", files: pick(base, seg(n-1)), want: pick(upTo(n - 1))},
		{name: "every file of the symbol", files: pick(base[:3]), want: pick(base[:3]), warning: isNew},
	} {
		dir := writeDir(t, tc.files)
		if tc.refusal != "" {
			if msg := refusal(t, dir, cfg.Symbols...); !strings.Contains(msg, tc.refusal) || !strings.Contains(msg, ErrCorruptLog.Error()) {
				t.Errorf("without %s: %s\nwant %q", tc.name, msg, tc.refusal)
			}
			continue
		}
		var logs lockedBuffer
		got := startAndClose(t, Config{Symbols: cfg.Symbols, DataDir: dir, SegmentSize: 1024, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
		want := startAndClose(t, Config{Symbols: cfg.Symbols, DataDir: writeDir(t, tc.want), SegmentSize: 1024})
		if !slices.EqualFunc(got.dumps, want.dumps, bytes.Equal) {
			t.Errorf("without %s: the start differs from a replay of the records it holds", tc.name)
		}
		warned := strings.Contains(logs.String(), `"WARN"`)
		if warned != (tc.warning != "") || !strings.Contains(logs.String(), tc.warning) {
			t.Errorf("without %s: logs %s\nwant the warning %q", tc.name, logs.String(), tc.warning)
		}
	}
}

// TestNewSymbolOrder: a start makes every first segment and fsyncs the
// directory before it makes a log, and one that then fails removes the logs
// and fsyncs the directory before it removes a segment. So no crash of the
// machine leaves a log without a segment, which a start refuses (D081).
func TestNewSymbolOrder(t *testing.T) {
	var st steps
	dir := writeDir(t, map[string]string{"ids": "damaged"})
	e, err := New(Config{Symbols: []string{"A", "B"}, DataDir: dir, trace: st.trace})
	if err == nil {
		mustClose(t, e)
	}
	if !errors.Is(err, ErrCorruptLog) {
		t.Fatalf("New err = %v, want the ids file refused", err)
	}
	a, b, sync := segPath("", "A", 1), segPath("", "B", 1), "syncdir "+filepath.Base(dir)
	want := []string{"create " + a, "create " + b, sync, "create A.log", "create B.log", sync,
		"remove A.log", "remove B.log", sync, "remove " + a, "remove " + b, sync}
	got := st.take()
	if len(got) == len(want) {
		for i := range 4 { // each two at once
			slices.Sort(got[3*i : 3*i+2])
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("steps\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if left := dirContents(t, dir); len(left) != 1 {
		t.Errorf("the failed start left %v", slices.Sorted(maps.Keys(left)))
	}
}
