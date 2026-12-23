package fetch

import (
	"math"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// idleConnShare is the part of the process's open files that the idle
// connections may take, those of every pool together: one in so many.
const idleConnShare = 4

// openFilesLimit is how many files the process may have open, connections
// among them, and 0 where the system does not say. It is set where the system
// does (openfiles_unix.go), and by a test.
var openFilesLimit = hook.New(func() uint64 { return 0 })

// SetIdleConns has the pools keep most idle connections together, whatever
// the process may open, until restore is called. It is for tests.
func SetIdleConns(most int) (restore func()) {
	return openFilesLimit.Set(func() uint64 { return uint64(most) * idleConnShare }) //nolint:gosec // a test's small number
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
// gets a new one at its next scrape. The other three quarters are for the
// requests in flight, the exporter's own listeners, clients and files, and
// the connections that have limits of their own (sql, ssh and mqtt).
func maxIdleConns(limit uint64) int {
	if limit == 0 {
		return 0
	}
	return int(min(max(limit/idleConnShare, 1), math.MaxInt32)) //nolint:gosec // bounded by MaxInt32
}
