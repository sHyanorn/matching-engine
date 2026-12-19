//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package engine

import "syscall"

// openFileLimit returns how many files the process may hold open.
func openFileLimit() (uint64, bool) {
	var l syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &l); err != nil {
		return 0, false
	}
	return uint64(l.Cur), true //nolint:unconvert // Cur is an int64 on FreeBSD and DragonFly
}
