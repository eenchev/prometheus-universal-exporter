package allocator

import (
	"net/http"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// The allocator's pages follow web.ui of the configuration it serves, as the
// exporters' do, so one change switches the pages of all of them. The
// allocator reads enabled, status_refresh and show_gone; debug is the
// exporters'. A change is applied with the input files, at the next
// --config.watch-interval, and moves no target.

// followUI takes web.ui of in, the inputs just put in force; nil has none.
func (a *Allocator) followUI(in *Inputs) {
	ui := &model.UIConfig{}
	if in != nil && in.Config != nil {
		ui = &in.Config.Web.UI
	}
	if before := a.ui.Swap(ui); before != nil && before.On() != ui.On() {
		a.logger.Info("web pages", "pages", ui.On())
	}
}

// uiPage serves page while web.ui serves the pages, and answers 404, as any
// path the allocator does not serve, while it does not. The API, the status
// as JSON among it, and /metrics are no pages.
func (a *Allocator) uiPage(page http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.ui.Load().On() {
			http.NotFound(w, r)
			return
		}
		page(w, r)
	}
}

// refreshControl is the refresh controls of a page asked for with query, the
// value of ?refresh=: without one, web.ui.status_refresh.
func (a *Allocator) refreshControl(query string) pagekit.RefreshControl {
	interval, _ := pagekit.RefreshOf(a.ui.Load().StatusRefresh)
	return pagekit.NewRefreshControl(interval, query)
}
