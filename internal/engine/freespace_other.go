//go:build !(darwin || linux || windows)

package engine

// Elsewhere the engine does not know the free space of a disk.
func freeSpace(string) (uint64, bool) { return 0, false }
