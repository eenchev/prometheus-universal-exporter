package model

import "time"

// UIConfig is web.ui: the web pages of the exporter and of the target
// allocator, which reads the same configuration. Every setting is read where
// it is used, from the configuration in force, so a reload applies it at
// once and nothing else has to follow it.
type UIConfig struct {
	// Enabled serves the pages; unset means true (On). false answers every
	// page 404 and turns debugging off with them. /probe, the metrics, the
	// static targets, /health, /ready and /-/reload are served either way.
	Enabled *bool `yaml:"enabled"`
	// Debug is how far collectors can be debugged: one of DebugLevels, ""
	// being off.
	Debug string `yaml:"debug"`
	// DebugUntil is when debugging turns itself off, an RFC 3339 time; ""
	// leaves it as Debug says.
	DebugUntil string `yaml:"debug_until"`
	// StatusRefresh is the status pages' auto-refresh when their URL gives
	// none with ?refresh=: off, "" being that too, or 30s to 24h
	// (pagekit.RefreshOf).
	StatusRefresh string `yaml:"status_refresh"`
	// ShowGone is how long the diagram of the target allocator's status page
	// draws an exporter or an allocator instance that has gone; unset for
	// DefaultShowGone. The exporter does not read it.
	ShowGone *Duration `yaml:"show_gone"`
}

// The levels of web.ui.debug, each with what the ones before it have.
const (
	DebugLevelOff       = "off"
	DebugLevelEdit      = "edit"
	DebugLevelFull      = "full"
	DebugLevelDangerous = "dangerous"
)

// DebugLevels are the values of web.ui.debug.
var DebugLevels = []string{DebugLevelOff, DebugLevelEdit, DebugLevelFull, DebugLevelDangerous}

// The default of web.ui.show_gone, and the longest it may be.
const (
	DefaultShowGone = time.Hour
	MaxShowGone     = 24 * time.Hour
)

// On reports whether the pages are served.
func (u UIConfig) On() bool { return u.Enabled == nil || *u.Enabled }

// DebugAt is the level of debugging at now: off with the pages off, and once
// debug_until has passed.
func (u UIConfig) DebugAt(now time.Time) string {
	if !u.On() || u.Debug == "" || u.DebugEnded(now) {
		return DebugLevelOff
	}
	return u.Debug
}

// DebugEnded reports whether debug_until has passed at now. One that is no
// time, which a loaded configuration never has, has.
func (u UIConfig) DebugEnded(now time.Time) bool {
	if u.DebugUntil == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339, u.DebugUntil)
	return err != nil || !now.Before(until)
}

// GoneFor is how long the allocator's diagram draws what has gone.
func (u UIConfig) GoneFor() time.Duration {
	if u.ShowGone == nil {
		return DefaultShowGone
	}
	return time.Duration(*u.ShowGone)
}
