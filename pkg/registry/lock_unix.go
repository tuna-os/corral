//go:build unix

package registry

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// lockDir takes an exclusive flock on dir/.registry.lock, as pkg/config does
// for its file, so read-modify-write spans in different corral processes
// serialize. The lock is released when the returned func runs, or when the
// process exits.
func lockDir(dir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(dir, ".registry.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	fd := int(f.Fd())
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	// Closing the only descriptor of the open file releases the lock.
	return func() { _ = f.Close() }, nil
}
