//go:build unix

package apikey

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive advisory lock, blocking until it is free.
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- sibling of the key file
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { // #nosec G115 -- file descriptors fit in int
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // #nosec G115 -- file descriptors fit in int
		_ = f.Close()
	}, nil
}

// syncDir flushes a rename to disk. Failure only weakens durability.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil { // #nosec G304 -- the key file's own directory
		_ = d.Sync()
		_ = d.Close()
	}
}
