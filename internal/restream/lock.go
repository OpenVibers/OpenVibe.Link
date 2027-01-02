package restream

import (
	"os"
	"path/filepath"
)

// LockWaits, when set (a test only), is called when the lock at path is held elsewhere, just before Lock waits for
// it.
var LockWaits func(path string)

// Lock takes the lock file at path for this caller alone, waiting while another holds it: another process, or
// another caller in this one (each call opens the file itself). The system lets go when the holder's process ends,
// however it ends, so none is ever left behind.
func Lock(path string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if !tryLock(f) {
		if LockWaits != nil {
			LockWaits(path)
		}
		if err := waitLock(f); err != nil {
			f.Close()
			return nil, err
		}
	}
	return func() { f.Close() }, nil
}

// TryLock is Lock without the wait: ok is false, and nothing is held, when another caller (in any process) holds it.
func TryLock(path string) (unlock func(), ok bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if !tryLock(f) {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}
