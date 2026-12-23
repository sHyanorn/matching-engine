package engine

import "golang.org/x/sys/windows"

// freeSpace returns how many bytes the process may still write to the disk of
// dir.
func freeSpace(dir string) (uint64, bool) {
	var free uint64
	path, err := windows.UTF16PtrFromString(dir)
	if err == nil {
		err = windows.GetDiskFreeSpaceEx(path, &free, nil, nil)
	}
	return free, err == nil
}
