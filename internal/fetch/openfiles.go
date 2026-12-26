package fetch

import (
	"math"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// idleConnShare is the part of the process's open files that the idle
// connections may take, those of every pool together: one in so many.
const idleConnShare = 4

// socketShare is the part of the process's open files that all connections
// to targets may take, the idle ones among them: one in so many.
const socketShare = 2

// openFilesLimit is how many files the process may have open, connections
// among them, and 0 where the system does not say. It is set where the system
// does (openfiles_unix.go), and by a test.
var openFilesLimit = hook.New(func() uint64 { return 0 })

// SetIdleConns has the pools keep most idle connections together, whatever
// the process may open, until restore is called. It is for tests.
// The connections in use have no bound then.
func SetIdleConns(most int) (restore func()) {
	files := openFilesLimit.Set(func() uint64 { return uint64(most) * idleConnShare }) //nolint:gosec // a test's small number
	unbounded := SetSockets(0)
	return func() {
		unbounded()
		files()
	}
}

// maxIdleConns is how many idle connections the pools may keep, all of them
// together (idlebudget.go), for a process that may have limit files open; 0
// is no bound, for a limit that is not known.
//
// An idle connection is kept for a minute and a half or more, which is longer
// than most targets' interval. So with many targets each of them holds one all
// the time. Without a bound, a process with more targets than files it may
// open had none left, and then more than its scrapes failed. It could not
// accept a connection either, so its /health and its pages stopped answering.
// Past the bound the connection idle for the longest is closed, and its target
// gets a new one at its next scrape.
func maxIdleConns(limit uint64) int {
	if limit == 0 {
		return 0
	}
	return int(min(max(limit/idleConnShare, 1), math.MaxInt32)) //nolint:gosec // bounded by MaxInt32
}

// maxSockets is how many connections to targets may be open at once, those
// being made, in use and idle together (socketbudget.go), for a process that
// may have limit files open; 0 is no bound, for a limit that is not known.
//
// The other half is what the exporter needs besides: each probe comes in on a
// connection of its own, and there are the files it reads, the Python
// workers' pipes, and its connection to its allocator.
func maxSockets(limit uint64) int {
	if limit == 0 {
		return 0
	}
	return int(min(max(limit/socketShare, 1), math.MaxInt32)) //nolint:gosec // bounded by MaxInt32
}
