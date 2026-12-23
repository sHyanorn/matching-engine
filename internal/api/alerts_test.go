package api_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestStateMetrics: /metrics says how many orders rest on each symbol, how
// many client_ids name an order, how large the data directory is, and when
// the engine started, which stays as it is from one scrape to the next.
func TestStateMetrics(t *testing.T) {
	before := time.Now()
	env := newEnv(t, envConfig{})
	const start = "matching_engine_start_time_seconds"
	started := env.metrics(t).value(start)
	if lo, hi := float64(before.Unix()), float64(time.Now().Unix()+1); started < lo || started > hi {
		t.Errorf("started at %v, want from %v to %v", started, lo, hi)
	}
	var ids []uint64
	for i := range 3 {
		ids = append(ids, env.place(t, limitOrder("buy", int64(100+i), 1).with("client_id", fmt.Sprint("c-", i))).Order.OrderID)
	}
	env.cancel(t, ids[0])
	open := func(symbol string) float64 {
		return env.metrics(t).value("matching_engine_open_orders", "symbol", symbol)
	}
	for deadline := time.Now().Add(waitFor); open(btc) != 2 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond) // the count follows the answer
	}
	if b, e := open(btc), open(eth); b != 2 || e != 0 {
		t.Errorf("open orders %v and %v, want 2 and 0", b, e)
	}
	m := env.metrics(t)
	if n := m.value("matching_engine_client_ids"); n != 3 {
		t.Errorf("client_ids %v, want 3, the canceled order's too", n)
	}
	var size int64
	entries, err := os.ReadDir(env.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, err := os.Stat(filepath.Join(env.dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		size += info.Size()
	}
	if n := m.value("matching_engine_data_dir_bytes"); size == 0 || n != float64(size) {
		t.Errorf("data directory %v bytes, its files hold %d", n, size)
	}
	if again := m.value(start); again != started {
		t.Errorf("started at %v, and later at %v", started, again)
	}
	if n := m.value("matching_engine_clock_steps_total"); n != 0 {
		t.Errorf("clock steps %v, want 0", n)
	}
}

// TestAlertsNameMetricsServed: every metric the alert rules name is on
// /metrics, with the labels they ask for. promtool checks the rules
// themselves, in CI.
func TestAlertsNameMetricsServed(t *testing.T) {
	rules, err := os.ReadFile(filepath.Join("..", "..", "docs", "prometheus", "alerts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	env := newEnv(t, envConfig{})
	env.place(t, limitOrder("buy", 100, 1)) // the latency has no series before the first request
	served := string(env.do(t, http.MethodGet, "/metrics", "").body)
	found := map[string]bool{}
	for _, m := range regexp.MustCompile(`\b((?:matching_engine|process|go)_\w+)(?:\{([^}]*)\})?`).FindAllStringSubmatch(string(rules), -1) {
		name := m[1]
		found[name] = true
		if strings.HasPrefix(name, "process_") && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
			continue
		}
		var labels []string
		for label := range strings.SplitSeq(m[2], ",") {
			if label = strings.TrimSpace(label); label != "" && !strings.HasPrefix(label, "job=") { // job is Prometheus's
				labels = append(labels, label)
			}
		}
		ok := false
		for line := range strings.Lines(served) {
			rest, is := strings.CutPrefix(line, name)
			is = is && (rest[0] == '{' || rest[0] == ' ')
			for _, l := range labels {
				is = is && strings.Contains(rest, l)
			}
			ok = ok || is
		}
		if !ok {
			t.Errorf("the alerts ask for %s, which /metrics does not have", m[0])
		}
	}
	if len(found) < 8 {
		t.Errorf("the alerts name only the metrics %v", found)
	}
}
