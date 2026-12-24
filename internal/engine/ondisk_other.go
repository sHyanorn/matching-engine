//go:build !linux

package engine

import "os"

// onDisk does not look: after a disk has failed on this system, the operator
// starts on a copy (D121).
func onDisk(*os.File) (bool, error) { return true, nil }
