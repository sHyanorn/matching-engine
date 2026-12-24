//go:build !linux

package engine

// startWrites does nothing: the fsyncs write what the logs hold.
func startWrites(logFile) error { return nil }
