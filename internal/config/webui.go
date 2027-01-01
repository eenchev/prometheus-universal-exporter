package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// validateWebUI checks web.ui. A debug_until that has passed is no mistake: an exporter that restarts
// after it starts with debugging off.
func validateWebUI(u *model.UIConfig) error {
	var errs []error
	if u.Debug != "" && !slices.Contains(model.DebugLevels, u.Debug) {
		errs = append(errs, fmt.Errorf("web.ui.debug is %q; want one of %s, in lower case", u.Debug, strings.Join(model.DebugLevels, ", ")))
	}
	if u.DebugUntil != "" {
		if _, err := time.Parse(time.RFC3339, u.DebugUntil); err != nil {
			errs = append(errs, fmt.Errorf("web.ui.debug_until is %q; want a date, a time and a time zone, such as 2027-01-02T18:00:00Z or 2027-01-02T18:00:00+02:00", u.DebugUntil))
		}
	}
	if u.StatusRefresh != "" {
		if _, ok := pagekit.RefreshOf(u.StatusRefresh); !ok {
			errs = append(errs, fmt.Errorf("web.ui.status_refresh is %q; want off or a duration in whole seconds from 30s to 24h, such as 30s or 5m", u.StatusRefresh))
		}
	}
	if gone := u.GoneFor(); gone < 0 || gone > model.MaxShowGone {
		errs = append(errs, fmt.Errorf("web.ui.show_gone is %s; want 0 to 24h", gone))
	}
	return errors.Join(errs...)
}
