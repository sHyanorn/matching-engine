//go:build !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package engine

// Elsewhere the engine knows no limit on open files.
func openFileLimit() (uint64, bool) { return 0, false }
