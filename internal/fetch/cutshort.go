package fetch

import (
	"context"
	"sync/atomic"
)

type cutShortKey struct{}

// WithCutShort returns a context whose fetch sets cut when the scrape's
// deadline ended what it read (CutShort).
func WithCutShort(ctx context.Context, cut *atomic.Bool) context.Context {
	return context.WithValue(ctx, cutShortKey{}, cut)
}

// CutShort notes that the answer holds only what came within the scrape's
// deadline, and that a scrape with more time might hold more: a window that
// ended early for the deadline, or a server not waited for any longer. The
// caller of a probe chooses its deadline, so such an answer is not cached for
// a probe that has more time, nor shared with one.
func CutShort(ctx context.Context) {
	if cut, ok := ctx.Value(cutShortKey{}).(*atomic.Bool); ok {
		cut.Store(true)
	}
}
