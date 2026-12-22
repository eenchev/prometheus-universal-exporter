package fetch

import (
	"math"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// idleConnShare is the part of the process's open files that the idle
// connections of one pool may take: one in so many.
const idleConnShare = 4

// openFilesLimit is how many files the process may have open, connections
// among them, and 0 where the system does not say. It is set where the system
// does (openfiles_unix.go), and by a test.
var openFilesLimit = hook.New(func() uint64 { return 0 })

// maxIdleConns is how many idle connections a pool may keep, to all of its
// targets together, for a process that may have limit files open; 0 is no
// bound, for a limit that is not known.
//
// An idle connection is kept for transportIdleConnTimeout, which is longer
// than most targets' interval. So with many targets each of them holds one all
// the time. Without a bound, a process with more targets than files it may
// open had none left, and then more than its scrapes failed. It could not
// accept a connection either, so its /health and its pages stopped answering.
// Past the bound the connection idle for the longest is closed, and its target
// gets a new one at its next scrape. A quarter leaves room for the pools of
// other settings, the requests in flight and the exporter's own clients.
func maxIdleConns(limit uint64) int {
	if limit == 0 {
		return 0
	}
	return int(min(max(limit/idleConnShare, 1), math.MaxInt32)) //nolint:gosec // bounded by MaxInt32
}
