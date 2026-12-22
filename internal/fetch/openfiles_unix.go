//go:build unix

package fetch

import "syscall"

// The soft limit, which Go raises to the hard one as the process starts.
func init() {
	openFilesLimit.Set(func() uint64 {
		var limit syscall.Rlimit
		if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
			return 0
		}
		return uint64(limit.Cur) //nolint:gosec,unconvert // its type differs between systems, and it is never negative
	})
}
