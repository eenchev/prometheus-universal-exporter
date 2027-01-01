package exporter

import (
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// The status page refreshes itself as a Grafana dashboard does: a Refresh
// button, and an auto-refresh of Off or one of Grafana's intervals. The page
// fetches its own content section again (?format=fragment) and swaps it in.
// So one template renders both the page and a refresh. The fetch is
// same-origin, so the exporter's Basic Auth and its cross-site refusal pass
// it as they pass the page. The chosen interval is kept in the URL
// (?refresh=30s), so a bookmark or a shared link keeps it. Without it the
// page uses web.ui.status_refresh, off by default.

// statusRefreshControl is the page's refresh controls (pagekit).
type statusRefreshControl = pagekit.RefreshControl

// statusRefreshControlFor is the controls of a page asked for with query,
// the value of ?refresh=: one that is no auto-refresh is ignored, as a
// mistyped link still shows the page, and the configuration's applies.
func (s *Server) statusRefreshControlFor(query string) statusRefreshControl {
	// Checked when the configuration loaded; left out, it is 0, off.
	interval, _ := pagekit.RefreshOf(s.ui().StatusRefresh)
	return pagekit.NewRefreshControl(interval, query)
}
