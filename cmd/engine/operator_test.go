package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// settled is a trade as the operator gets it.
type settled struct {
	fill
	TakerAccount uint32 `json:"taker_account"`
	MakerAccount uint32 `json:"maker_account"`
}

// collector is an operator's program that keeps every trade: it asks, over
// and over, for the trades after the last one it has. Each symbol's trades
// are for one goroutine.
type collector struct {
	client *http.Client
	trades [][]settled // by symbol
	failed atomic.Pointer[string]
}

// next asks once for the trades of symbols[i] after those c has, waiting
// for one up to wait seconds, and reports whether the engine answered with
// trades that follow.
func (c *collector) next(ops string, symbols []string, i, wait int) bool {
	after := len(c.trades[i])
	res := fetch(c.client, fmt.Sprintf("%s/v1/operator/trades/%s?after=%d&wait=%d", ops, symbols[i], after, wait))
	if res.err != nil {
		return false
	}
	var page struct {
		Trades []settled `json:"trades"`
	}
	ok := res.status == http.StatusOK && json.Unmarshal(res.body, &page) == nil
	for n, tr := range page.Trades {
		ok = ok && tr.TradeID == uint64(after+n+1)
	}
	if !ok {
		why := fmt.Sprintf("%s: trades after %d: %d %s", symbols[i], after, res.status, res.body)
		c.failed.Store(&why)
		return false
	}
	c.trades[i] = append(c.trades[i], page.Trades...)
	return true
}

// checkOperator fetches what the operator lacks and compares its trades
// with those of the public route, which checkTrades has read.
func (f *floor) checkOperator(t *testing.T, p *process) {
	t.Helper()
	for i, symbol := range f.symbols {
		followed := len(f.operator.trades[i])
		for want := len(f.tape[symbol]); len(f.operator.trades[i]) < want && f.operator.next(p.ops, f.symbols, i, 0); {
		}
		if why := f.operator.failed.Load(); why != nil {
			t.Fatalf("the operator: %s", *why)
		}
		if got, want := len(f.operator.trades[i]), len(f.tape[symbol]); got != want {
			t.Fatalf("%s: the operator has %d trades, there are %d", symbol, got, want)
		}
		for n, tr := range f.operator.trades[i] {
			taker, maker := f.byID[tr.Taker], f.byID[tr.Maker]
			if tr.fill != f.tape[symbol][n] || taker == nil || maker == nil || tr.TakerAccount != taker.account || tr.MakerAccount != maker.account {
				t.Fatalf("%s: the operator has trade %+v, followed while it was made: %v; it is %+v, of orders %+v and %+v", symbol, tr, n < followed, f.tape[symbol][n], taker, maker)
			}
		}
	}
}

// TestOperatorAddr: the operator's port opens with -operator-addr, which
// needs a key of the operator's, as keygen makes one. An operator that
// waits for a trade does not hold a shutdown up.
func TestOperatorAddr(t *testing.T) {
	dir := t.TempDir()
	keys, opsKey := filepath.Join(dir, "keys"), filepath.Join(dir, "ops.key")
	if err := os.WriteFile(keys, []byte(auth.Line(1, testKey)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-addr", "127.0.0.1:0", "-data", filepath.Join(dir, "data"), "-keys", keys, "-operator-addr", "127.0.0.1:0"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := run(ctx, args, os.Stdout); err == nil || !strings.Contains(err.Error(), "keygen -keys "+keys+" operator") {
		t.Fatalf("without a key of the operator's: %v, want the way to make one", err)
	}
	if err := keygen([]string{"-keys", keys, "operator", opsKey}, nil); err != nil {
		t.Fatal(err)
	}
	key, err := auth.ReadKeyFile(opsKey)
	if err != nil {
		t.Fatal(err)
	}
	in := start(t, filepath.Join(dir, "data"), "-keys", keys, "-operator-addr", "127.0.0.1:0")
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	ops := &http.Client{Transport: asKey{tr, key}, Timeout: 3 * waitFor}
	url := in.ops + "/v1/operator/trades/" + symbol + "?after=0"
	if res := fetch(ops, url); res.err != nil || res.status != http.StatusOK {
		t.Fatalf("GET %s: %d %s %v", url, res.status, res.body, res.err)
	}
	answer := make(chan outcome, 1)
	go func() { answer <- fetch(ops, url+"&wait=60") }()
	time.Sleep(50 * time.Millisecond)
	began := time.Now()
	if err := in.stop(t); err != nil || time.Since(began) > 5*time.Second {
		t.Fatalf("shutdown with a waiting operator: %v after %v", err, time.Since(began))
	}
	if res := <-answer; res.err != nil || errorCode(res.body) != "shutting_down" {
		t.Fatalf("the waiting operator got %d %s %v", res.status, res.body, res.err)
	}
}
