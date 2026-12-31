package allocator

import (
	"context"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// refreshSource asks s once and reports whether what it found changed. A
// failure keeps what s found last, and is logged and counted once while
// its text stays the same, as a refused reload is.
func (a *Allocator) refreshSource(ctx context.Context, s *sourceState) bool {
	found, err := a.askSource(ctx, s)
	return a.takeAnswer(ctx, s, found, err)
}

// setShowGone has a draw what has gone for keep, as web.ui.show_gone says it.
func setShowGone(a *Allocator, keep time.Duration) {
	d := model.Duration(keep)
	a.ui.Store(&model.UIConfig{ShowGone: &d})
}
