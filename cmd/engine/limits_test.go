package main

import (
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

func writeLimits(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "limits")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestReadLimits: the file gives each symbol its ranges, and a line that is
// wrong is named with its number, all of them at once.
func TestReadLimits(t *testing.T) {
	symbols := []string{"A", "B", "C"}
	got, err := readLimits(writeLimits(t, "# limits\n\nA price=100:20000 qty=1:5000\r\n  B qty=5:5\n"), symbols)
	only := engine.NoLimits
	only.MinQty, only.MaxQty = 5, 5
	if want := map[string]engine.Limits{"A": {MinPrice: 100, MaxPrice: 20000, MinQty: 1, MaxQty: 5000}, "B": only}; err != nil || !maps.Equal(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	if got, err := readLimits("", symbols); got != nil || err != nil {
		t.Errorf("without the flag: %v, %v", got, err)
	}
	if _, err := readLimits(filepath.Join(t.TempDir(), "none"), symbols); err == nil {
		t.Error("a missing file is accepted")
	}
	for text, want := range map[string][]string{
		"A price=1:2\nD price=1:2":  {`line 2: "D" is not one of the engine's symbols`},
		"\nA price=2:1":             {"line 2: price from 2 to 1"},
		"A qty=9:8":                 {"line 1: qty from 9 to 8"},
		"A price=0:8":               {"line 1: price from 0 to 8"},
		"A price=1:1000000001":      {"line 1: price from 1 to 1000000001"},
		"A price=1:2\n#\nA qty=1:2": {"line 3: A again, after line 1"},
		"A":                         {"line 1: no limits"},
		"A price=1:2 price=1:3":     {`line 1: "price=1:3"`},
		"A price=1":                 {`line 1: "price=1"`},
		"A price=1.5:2":             {`line 1: "price=1.5:2"`},
		"A cost=1:2":                {`line 1: "cost=1:2"`},
		"D price=1:2\nA qty=1:2\nB qty=2:1\nA qty=1:3": {`line 1: "D"`, "line 3: qty from 2 to 1", "line 4: A again, after line 2"},
	} {
		_, err := readLimits(writeLimits(t, text), symbols)
		if err == nil {
			t.Errorf("%q is accepted", text)
			continue
		}
		lines := strings.Split(err.Error(), "\n")
		if len(lines) != len(want) {
			t.Errorf("%q: %v, want %d lines", text, err, len(want))
		}
		for i, w := range want {
			if !strings.Contains(lines[min(i, len(lines)-1)], w) {
				t.Errorf("%q: %v, want %q", text, err, w)
			}
		}
	}
}

// TestLimitsFile: the engine holds new orders to the file's limits over
// REST, and does not start with a file that is wrong.
func TestLimitsFile(t *testing.T) {
	in := start(t, t.TempDir(), "-limits-file", writeLimits(t, symbol+" price=100:200 qty=1:10"))
	c := newClient(t, true)
	place(t, c, in.base, orderJSON("buy", 200, 10, ""))
	for body, want := range map[string]string{
		orderJSON("buy", 201, 10, ""): `"code":"invalid_price","message":"engine: invalid command: invalid_price: the price is 100 to 200 ticks`,
		orderJSON("buy", 200, 11, ""): `"code":"invalid_qty","message":"engine: invalid command: invalid_qty: the quantity is 1 to 10 lots"`,
		orderJSON("buy", 0, 1, ""):    `the price is 100 to 200 ticks`,
	} {
		if res := post(c, in.base, body); res.status != http.StatusBadRequest || !strings.Contains(string(res.body), want) {
			t.Errorf("POST %s: %d %s %v, want 400 and %q", body, res.status, res.body, res.err, want)
		}
	}
	dir := t.TempDir()
	err := run(t.Context(), []string{"-addr", "127.0.0.1:0", "-data", dir, "-symbols", symbol, "-keys", keysFile(t), "-limits-file", writeLimits(t, "NONE price=1:2")}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Errorf("a file with an unknown symbol: %v, want a refusal", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) > 0 {
		t.Errorf("the refused start left %v, %v", files, err)
	}
}
