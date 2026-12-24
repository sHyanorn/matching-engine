package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/api"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// An order that took effect before its log failed is reported with its ID
// and events, and counted as accepted (D025). A later command is not
// applied and gets the plain error. The failure shows in /healthz and
// /metrics.
func TestAppliedOrderReportedWhenSyncFails(t *testing.T) {
	e, err := engine.New(engine.Config{Symbols: []string{"A"}, DataDir: t.TempDir(), SyncInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); !errors.Is(err, engine.ErrLogFailed) {
			t.Errorf("Close = %v, want ErrLogFailed", err)
		}
	})
	engine.FailSyncs(e)
	key := auth.NewKey()
	keys, err := auth.Parse(strings.NewReader(auth.Line(1, key)))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(api.New(e, api.Options{Keys: keys}).Handler())
	t.Cleanup(hs.Close)

	type reply struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Order *struct {
			OrderID uint64 `json:"order_id"`
			Status  string `json:"status"`
		} `json:"order"`
		Events []json.RawMessage `json:"events"`
	}
	request := func(method, path, body string) (int, reply, string) {
		t.Helper()
		req, err := http.NewRequest(method, hs.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key.String())
		resp, err := hs.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		var r reply
		_ = json.Unmarshal(data, &r) // checked through its fields
		return resp.StatusCode, r, string(data)
	}

	const order = `{"symbol":"A","side":"buy","type":"limit","price":100,"qty":1,"client_id":"c-1"}`
	status, r, body := request("POST", "/v1/orders", order)
	if status != http.StatusInternalServerError || r.Error.Code != "log_failed" {
		t.Fatalf("got %d %s, want 500 log_failed", status, body)
	}
	if r.Order == nil || r.Order.OrderID == 0 || r.Order.Status != "open" || len(r.Events) != 2 {
		t.Fatalf("reply %s, want the open order and its 2 events", body)
	}

	// Sent again, it is told that it is there (D123).
	placed := r.Order.OrderID
	status, r, body = request("POST", "/v1/orders", order)
	if status != http.StatusInternalServerError || r.Error.Code != "log_failed" || r.Order == nil || r.Order.OrderID != placed || r.Events == nil || len(r.Events) != 0 {
		t.Fatalf("the order sent again: %d %s, want 500 log_failed with the order and no events", status, body)
	}

	status, r, body = request("DELETE", "/v1/orders/"+strconv.FormatUint(placed, 10), "")
	if status != http.StatusInternalServerError || r.Error.Code != "log_failed" || r.Order != nil || r.Events != nil {
		t.Fatalf("cancel after the failure: %d %s, want 500 log_failed with no order or events", status, body)
	}

	// The failure shows in /healthz, which stays 200 (D029), and in a gauge.
	if status, _, body := request("GET", "/healthz", ""); status != http.StatusOK || body != `{"status":"degraded","log_failed":["A"]}`+"\n" {
		t.Errorf("/healthz after the failure: %d %s, want 200 degraded with A", status, body)
	}
	_, _, metrics := request("GET", "/metrics", "")
	for _, want := range []string{
		`matching_engine_orders_total{result="accepted",symbol="A"} 1`,
		`matching_engine_orders_total{result="retried",symbol="A"} 1`,
		`matching_engine_orders_total{result="failed",symbol="A"} 0`,
		`matching_engine_cancels_total{result="failed",symbol="A"} 1`,
		`matching_engine_log_failed{symbol="A"} 1`,
	} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// A durable snapshot whose covered files could not be removed shows in
// /healthz and in a gauge of its own, for its symbol alone, and not as a
// failed snapshot.
func TestRemovalFailureReported(t *testing.T) {
	cfg := engine.Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SegmentSize: 256}
	engine.FailRemovals(&cfg)
	e, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	hs := httptest.NewServer(api.New(e, api.Options{}).Handler())
	t.Cleanup(hs.Close)
	get := func(path string) string {
		t.Helper()
		resp, err := hs.Client().Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for start := time.Now(); e.RemovalErr("A") == nil; {
		o := engine.NewOrder{Account: 1, Symbol: "A", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}
		if _, err := e.PlaceOrder(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) > time.Minute {
			t.Fatal("no snapshot after a minute")
		}
	}
	if err := e.SnapshotErr("A"); err != nil {
		t.Fatalf("SnapshotErr %v, want the snapshot durable", err)
	}
	if body := get("/healthz"); body != `{"status":"degraded","removal_failed":["A"]}`+"\n" {
		t.Errorf("/healthz after the failed removal: %s, want degraded with A's removal", body)
	}
	metrics := get("/metrics")
	for _, want := range []string{`matching_engine_removal_failed{symbol="A"} 1`, `matching_engine_removal_failed{symbol="B"} 0`, `matching_engine_snapshot_failed{symbol="A"} 0`} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// A failed snapshot shows in /healthz, which stays 200 (D029), and in a
// gauge, for its symbol alone.
func TestSnapshotFailureReported(t *testing.T) {
	e, err := engine.New(engine.Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), SegmentSize: 256})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(); err != nil {
			t.Error(err)
		}
	})
	engine.FailSnapshots(e)
	keys, err := auth.Parse(strings.NewReader(auth.Line(1, auth.NewKey())))
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(api.New(e, api.Options{Keys: keys}).Handler())
	t.Cleanup(hs.Close)
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := hs.Client().Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}

	for start := time.Now(); e.SnapshotErr("A") == nil; {
		o := engine.NewOrder{Account: 1, Symbol: "A", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1}
		if _, err := e.PlaceOrder(context.Background(), o); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) > time.Minute {
			t.Fatal("no snapshot failed after a minute")
		}
	}
	if status, body := get("/healthz"); status != http.StatusOK || body != `{"status":"degraded","snapshot_failed":["A"]}`+"\n" {
		t.Errorf("/healthz after the failure: %d %s, want 200 degraded with A", status, body)
	}
	_, metrics := get("/metrics")
	for _, want := range []string{`matching_engine_snapshot_failed{symbol="A"} 1`, `matching_engine_snapshot_failed{symbol="B"} 0`} {
		if !strings.Contains(metrics, want+"\n") {
			t.Errorf("metrics lack %s", want)
		}
	}
}
