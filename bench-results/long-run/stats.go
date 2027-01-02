package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var statMu sync.Mutex

func (h *H) stat(kind string, m map[string]any) {
	m["at"], m["kind"], m["active_h"] = time.Now().UTC().Format(time.RFC3339), kind, h.active()/3600
	b, _ := json.Marshal(m)
	statMu.Lock()
	defer statMu.Unlock()
	f, err := os.OpenFile(filepath.Join(h.dir, "stats.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	must(err)
	f.Write(append(b, '\n'))
	f.Close()
}

func (h *H) latency(ms float64) {
	h.latMu.Lock()
	h.lat = append(h.lat, ms)
	h.latMu.Unlock()
}

func (h *H) stats(every float64) {
	for range time.Tick(time.Duration(every * float64(time.Second))) {
		if h.up.Load() {
			h.sample()
		}
	}
}

func (h *H) sample() {
	h.latMu.Lock()
	l := h.lat
	h.lat = nil
	h.latMu.Unlock()
	sort.Float64s(l)
	q := func(p float64) float64 {
		if len(l) == 0 {
			return 0
		}
		return l[min(len(l)-1, int(p*float64(len(l))))]
	}
	m := map[string]any{"answers": len(l), "p50_ms": q(.5), "p99_ms": q(.99), "p999_ms": q(.999), "max_ms": q(1)}
	pid := h.proc.Process.Pid
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, s := range strings.Split(string(b), "\n") {
			for _, k := range []string{"VmRSS:", "VmHWM:"} {
				if strings.HasPrefix(s, k) {
					n, _ := strconv.Atoi(strings.Fields(s)[1])
					m[strings.ToLower(k[2:5])+"_mb"] = n / 1024
				}
			}
		}
	}
	if e, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err == nil {
		m["files"] = len(e)
	}
	c := http.Client{Timeout: 10 * time.Second}
	if r, err := c.Get("http://" + h.addr() + "/metrics"); err == nil {
		sc := bufio.NewScanner(r.Body)
		sc.Buffer(nil, 1<<20)
		open := 0.0
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) != 2 {
				continue
			}
			v, _ := strconv.ParseFloat(f[1], 64)
			switch {
			case f[0] == "go_goroutines":
				m["goroutines"] = v
			case f[0] == "go_memstats_heap_alloc_bytes":
				m["heap_mb"] = int(v / 1e6)
			case f[0] == "go_memstats_heap_inuse_bytes":
				m["heap_inuse_mb"] = int(v / 1e6)
			case f[0] == "matching_engine_client_ids":
				m["client_ids"] = v
			case f[0] == "matching_engine_data_dir_bytes":
				m["data_metric_mb"] = v / 1e6
			case f[0] == "matching_engine_clock_steps_total" && v > 0:
				m["clock_steps"] = v
			case strings.HasPrefix(f[0], "matching_engine_open_orders"):
				open += v
			case strings.HasPrefix(f[0], "matching_engine_log_failed"), strings.HasPrefix(f[0], "matching_engine_snapshot_failed"), strings.HasPrefix(f[0], "matching_engine_removal_failed"):
				if v != 0 {
					m["failed"] = f[0]
				}
			}
		}
		m["open_orders"] = open
		r.Body.Close()
	}
	sizes := map[string]float64{}
	n := 0
	filepath.WalkDir(filepath.Join(h.dir, "data"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if i, err := d.Info(); err == nil {
			ext := filepath.Ext(p)
			if ext == "" {
				ext = d.Name()
			}
			sizes[ext] += float64(i.Size()) / 1e6
			sizes["all"] += float64(i.Size()) / 1e6
			n++
		}
		return nil
	})
	m["disk_mb"], m["disk_files"] = sizes, n
	m["since_start_s"] = time.Since(h.lastStart).Seconds()
	h.stat("sample", m)
}
