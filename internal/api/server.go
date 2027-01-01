// Package api serves the engine over HTTP and WebSocket, as described in
// docs/API.md.
package api

import (
	"context"
	_ "embed" // for pageHTML
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// Options configures a Server.
type Options struct {
	// Keys are the keys that may place, amend, cancel and look up orders (D060).
	// Without them every such request is refused.
	Keys *auth.Keys
	// SubscriberBuffer is the capacity of each WebSocket channel's engine
	// subscription (default: the engine's, 1024). A client that falls this
	// many updates behind is disconnected.
	SubscriberBuffer int
	// WriteTimeout bounds writing one WebSocket message (default 10s); a
	// client that takes longer is disconnected as a slow consumer.
	WriteTimeout time.Duration
	// Logger receives connection-level logs (default: discarded).
	Logger *slog.Logger
	// FsyncTimes, if set, is served on /metrics; the engine feeds it.
	FsyncTimes *FsyncTimes
	// Version is the engine's, for /metrics.
	Version string
}

// Server holds the HTTP handlers. Its methods are safe for concurrent use.
type Server struct {
	eng      *engine.Engine
	opts     Options
	mux      *http.ServeMux
	metrics  *metrics
	stopping atomic.Bool
	stop     context.Context // ends when stopping is set
	endStop  context.CancelFunc

	mu      sync.Mutex
	streams map[*stream]struct{}
	wg      sync.WaitGroup // running stream handlers
}

const defaultWriteTimeout = 10 * time.Second

// maxScrapes is how many /metrics requests are answered at once; more get
// 503. Each opens a file under /proc, one at a time, and lists the data
// directory, so that these stay within the files the engine counts to spare
// beside those of the symbols and the connections (D072).
const maxScrapes = 4

// New returns a Server for eng.
func New(eng *engine.Engine, opts Options) *Server {
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = defaultWriteTimeout
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	s := &Server{
		eng:     eng,
		opts:    opts,
		mux:     http.NewServeMux(),
		metrics: newMetrics(eng, opts.FsyncTimes, opts.Version),
		streams: make(map[*stream]struct{}),
	}
	s.stop, s.endStop = context.WithCancel(context.Background())
	for _, r := range s.accountRoutes() {
		s.handle(s.mux, r.pattern, s.authorized((*auth.Keys).Account, r.h))
	}
	s.handle(s.mux, "GET /v1/books/{symbol}", s.getBook)
	s.handle(s.mux, "GET /v1/trades/{symbol}", s.getTrades)
	s.handle(s.mux, "GET /healthz", s.health)
	s.mux.Handle("GET /metrics", promhttp.HandlerFor(s.metrics.reg, promhttp.HandlerOpts{MaxRequestsInFlight: maxScrapes}))
	s.mux.HandleFunc("GET /v1/stream", s.stream) // long-lived: not timed
	s.mux.HandleFunc("GET /{$}", page(eng.Symbols()[0]))
	return s
}

// keyedHandler serves a route that needs a key. It gets the key's pass, and has
// to refuse the request if the key is removed while it reads it or waits. What
// changes something does so with use. TestRoutesRefuseARemovedKey tries each
// route.
type keyedHandler func(http.ResponseWriter, *http.Request, *auth.Pass)

type keyedRoute struct {
	pattern string
	h       keyedHandler
}

// accountRoutes are the routes that need a key of an account. The stream does
// not need one, and takes it in its handshake (streamPass).
func (s *Server) accountRoutes() []keyedRoute {
	return []keyedRoute{
		{"POST /v1/orders", s.placeOrder},
		{"GET /v1/orders", s.listOrders},
		{"PATCH /v1/orders/{id}", s.amendOrder},
		{"DELETE /v1/orders/{id}", s.cancelOrder},
		{"GET /v1/orders/{id}", s.getOrder},
	}
}

// Handler returns the handler for every route but the operator's.
func (s *Server) Handler() http.Handler { return withJSONErrors(s.mux) }

// withJSONErrors serves mux, with the replies it makes itself in the error
// shape.
func withJSONErrors(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			w = &muxError{w} // no route: the mux answers 404 or 405 itself
		}
		mux.ServeHTTP(w, r)
	})
}

// muxError turns the mux's plain-text 404 and 405 replies into the error
// shape, keeping headers it set such as Allow.
type muxError struct{ http.ResponseWriter }

func (e *muxError) WriteHeader(code int) {
	errCode := "not_found"
	if code == http.StatusMethodNotAllowed {
		errCode = "method_not_allowed"
	}
	writeError(e.ResponseWriter, code, errCode, strings.ToLower(http.StatusText(code)))
}

func (e *muxError) Write(p []byte) (int, error) { return len(p), nil } // drops the plain-text body

// BeginShutdown makes /healthz answer 503, and new orders, amends, cancels and
// WebSocket connections 503 shutting_down, so a load balancer stops sending
// traffic and nothing is applied whose reply could be lost. It ends the
// requests that wait for a trade. Call it before http.Server.Shutdown: a
// request on a connection that Shutdown closes as idle is then refused rather
// than applied.
func (s *Server) BeginShutdown() {
	s.stopping.Store(true)
	s.endStop()
}

// CloseStreams closes every open WebSocket connection with code 1001 and
// waits for their handlers to finish.
func (s *Server) CloseStreams() {
	s.mu.Lock()
	open := slices.Collect(maps.Keys(s.streams))
	s.mu.Unlock()
	for _, st := range open {
		st.close(shuttingDown)
	}
	s.wg.Wait()
}

// handle registers h on mux for pattern and records its duration by route and
// status code.
func (s *Server) handle(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		h(rec, r)
		s.metrics.latency.WithLabelValues(pattern, strconv.Itoa(rec.code)).Observe(time.Since(start).Seconds())
	})
}

// authorized lets a request through to h only if it presents a configured
// key, as "Authorization: Bearer KEY" with the key in hex, and passes h the
// key's pass, which h asks for again with use. It runs before anything else
// reads the request, so a request without a valid key learns nothing about the
// order it names and takes no order ID. A missing and an unknown key get the
// same answer, and so does one that find has no pass for: the operator's on a
// trading route, and an account's on the operator's (D090). The connection is
// then closed: otherwise net/http reads up to 256 KB of an unread body before
// it answers.
func (s *Server) authorized(find findPass, h keyedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pass, ok := s.pass(r, find)
		if !ok {
			unauthorized(w)
			return
		}
		h(w, r, pass)
	}
}

// findPass is the method of auth.Keys that looks up the keys a route takes.
type findPass func(*auth.Keys, auth.Key) (*auth.Pass, bool)

// pass returns the pass of the key that r presents, and false if it presents
// none or find does not have it.
func (s *Server) pass(r *http.Request, find findPass) (*auth.Pass, bool) {
	key, ok := bearerKey(r)
	if !ok || s.opts.Keys == nil {
		return nil, false
	}
	return find(s.opts.Keys, key)
}

// use reports whether pass still holds, and refuses the request if its key
// has been removed since authorized looked it up. A handler calls it once it
// has read the request, for which the client can take seconds, and
// pass.Done when it has ended (D145).
func use(w http.ResponseWriter, pass *auth.Pass) bool {
	if pass.Use() {
		return true
	}
	unauthorized(w)
	return false
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Connection", "close")
	writeError(w, http.StatusUnauthorized, "unauthorized", "missing or unknown key")
}

// bearerKey returns the key r presents.
func bearerKey(r *http.Request) (auth.Key, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return auth.Key{}, false
	}
	key, err := auth.ParseKey(token)
	return key, err == nil
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the connection.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

type healthBody struct {
	Status         string   `json:"status"`
	LogFailed      []string `json:"log_failed,omitempty"`
	SnapshotFailed []string `json:"snapshot_failed,omitempty"`
	RemovalFailed  []string `json:"removal_failed,omitempty"`
	OrderIDsFailed bool     `json:"order_ids_failed,omitempty"`
	Halted         []string `json:"halted,omitempty"`
}

// health reports shutdown with 503. A symbol whose log failed, whose last
// snapshot failed or that has files a durable snapshot covers left, or
// failing order-ID reservations, make the status "degraded" but keep 200:
// cancels and queries, and the other symbols, still serve (D029, D073). A
// halted symbol is as the operator wants it, so it is named and the status
// stays "ok" (D093).
func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	if s.stopping.Load() {
		writeJSON(w, http.StatusServiceUnavailable, healthBody{Status: "shutting_down"})
		return
	}
	b := healthBody{Status: "ok"}
	for _, sym := range s.eng.Symbols() {
		if s.eng.LogErr(sym) != nil {
			b.LogFailed = append(b.LogFailed, sym)
		}
		if s.eng.SnapshotErr(sym) != nil {
			b.SnapshotFailed = append(b.SnapshotFailed, sym)
		}
		if s.eng.RemovalErr(sym) != nil {
			b.RemovalFailed = append(b.RemovalFailed, sym)
		}
		if s.eng.Halted(sym) {
			b.Halted = append(b.Halted, sym)
		}
	}
	b.OrderIDsFailed = s.eng.ReservationErr() != nil
	if b.LogFailed != nil || b.SnapshotFailed != nil || b.RemovalFailed != nil || b.OrderIDsFailed {
		b.Status = "degraded"
	}
	writeJSON(w, http.StatusOK, b)
}

//go:embed web/index.html
var pageHTML string

// page serves the order book page, which follows one symbol over the
// stream: the one its URL names with ?symbol=, or first, the server's first
// symbol. A symbol holds no character that HTML escapes.
func page(first string) http.HandlerFunc {
	html := strings.Replace(pageHTML, `data-symbol=""`, `data-symbol="`+first+`"`, 1)
	return func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "index.html", time.Time{}, strings.NewReader(html))
	}
}
