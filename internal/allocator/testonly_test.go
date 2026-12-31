package allocator

import (
	"context"
)

// refreshSource asks s once and reports whether what it found changed. A
// failure keeps what s found last, and is logged and counted once while
// its text stays the same, as a refused reload is.
func (a *Allocator) refreshSource(ctx context.Context, s *sourceState) bool {
	found, err := a.askSource(ctx, s)
	return a.takeAnswer(ctx, s, found, err)
}
