package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/api"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// TestMeasureSymbols runs the flow over 300 symbols, past the 256 a byte
// can index, and checks that every symbol got orders and that the trade
// checks held on every symbol's channel.
func TestMeasureSymbols(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a load in real time")
	}
	symbols := make([]string, 300)
	for i := range symbols {
		symbols[i] = fmt.Sprintf("S%03d", i)
	}
	eng, err := engine.New(engine.Config{Symbols: symbols, DataDir: t.TempDir(), SyncInterval: time.Hour, AllowSelfTrade: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(eng, api.Options{Keys: testKeys})
	hs := httptest.NewServer(srv.Handler())
	defer func() {
		srv.CloseStreams()
		hs.Close()
		if err := eng.Close(); err != nil {
			t.Error(err)
		}
	}()
	cfg := testConfig(strings.TrimPrefix(hs.URL, "http://"))
	cfg.symbols, cfg.duration = symbols, 2*time.Second
	r, err := measure(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.Problems {
		if strings.HasPrefix(p, "achieved ") {
			t.Log(p)
		} else {
			t.Errorf("invalid run: %s", p)
		}
	}
	if r.Symbols != len(symbols) || r.Symbol != "" {
		t.Errorf("report names symbol %q and %d symbols, want 300 and no single one", r.Symbol, r.Symbols)
	}
	if r.Trades.Replies == 0 {
		t.Error("no trades over 300 symbols: the trade checks were not exercised")
	}
	for _, s := range symbols {
		if d, err := eng.Depth(context.Background(), s, 1); err != nil || d.LastSeq == 0 {
			t.Fatalf("%s: last seq %d, %v; want orders on every symbol", s, d.LastSeq, err)
		}
	}
}

func TestSymbolsFileFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "symbols")
	if err := os.WriteFile(path, []byte("A\nB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	key := keyFile(t, auth.Key{})
	for _, args := range [][]string{
		{"-symbols-file", path, "-symbol", "A"},
		{"-symbols-file", path, "-oe", "127.0.0.1:1"},
	} {
		err := run(context.Background(), append(args, "-key-file", key), nil)
		if err == nil || !strings.Contains(err.Error(), "-symbols-file is for REST runs") {
			t.Errorf("%v: %v, want a refusal", args, err)
		}
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"-symbols-file", empty, "-key-file", key}, nil); err == nil || !strings.Contains(err.Error(), "no symbol") {
		t.Errorf("an empty -symbols-file: %v, want a refusal", err)
	}
}
