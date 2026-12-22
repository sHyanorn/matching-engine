package api

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

// TestMetricsRequestsBounded: while maxScrapes /metrics requests are being
// answered one more gets 503, so that they open no more files than the
// engine has to spare, and a later one is served again.
func TestMetricsRequestsBounded(t *testing.T) {
	eng, err := engine.New(engine.Config{Symbols: []string{"A"}, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := eng.Close(); err != nil {
			t.Error(err)
		}
	}()
	s := New(eng, Options{})
	entered, release := make(chan struct{}, maxScrapes+1), make(chan struct{})
	s.metrics.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "test_block", Help: "Blocks."}, func() float64 {
		entered <- struct{}{}
		<-release
		return 0
	}))
	get := func() int {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		return w.Code
	}
	var wg sync.WaitGroup
	for range maxScrapes {
		wg.Go(func() {
			if code := get(); code != http.StatusOK {
				t.Errorf("one of %d requests at once: %d, want 200", maxScrapes, code)
			}
		})
	}
	for range maxScrapes {
		<-entered
	}
	if code := get(); code != http.StatusServiceUnavailable {
		t.Errorf("a request beside %d others: %d, want 503", maxScrapes, code)
	}
	close(release)
	wg.Wait()
	if code := get(); code != http.StatusOK {
		t.Errorf("a later request: %d, want 200", code)
	}
}
