//go:build !linux

package engine

import "os"

// onDisk does not look: after its disk has failed, a machine with this
// system must be restarted before the engine (D121).
func onDisk(*os.File) (bool, error) { return true, nil }
