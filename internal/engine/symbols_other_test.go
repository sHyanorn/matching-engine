//go:build !unix

package engine_test

// cpuSeconds and rssBytes are measured on Unix only.
func cpuSeconds() float64 { return 0 }
func rssBytes() uint64    { return 0 }
