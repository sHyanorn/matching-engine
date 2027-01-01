package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// keyedServer is a server with an order of account 1, and keys of which some
// can be removed.
type keyedServer struct {
	*Server
	path              string // of the keys file
	order             book.OrderID
	account, operator *auth.Pass // these are the keys that go
	accountKey        auth.Key
	stays             auth.Key // of the operator
}

func newKeyedServer(t *testing.T) *keyedServer {
	t.Helper()
	eng, err := engine.New(engine.Config{Symbols: []string{"A"}, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := eng.Close(); err != nil {
			t.Error(err)
		}
	})
	s := &keyedServer{path: filepath.Join(t.TempDir(), "keys"), accountKey: auth.NewKey(), stays: auth.NewKey()}
	operator := auth.NewKey()
	s.write(t, auth.Line(1, s.accountKey), auth.Line(auth.Operator, operator))
	keys, err := auth.Load(s.path)
	if err != nil {
		t.Fatal(err)
	}
	s.account, _ = keys.Account(s.accountKey)
	s.operator, _ = keys.Operator(operator)
	s.Server = New(eng, Options{Keys: keys})
	res, err := eng.PlaceOrder(t.Context(), engine.NewOrder{Account: 1, Symbol: "A", Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 100, Qty: 1})
	if err != nil {
		t.Fatal(err)
	}
	s.order = res.Status.ID
	return s
}

func (s *keyedServer) write(t *testing.T, lines ...string) {
	t.Helper()
	if err := os.WriteFile(s.path, []byte(strings.Join(append(lines, auth.Line(auth.Operator, s.stays)), "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
}

// remove takes all keys but the one that stays out of the file, and has it
// read again.
func (s *keyedServer) remove(t *testing.T) {
	t.Helper()
	s.write(t)
	by, _ := s.opts.Keys.Operator(s.stays)
	if _, err := s.opts.Keys.Reload(by); err != nil {
		t.Fatal(err)
	}
}

// TestRoutesRefuseARemovedKey: every route that needs a key answers 401 if the
// key is removed after it was looked up, and has done nothing. The routes are
// those that the server has, so a new one is here too. With a key that is still
// there the same request succeeds, so it is not refused for another reason.
func TestRoutesRefuseARemovedKey(t *testing.T) {
	bodies := map[string]string{
		"POST /v1/orders":                  `{"symbol":"A","side":"buy","type":"limit","price":100,"qty":1}`,
		"PATCH /v1/orders/{id}":            `{"price":101,"qty":2,"amend":1}`,
		"POST /v1/operator/cancel":         `{"symbol":"A"}`,
		"POST /v1/operator/halt":           `{"symbol":"A"}`,
		"POST /v1/operator/resume":         `{"symbol":"A"}`,
		"POST /v1/operator/reload-keys":    "",
		"GET /v1/orders":                   "",
		"DELETE /v1/orders/{id}":           "",
		"GET /v1/orders/{id}":              "",
		"GET /v1/operator/trades/{symbol}": "",
	}
	blank := newKeyedServer(t)
	accounts := len(blank.accountRoutes())
	for i, r := range append(blank.accountRoutes(), blank.operatorRoutes()...) {
		t.Run(r.pattern, func(t *testing.T) {
			body, ok := bodies[r.pattern]
			if !ok {
				t.Fatal("this test has no request for the route: add one")
			}
			s := newKeyedServer(t)
			route, pass := append(s.accountRoutes(), s.operatorRoutes()...)[i], s.account
			if i >= accounts {
				pass = s.operator
			}
			ask := func() *httptest.ResponseRecorder {
				method, _, _ := strings.Cut(r.pattern, " ")
				req := httptest.NewRequest(method, "/?after=0", strings.NewReader(body))
				if route.pattern != "GET /v1/operator/trades/{symbol}" {
					req.URL.RawQuery = ""
				}
				req.SetPathValue("id", strconv.FormatUint(uint64(s.order), 10))
				req.SetPathValue("symbol", "A")
				rec := httptest.NewRecorder()
				route.h(rec, req, pass)
				return rec
			}
			if rec := ask(); rec.Code != http.StatusOK {
				t.Fatalf("with the key: %d %s", rec.Code, rec.Body)
			}
			before, err := s.eng.Depth(t.Context(), "A", 10)
			if err != nil {
				t.Fatal(err)
			}
			s.remove(t)
			if rec := ask(); rec.Code != http.StatusUnauthorized {
				t.Errorf("after the key was removed: %d %s, want 401", rec.Code, rec.Body)
			}
			if after, err := s.eng.Depth(t.Context(), "A", 10); err != nil || after.LastSeq != before.LastSeq || after.Halted != before.Halted {
				t.Errorf("the refused request changed the book from %+v to %+v, %v", before, after, err)
			}
		})
	}
}

// TestRemovedKeySubscribesToNothing: a subscription that a stream has begun to
// handle when its key is removed, and that comes to the engine after the
// reload, cancels nothing.
func TestRemovedKeySubscribesToNothing(t *testing.T) {
	s := newKeyedServer(t)
	conn, held := s.openStream(t)
	st := held.Value()
	s.remove(t)
	_ = conn.CloseNow()
	await(t, "the end of the stream", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.streams) == 0
	})
	st.subscribeOrders(clientMessage{After: []byte(`{}`), CancelOnDisconnect: true})
	if st.orders != nil {
		<-st.orders.done
	}
	if o, _, err := s.eng.Order(t.Context(), s.order); err != nil || o.State != engine.StateOpen {
		t.Errorf("the order is %v, %v; want it open", o.State, err)
	}
}

// openStream opens a stream with the key of the account.
func (s *keyedServer) openStream(t *testing.T) (*websocket.Conn, weak.Pointer[stream]) {
	t.Helper()
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(hs.URL, "http")+"/v1/stream",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + s.accountKey.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	var held weak.Pointer[stream]
	await(t, "the stream", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for st := range s.streams {
			held = weak.Make(st)
		}
		return held.Value() != nil
	})
	return conn, held
}

// TestEndedStreamIsForgotten: a key that stays does not hold the streams that
// it had.
func TestEndedStreamIsForgotten(t *testing.T) {
	conn, held := newKeyedServer(t).openStream(t)
	_ = conn.CloseNow()
	await(t, "the end of the stream, and nothing that holds it", func() bool {
		runtime.GC()
		return held.Value() == nil
	})
}

func await(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}
