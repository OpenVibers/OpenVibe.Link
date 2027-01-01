//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// lockFile takes f for this process alone, without waiting; the system lets go when the process ends, however it ends.
func lockFile(f *os.File) bool {
	var o windows.Overlapped
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &o) == nil
}
