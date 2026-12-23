package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// makeDataDir makes a data directory of symbols, each with one resting
// order, and returns it with the orders' IDs. The order names its symbol as
// client_id.
func makeDataDir(t *testing.T, symbols ...string) (dir string, ids []book.OrderID) {
	t.Helper()
	dir = t.TempDir()
	e, err := New(Config{Symbols: symbols, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range symbols {
		o := limitOrder(s, book.Buy, 100, 1)
		o.Account, o.ClientID = 1, s
		r, err := e.PlaceOrder(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.OrderID)
	}
	mustClose(t, e)
	return dir, ids
}

// refusal starts an engine of symbols on dir, checks that it refuses and
// leaves the directory as it was, and returns the error's text.
func refusal(t *testing.T, dir string, symbols ...string) string {
	t.Helper()
	before := dirContents(t, dir)
	e, err := New(Config{Symbols: symbols, DataDir: dir})
	if err == nil {
		mustClose(t, e)
		t.Fatalf("New with %q started on a directory that holds other symbols", symbols)
	}
	if after := dirContents(t, dir); !maps.Equal(before, after) {
		t.Errorf("the refused start with %q changed the directory: %v, before %v",
			symbols, slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
	return err.Error()
}

// TestSymbolLeftOutIsRefused: a start that does not configure every symbol
// the directory holds names those left out, each with its index, and changes
// nothing (D080).
func TestSymbolLeftOutIsRefused(t *testing.T) {
	// The third looks like a segment of ACME, and the second and the fourth
	// begin with a neighbour's name.
	all := []string{"ACME", "ACME.B", "ACME.0000000000000001", "ETH-USDT", "ETH-USD"}
	dir, _ := makeDataDir(t, all...)
	for _, tc := range []struct {
		symbols []string
		want    string
	}{
		{all[:4], `not configured: "ETH-USD" at index 4 `},
		{append(slices.Clone(all[:4]), "ETH-EUR"), `not configured: "ETH-USD" at index 4 `},
		{all[:3], `not configured: "ETH-USDT" at index 3, "ETH-USD" at index 4 `},
		{all[1:], `not configured: "ACME" at index 0 `},
		{[]string{"ACME", "ACME.0000000000000001", "ETH-USDT", "ETH-USD"}, `not configured: "ACME.B" at index 1 `},
		{[]string{"ACME", "ACME.B", "ETH-USDT", "ETH-USD"}, `not configured: "ACME.0000000000000001" at index 2 `},
	} {
		if msg := refusal(t, dir, tc.symbols...); !strings.Contains(msg, tc.want) {
			t.Errorf("symbols %q: %s\nwant %s", tc.symbols, msg, tc.want)
		}
	}

	var many []string
	for i := range 13 {
		many = append(many, fmt.Sprintf("S%d", i))
	}
	dir, _ = makeDataDir(t, many...)
	if msg := refusal(t, dir, "S0"); !strings.Contains(msg, `"S1" at index 1, "S2" at index 2, `) || !strings.Contains(msg, `, "S10" at index 10 and 2 more `) {
		t.Errorf("12 symbols left out: %s\nwant the first ten by index, and 2 more", msg)
	}

	if msg := refusal(t, logV2Dir(t), "BTC-USD"); !strings.Contains(msg, `not configured: "ETH-USD" at index 1 `) {
		t.Errorf("a directory of v0.1.0: %s", msg)
	}
}

// Any one of a symbol's files is enough to refuse. A file whose header does
// not say where the symbol belongs is named without an index.
func TestAnyFileOfASymbolLeftOutIsRefused(t *testing.T) {
	header := appendHeader(nil, "B", 1, layout16)
	for _, tc := range []struct {
		path func(dir string) string
		data []byte
		want string
	}{
		{func(dir string) string { return logPath(dir, "B") }, header, `"B" at index 1 `},
		{func(dir string) string { return segPath(dir, "B", 7) }, appendSegHeader(nil, "B", 1, layout16, 7), `"B" at index 1 `},
		{func(dir string) string { return nextPath(dir, "B") }, nil, `"B" (`},
		{func(dir string) string { return snapPath(dir, "B", 7) }, nil, `"B" (`},
		{func(dir string) string { return logPath(dir, "COPY") }, header, `"COPY" (`},
	} {
		dir, _ := makeDataDir(t, "A")
		path := tc.path(dir)
		if err := os.WriteFile(path, tc.data, 0o644); err != nil {
			t.Fatal(err)
		}
		if msg := refusal(t, dir, "A"); !strings.Contains(msg, "not configured: "+tc.want) {
			t.Errorf("%s: %s\nwant %s", filepath.Base(path), msg, tc.want)
		}
	}
}

// Files under names the engine gives no symbol's file, and a temporary file
// that a crash left of a log that was never made, do not stop a start. No
// name differs from a file of A in case alone, as Windows takes the two for
// one file.
func TestOtherFilesInTheDirectory(t *testing.T) {
	dir, _ := makeDataDir(t, "A")
	for _, name := range []string{
		"notes.txt", "engine.log", "b.log", "B.log.bak", "B.log~", "B.log.tmp", "B.0000000000000001.seg.tmp", ".log", "-B.log", "B C.log",
		"B.1.seg", "B.seg", "B.000000000000000A.seg", "B.0000000000000001.seg.old", "B.0000000000000001.snapshot", "ids.bak",
		strings.Repeat("B", 33) + ".log",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), appendHeader(nil, "B", 1, layout16), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(Config{Symbols: []string{"A"}, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
}

// TestSymbolReplaced follows the message of the refusal: with a symbol's
// files moved out, the directory serves another symbol at its index. No
// order ID is given out twice, the new symbol numbers its trades from 1, the
// old order is unknown and its client_id free. With the files put back, the
// old symbol serves again.
func TestSymbolReplaced(t *testing.T) {
	ctx := context.Background()
	for _, src := range []string{"", "logv2"} { // a new directory, and one of v0.1.0
		dir, client := "", "B"
		var ids []book.OrderID
		if src == "" {
			dir, ids = makeDataDir(t, "A", "B", "C")
		} else {
			dir, client, ids = logV2Dir(t), "a-2", []book.OrderID{256, 513}
		}
		old := []string{"A", "B", "C"}
		if src != "" {
			old = []string{"BTC-USD", "ETH-USD"}
		}
		replaced := slices.Clone(old)
		replaced[1] = "NEW"
		away := t.TempDir()
		move := func(from, to string) {
			t.Helper()
			for name := range dirContents(t, from) {
				if s, _, _, ok := parseName(name); ok && s == old[1] {
					if err := os.Rename(filepath.Join(from, name), filepath.Join(to, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		if msg := refusal(t, dir, replaced...); !strings.Contains(msg, fmt.Sprintf("%q at index 1 ", old[1])) {
			t.Errorf("%s", msg)
		}
		move(dir, away)
		e, err := New(Config{Symbols: replaced, DataDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if _, found, err := e.Order(ctx, ids[1]); err != nil || found {
			t.Errorf("order %d of the symbol moved out: found %v, %v", ids[1], found, err)
		}
		if _, err := e.CancelOrder(ctx, 1, ids[1]); !errors.Is(err, ErrUnknownOrder) {
			t.Errorf("cancel of order %d of the symbol moved out: %v, want ErrUnknownOrder", ids[1], err)
		}
		sell := limitOrder("NEW", book.Sell, 100, 1)
		sell.Account, sell.ClientID = 1, client
		s, err := e.PlaceOrder(ctx, sell)
		if err != nil {
			t.Fatal(err)
		}
		b, err := e.PlaceOrder(ctx, limitOrder("NEW", book.Buy, 100, 1))
		if err != nil || b.FirstTrade != 1 {
			t.Errorf("the first trade of the new symbol: number %d, %v; want 1", b.FirstTrade, err)
		}
		if newest := slices.Max(ids); s.OrderID <= newest || b.OrderID <= newest {
			t.Errorf("orders %d and %d of the new symbol, want them above %d", s.OrderID, b.OrderID, newest)
		}
		mustClose(t, e)

		if err := errors.Join(os.Remove(logPath(dir, "NEW")), os.Remove(segPath(dir, "NEW", 1))); err != nil {
			t.Fatal(err)
		}
		move(away, dir)
		if e, err = New(Config{Symbols: old, DataDir: dir}); err != nil {
			t.Fatal(err)
		}
		if st, found, err := e.Order(ctx, ids[1]); err != nil || !found || st.State != StateOpen {
			t.Errorf("order %d with its files back: %v, found %v, %v; want it open", ids[1], st.State, found, err)
		}
		mustClose(t, e)
	}
}
