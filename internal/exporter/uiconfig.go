package exporter

import (
	"net/http"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// web.ui of the configuration switches the pages, sets how far collectors
// can be debugged and how often the status page refreshes itself. Nothing is
// kept of it here: each request asks the configuration in force, so a reload
// applies it at once, and one that changes nothing else is followed by
// nothing else. What the pages show (the recent probes, the static targets'
// last scrapes, the chains) is kept with the pages off too, so they have it
// when they are switched on.
//
// The one thing kept is whether debug: dangerous may be in force. It lets
// whoever opens the page run code on the server, so a change of the
// configuration must not bring it to an exporter that runs: it takes a
// restart. An exporter that started with it keeps it until a reload takes it
// out, or until debug_until; from then on dangerous gives full.

// dangerousGate is whether web.ui.debug: dangerous may be in force.
type dangerousGate struct {
	// open is set by the first configuration of the exporter alone: the one
	// it starts with or, in allocator mode without a cached bundle, the
	// first bundle.
	open atomic.Bool
	// decided says that configuration has been seen, and last is the web.ui
	// followed last. Only followUI uses them: at the start, and then under
	// the lock that serializes reloads.
	decided bool
	last    model.UIConfig
}

// ui is web.ui of the configuration in force.
func (s *Server) ui() model.UIConfig { return s.manager.Get().Web.UI }

// debugLevel is the level of debugging in force now.
func (s *Server) debugLevel() DebugLevel {
	level := debugLevelOf(s.ui().DebugAt(time.Now()))
	if level == DebugDangerous && !s.dangerous.open.Load() {
		return DebugFull
	}
	return level
}

// followUI decides, for a configuration just put in force, whether its debug
// level may be dangerous, and logs what changed of the pages and the level.
func (s *Server) followUI() {
	if s.manager.Awaiting() {
		return
	}
	now, ui, g := time.Now(), s.ui(), &s.dangerous
	level := func(ui model.UIConfig) DebugLevel {
		if level := debugLevelOf(ui.DebugAt(now)); level != DebugDangerous || g.open.Load() {
			return level
		}
		return DebugFull
	}
	wanted := ui.DebugAt(now) == model.DebugLevelDangerous
	before, last := level(g.last), g.last
	if !g.decided {
		g.decided = true
		g.open.Store(wanted)
	} else if !wanted || before != DebugDangerous {
		g.open.Store(false)
	}
	g.last = ui
	after := level(ui)
	if after != before || ui.On() != last.On() {
		s.logger.Info("web pages and debugging", "pages", ui.On(), "debug", after.String(), "debug_until", ui.DebugUntil)
	}
	switch {
	case after == DebugDangerous && before != DebugDangerous:
		s.logger.Warn(DebugDangerousWarning)
	case after != DebugDangerous && wanted && !reflect.DeepEqual(ui, last):
		s.logger.Warn("web.ui.debug: dangerous was set by a reload, which gives full instead: dangerous takes effect only in an exporter that starts with it")
	}
}

// uiPage serves page while web.ui serves the pages, and answers 404, as any
// path the exporter does not serve, while it does not.
func (s *Server) uiPage(page http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.ui().On() {
			http.NotFound(w, r)
			return
		}
		page(w, r)
	}
}

// debugTool is uiPage for the paths of the debug tools, which are there
// while debugging is on.
func (s *Server) debugTool(tool http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.debugLevel() == DebugOff {
			http.NotFound(w, r)
			return
		}
		tool(w, r)
	}
}
