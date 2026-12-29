//go:build !select_request_types || request_type_http || request_type_grpc

package config

import (
	"sync/atomic"
	"testing"
)

// countTargetChecks counts, until the test or the benchmark ends, the
// checks of a static target file against a configuration
// (targetsValidatedHook).
func countTargetChecks(tb testing.TB) *atomic.Int64 {
	tb.Helper()
	var count atomic.Int64
	hook := func() { count.Add(1) }
	tb.Cleanup(targetsValidatedHook.Set(hook))
	return &count
}
