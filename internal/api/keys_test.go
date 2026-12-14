package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// The order routes need a known key, presented as a Bearer token. Without
// one they answer 401 before reading anything else, so the refused order
// takes no ID: the orders placed with a key before and after it have
// consecutive IDs. The other routes need no key.
func TestOrderRoutesNeedAKey(t *testing.T) {
	env := newEnv(t, envConfig{})
	before := env.place(t, limitOrder("buy", 100, 1)).Order.OrderID
	body := limitOrder("buy", 100, 1).body()
	for _, authorization := range []string{
		"",
		"Bearer " + auth.NewKey().String(),      // a key the engine does not have
		"Bearer " + env.key.String()[:63],       // not a key
		"Bearer  " + env.key.String(),           // not a key
		"Basic " + env.key.String(),             // another scheme
		"Bearer" + env.key.String(),             // no scheme
		env.key.String(),                        // no scheme
		"Bearer " + env.key.String() + " extra", // not a key
	} {
		for _, req := range []struct{ method, path, body string }{
			{http.MethodPost, "/v1/orders", body},
			{http.MethodDelete, orderPath(before), ""},
			{http.MethodGet, orderPath(before), ""},
			{http.MethodDelete, "/v1/orders/x", ""}, // the key is checked before the ID
		} {
			res, err := env.sendAs(authorization, req.method, req.path, req.body)
			if err != nil {
				t.Fatal(err)
			}
			if res.status != http.StatusUnauthorized || res.header.Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("%q %s %s: %d, WWW-Authenticate %q; want 401 and Bearer", authorization, req.method, req.path, res.status, res.header.Get("WWW-Authenticate"))
				continue
			}
			var e struct {
				Error struct{ Code, Message string }
			}
			if err := json.Unmarshal(res.body, &e); err != nil || e.Error.Code != "unauthorized" || e.Error.Message != "missing or unknown key" {
				t.Errorf("%q %s %s: body %s", authorization, req.method, req.path, res.body)
			}
		}
	}
	after := env.place(t, limitOrder("buy", 100, 1)).Order.OrderID
	if after>>16 != before>>16+1 {
		t.Errorf("orders %d and %d around the refused ones: an ID was taken between them", before, after)
	}
	if st := env.getOrder(t, before); st.Status != "open" {
		t.Errorf("order %d is %q after the refused cancels, want open", before, st.Status)
	}
	// The scheme's case does not matter (RFC 9110).
	if res := env.do(t, http.MethodGet, orderPath(before), ""); res.status != http.StatusOK {
		t.Fatalf("GET with the key: %d", res.status)
	}
	if res, err := env.sendAs("bearer "+env.key.String(), http.MethodGet, orderPath(before), ""); err != nil || res.status != http.StatusOK {
		t.Errorf("lower-case scheme: %d, %v", res.status, err)
	}
	for _, path := range []string{"/v1/books/" + btc, "/healthz", "/metrics", "/"} {
		if res, err := env.sendAs("", http.MethodGet, path, ""); err != nil || res.status != http.StatusOK {
			t.Errorf("GET %s without a key: %d, %v; want 200", path, res.status, err)
		}
	}
}
