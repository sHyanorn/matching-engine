package engine

import (
	"runtime"
	"testing"
)

// BenchmarkAccountHeld measures what a symbol keeps for an account that has
// no order open there and once had (D131).
func BenchmarkAccountHeld(b *testing.B) {
	const accounts = 1_000_000
	for b.Loop() {
		t := newOrderTracker("A", 1, 0)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for a := range Account(accounts) {
			t.list(a).place = Place{1, 1, 1}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc)/accounts, "bytes/account")
		runtime.KeepAlive(t)
	}
}
