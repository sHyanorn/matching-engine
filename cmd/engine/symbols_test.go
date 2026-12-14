package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// writeSymbols writes a -symbols-file of n symbols and returns its path.
func writeSymbols(t *testing.T, n int) string {
	t.Helper()
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "S%d\n", i)
	}
	path := filepath.Join(t.TempDir(), "symbols")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSymbolsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "symbols")
	if err := os.WriteFile(path, []byte("A\n\n  B \r\nC"), 0o644); err != nil {
		t.Fatal(err)
	}
	parse := func(args ...string) ([]string, error) {
		fs := flag.NewFlagSet("engine", flag.ContinueOnError)
		list := fs.String("symbols", "BTC-USD,ETH-USD", "")
		file := fs.String("symbols-file", "", "")
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return symbolsFrom(fs, *list, *file)
	}
	if got, err := parse("-symbols-file", path); err != nil || !slices.Equal(got, []string{"A", "B", "C"}) {
		t.Errorf("-symbols-file: %q, %v; want A, B, C", got, err)
	}
	if got, err := parse(); err != nil || !slices.Equal(got, []string{"BTC-USD", "ETH-USD"}) {
		t.Errorf("default: %q, %v", got, err)
	}
	if _, err := parse("-symbols", "A", "-symbols-file", path); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Errorf("both flags: %v, want an error", err)
	}
	if _, err := parse("-symbols-file", path+".missing"); err == nil {
		t.Error("a missing -symbols-file is accepted")
	}
}

// OE1 names a symbol in one byte, so -oe-addr is refused above 256
// symbols (D065).
func TestOERefusedAbove256Symbols(t *testing.T) {
	for _, n := range []int{256, 257} {
		ctx, cancel := context.WithCancel(context.Background())
		errc := make(chan error, 1)
		pr, pw := io.Pipe()
		go func() {
			errc <- run(ctx, []string{"-addr", "127.0.0.1:0", "-oe-addr", "127.0.0.1:0", "-data", t.TempDir(),
				"-symbols-file", writeSymbols(t, n), "-keys", keysFile(t)}, pw)
			_ = pw.Close()
		}()
		go func() { _, _ = io.Copy(io.Discard, pr) }()
		if n == 257 {
			var err error
			select {
			case err = <-errc:
			case <-time.After(waitFor): // started: stop it, then report
				cancel()
				err = <-errc
			}
			if err == nil || !strings.Contains(err.Error(), "-oe-addr serves at most 256 symbols") {
				t.Errorf("%d symbols: %v, want -oe-addr refused", n, err)
			}
			cancel()
			continue
		}
		cancel()
		if err := <-errc; err != nil {
			t.Errorf("%d symbols: %v, want a start and a clean stop", n, err)
		}
	}
}
