//go:build unix

package app

import (
	"os"

	"golang.org/x/sys/unix"
)

// tryLockInstanceFile takes a non-blocking exclusive advisory lock on path.
// It returns (release, true, nil) on success, (nil, false, nil) if another
// process already holds the lock, or (nil, false, err) on I/O failure.
func tryLockInstanceFile(path string) (func(), bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, false, err
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if err == unix.EWOULDBLOCK || err == unix.EAGAIN {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}, true, nil
}
