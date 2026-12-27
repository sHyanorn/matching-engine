package api

import (
	"math"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

// metrics are the Prometheus metrics of docs/API.md, in a registry of
// their own. Labels take only configured symbols, never client input.
type metrics struct {
	reg      *prometheus.Registry
	symbols  map[string]*symbolCounters // of the configured symbols
	latency  *prometheus.HistogramVec
	streams  prometheus.Gauge
	wsClosed *prometheus.CounterVec
}

// symbolCounters are one symbol's series of the orders, amends, cancels and
// trades counters, resolved once so that counting a command looks up no
// labels. orders, amends and cancels are indexed by outcome.
type symbolCounters struct {
	orders, amends, cancels [failed + 1]prometheus.Counter
	trades                  prometheus.Counter
}

// durationBuckets are the buckets of every duration histogram: 50µs to
// about 1.6s.
var durationBuckets = prometheus.ExponentialBuckets(0.00005, 2, 16)

func newMetrics(eng *engine.Engine, fsync *FsyncTimes, version string) *metrics {
	orders := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "matching_engine_orders_total", Help: "New orders by outcome.",
	}, []string{"symbol", "result"})
	amends := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "matching_engine_amends_total", Help: "Amends of orders by outcome.",
	}, []string{"symbol", "result"})
	cancels := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "matching_engine_cancels_total", Help: "Cancel requests by outcome.",
	}, []string{"symbol", "result"})
	trades := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "matching_engine_trades_total", Help: "Executions.",
	}, []string{"symbol"})
	m := &metrics{
		reg:     prometheus.NewRegistry(),
		symbols: make(map[string]*symbolCounters),
		latency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "matching_engine_http_request_duration_seconds", Help: "HTTP request handling time.",
			Buckets: durationBuckets,
		}, []string{"route", "code"}),
		streams: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "matching_engine_ws_connections", Help: "Open WebSocket connections.",
		}),
		wsClosed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "matching_engine_ws_disconnects_total", Help: "Closed WebSocket connections by cause.",
		}, []string{"reason"}),
	}
	m.reg.MustRegister(orders, amends, cancels, trades, m.latency, m.streams, m.wsClosed,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "matching_engine_order_ids_failed", Help: "1 while reserving order IDs fails; new orders then fail.",
	}, func() float64 {
		if eng.ReservationErr() != nil {
			return 1
		}
		return 0
	}))
	m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "matching_engine_build_info", Help: "1, labeled with the engine's version.",
		ConstLabels: prometheus.Labels{"version": version},
	}, func() float64 { return 1 }))
	// Read once: process_start_time_seconds moves with each change of the
	// system clock, and would look like a restart (D085).
	started := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "matching_engine_start_time_seconds", Help: "Unix time at which the engine started, as its clock was then.",
	})
	started.Set(float64(time.Now().UnixMilli()) / 1000)
	m.reg.MustRegister(started, prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "matching_engine_data_dir_bytes", Help: "Size of the files in the data directory.",
	}, func() float64 {
		n, err := eng.DataBytes()
		if err != nil {
			return math.NaN()
		}
		return float64(n)
	}), prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "matching_engine_client_ids", Help: "client_ids that name an order.",
	}, func() float64 { return float64(eng.ClientIDCount()) }), prometheus.NewCounterFunc(prometheus.CounterOpts{
		Name: "matching_engine_clock_steps_total", Help: "Times the system clock moved by more than two seconds against the time that passed.",
	}, func() float64 { return float64(eng.ClockSteps()) }))
	for _, c := range closeCauses {
		m.wsClosed.WithLabelValues(c.label)
	}
	if fsync != nil {
		m.reg.MustRegister(fsync.h)
		for _, s := range eng.Symbols() {
			fsync.h.WithLabelValues(s)
		}
	}
	for _, s := range eng.Symbols() {
		// Every series exists from the start, at 0.
		c := &symbolCounters{trades: trades.WithLabelValues(s)}
		for out, r := range orderLabels {
			c.orders[out] = orders.WithLabelValues(s, r)
		}
		for out, r := range amendLabels {
			c.amends[out] = amends.WithLabelValues(s, r)
		}
		for out, r := range cancelLabels {
			c.cancels[out] = cancels.WithLabelValues(s, r)
		}
		m.symbols[s] = c
		m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "matching_engine_queue_length", Help: "Requests waiting in a symbol's queue.",
			ConstLabels: prometheus.Labels{"symbol": s},
		}, func() float64 {
			n, _ := eng.QueueLen(s)
			return float64(n)
		}), prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "matching_engine_open_orders", Help: "Orders resting in a symbol's book.",
			ConstLabels: prometheus.Labels{"symbol": s},
		}, func() float64 { return float64(eng.OpenOrderCount(s)) }), prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "matching_engine_log_failed", Help: "1 once a symbol's command log has failed; it then accepts no commands.",
			ConstLabels: prometheus.Labels{"symbol": s},
		}, func() float64 {
			if eng.LogErr(s) != nil {
				return 1
			}
			return 0
		}), prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "matching_engine_snapshot_failed", Help: "1 while a symbol's last snapshot has failed; its segments are kept until one succeeds.",
			ConstLabels: prometheus.Labels{"symbol": s},
		}, func() float64 {
			if eng.SnapshotErr(s) != nil {
				return 1
			}
			return 0
		}), prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "matching_engine_removal_failed", Help: "1 while the files a symbol's last snapshot covers could not be removed; the next start removes them.",
			ConstLabels: prometheus.Labels{"symbol": s},
		}, func() float64 {
			if eng.RemovalErr(s) != nil {
				return 1
			}
			return 0
		}))
	}
	return m
}

// FsyncTimes is a histogram of how long the fsyncs of each symbol's command
// log take. Pass its Observe as engine.Config.OnSync and the FsyncTimes as
// Options.FsyncTimes, and /metrics serves it.
type FsyncTimes struct{ h *prometheus.HistogramVec }

// NewFsyncTimes returns an empty FsyncTimes.
func NewFsyncTimes() *FsyncTimes {
	return &FsyncTimes{h: prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "matching_engine_log_fsync_duration_seconds", Help: "Time to fsync a symbol's command log.",
		Buckets: durationBuckets,
	}, []string{"symbol"})}
}

// Observe records one fsync of symbol's log. It is safe for concurrent use.
func (f *FsyncTimes) Observe(symbol string, took time.Duration) {
	f.h.WithLabelValues(symbol).Observe(took.Seconds())
}
