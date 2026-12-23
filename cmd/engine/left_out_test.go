package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// TestSymbolLeftOutThroughTheProgram: with orders resting in its last symbol
// the engine is started without that symbol. It says which one is missing
// and exits, and started with it again it has every order (D080).
func TestSymbolLeftOutThroughTheProgram(t *testing.T) {
	bin, dir, c := buildEngine(t), t.TempDir(), newClient(t, true)
	p := startProcess(t, bin, dir, "-symbols", "ACME,ZETA,ETH-USD")
	var ids []uint64
	for i := range 50 {
		o := fmt.Sprintf(`{"symbol":"ETH-USD","side":"buy","type":"limit","price":%d,"qty":2,"client_id":"e-%d"}`, 100+i, i)
		ids = append(ids, place(t, c, p.base, o).Order.OrderID)
	}
	p.kill(t)

	for _, symbols := range []string{"ACME,ZETA", "ACME,ZETA,ETH-USDT"} {
		p, line := tryStart(t, bin, dir, "-symbols", symbols)
		p.kill(t) // it has exited, or serves
		want := `not configured: "ETH-USD" at index 2 `
		if got := p.stderr.String(); line != "" || p.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(got, want) {
			t.Fatalf("-symbols %s: stdout %q, exit code %d, stderr %s\nwant exit code 1 and %s", symbols, line, p.cmd.ProcessState.ExitCode(), got, want)
		}
	}

	p = startProcess(t, bin, dir, "-symbols", "ACME,ZETA,ETH-USD")
	var open []uint64
	for _, o := range listOrders(t, c, p.base) {
		if o.Symbol != "ETH-USD" || o.RemainingQty != 2 {
			t.Errorf("open order %+v, want 2 of ETH-USD", o)
		}
		open = append(open, o.OrderID)
	}
	if !slices.Equal(open, ids) {
		t.Errorf("open orders after the restart %v, want %v", open, ids)
	}
	if res := getOrder(t, c, p.base, ids[0]); res.status != http.StatusOK {
		t.Errorf("GET order %d: %d %s", ids[0], res.status, res.body)
	}
}
