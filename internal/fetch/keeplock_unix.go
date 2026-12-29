//go:build darwin || linux

package fetch

import (
	"errors"
	"os"
	"syscall"
)

// flock(2), which the kernel lets go of when the process ends, however it does.
func init() {
	tryLockFile.Set(func(f *os.File) (bool, error) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) // #nosec G115 -- a file descriptor
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
			return false, nil
		}
		return err == nil, err
	})
}
