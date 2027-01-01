package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/api"
	"github.com/sHyanorn/matching-engine/internal/engine"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

// serveHTTP serves the HTTP side of the engine that serveEngine started,
// whose api.Server also counts the OE1 commands, and returns its address.
func serveHTTP(t *testing.T, srv *api.Server) string {
	t.Helper()
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { // before the engine's, which waits for the streams
		srv.CloseStreams()
		hs.Close()
	})
	return strings.TrimPrefix(hs.URL, "http://")
}

// wantMetrics checks that srv's /metrics holds each series at its value.
func wantMetrics(t *testing.T, srv *api.Server, series map[string]int) {
	t.Helper()
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for name, want := range series {
		if sample := fmt.Sprintf("%s %d\n", name, want); !strings.Contains(w.Body.String(), sample) {
			t.Errorf("/metrics lacks %q", strings.TrimSpace(sample))
		}
	}
}

// engineFlowConfig is the config of a run of one flow against the engine at
// addr, whose HTTP side is at httpAddr, and the number of orders the run
// sends.
func engineFlowConfig(addr, httpAddr string) (config, int) {
	cfg := config{oeAddr: addr, httpAddr: httpAddr, symbol: "BTC-USD", seed: 1, sd: 5,
		rate: 2000, warmup: 200 * time.Millisecond, duration: time.Second, spin: true, maxSendLag: time.Hour}
	return cfg, int(cfg.rate * (cfg.warmup + cfg.duration).Seconds())
}

// Flow T against the engine: its trade pushes arrive once, in order, and as
// many as the trade Events in the replies and the rise of the counter, and
// each order of the window that traded has a push to time.
func TestOEPushAgainstEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a load in real time")
	}
	_, counts, addr := serveEngine(t, oe.ServerOptions{})
	cfg, _ := engineFlowConfig(addr, serveHTTP(t, counts))
	cfg.orders, cfg.push = true, true
	rep, err := measureOE(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	rateAside(t, rep)
	tc := rep.Trades
	if tc.Replies < rep.Outcomes["order_traded"] || tc.Replies == 0 || tc.Pushes != tc.Replies || tc.Metric != tc.Replies {
		t.Errorf("trades %+v for %d orders that traded, want equal counts and at least one trade for each order", tc, rep.Outcomes["order_traded"])
	}
	if n := rep.Latency["trade_push"].Count; n != rep.Outcomes["order_traded"] {
		t.Errorf("%d trade_push samples, want one per order that traded, %d", n, rep.Outcomes["order_traded"])
	}
	wantMetrics(t, counts, map[string]int{`matching_engine_trades_total{symbol="BTC-USD"}`: tc.Replies})
}

// TestEngineThatStopsSelfTrades: every order of a run is one account's, so
// against an engine without -allow-self-trade the run is invalid and says
// what to do, over REST and over OE1.
func TestEngineThatStopsSelfTrades(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a load in real time")
	}
	eng, err := engine.New(engine.Config{Symbols: []string{"BTC-USD"}, DataDir: t.TempDir(), SyncInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	counts := api.New(eng, api.Options{Keys: testKeys})
	hs := httptest.NewServer(counts.Handler())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := oe.NewServer(oe.ServerOptions{Engine: eng, Counts: counts, Symbols: eng.Symbols(), Keys: testKeys})
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		counts.CloseStreams()
		hs.Close()
		_ = srv.Close()
		if err := eng.Close(); err != nil {
			t.Error(err)
		}
	})
	check := func(mode string, r report, err error) {
		t.Helper()
		if err != nil || r.Valid || !strings.Contains(strings.Join(r.Problems, "; "), "-allow-self-trade") {
			t.Errorf("%s: valid %v, problems %q, %v; want the flag named", mode, r.Valid, r.Problems, err)
		}
	}
	rest, err := measure(context.Background(), testConfig(strings.TrimPrefix(hs.URL, "http://")))
	check("REST", rest, err)
	cfg, _ := engineFlowConfig(ln.Addr().String(), "")
	cfg.orders = true
	oe1, err := measureOE(context.Background(), cfg)
	check("OE1", oe1, err)
}
