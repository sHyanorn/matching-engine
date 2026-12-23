package engine

import "syscall"

// freeSpace returns how many bytes the process may still write to the disk of
// dir. Statfs counts them in units of Frsize. On some file systems, such as
// virtiofs, Bsize is another number.
func freeSpace(dir string) (uint64, bool) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, false
	}
	return s.Bavail * uint64(s.Frsize), true
}
