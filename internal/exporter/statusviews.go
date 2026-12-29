package exporter

import (
	"net/url"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// The status page's views, ?view=<name>: what a kind of collector has to show
// of its own, each a page that the sidebar links under Insights while the
// configuration in force has such a collector. They are the status page with
// other content, so they refresh and answer as it does. In allocator mode an
// exporter has a share of them alone: the allocator's leader has the pages,
// for every exporter (viewparts.go), and this one's say where they are.

// statusView is what the view asked for shows: a request type's Section, or,
// with none, the chained collectors. Gone says the configuration in force has
// nothing for it, as after a reload under an open page.
type statusView struct {
	Title, About string
	Section      *fetch.StatusSection
	Gone         bool
	// AtAllocator, in allocator mode, is the page on the allocator.
	AtAllocator string
}

// statusViewFor is the view name of page.
func statusViewFor(name string, page *staticStatusPage) *statusView {
	view := statusViewOf(name, page)
	if page.Bundle != nil && !view.Gone {
		return &statusView{Title: view.Title, AtAllocator: page.Bundle.viewLink("view", name)}
	}
	return view
}

// statusViewOf is the view name of page, of this exporter's own collectors.
func statusViewOf(name string, page *staticStatusPage) *statusView {
	if name == statusviews.ChainsView {
		return &statusView{Title: statusviews.ChainsTitle, Gone: len(page.Chains) == 0,
			About: "The last trip of each collector with request.then, a static target's scrape or a probe, step by step: green went through, red failed or timed out, amber had failed items skipped, grey was skipped by its condition, grey dashed was not reached. A debug run's trip is shown in its own report alone."}
	}
	for i := range page.TypeSections {
		if section := &page.TypeSections[i]; section.Type == name {
			return &statusView{Title: section.Title, About: section.About, Section: section}
		}
	}
	return &statusView{Title: "Nothing to show", Gone: true}
}

// statusViewLinks are the sidebar's links to the views that collectors have,
// status being the status page's own link.
func statusViewLinks(collectors []model.Collector, status string) []chromeLink {
	link := func(label, view string) chromeLink {
		return chromeLink{Label: label, Href: status + "?" + url.Values{"view": {view}}.Encode()}
	}
	var links []chromeLink
	for _, view := range fetch.StatusViews(collectors) {
		links = append(links, link(view.Title, view.Name))
	}
	return links
}

// markView marks the view's link as the page shown, in place of the status
// page's.
func (c *pageChrome) markView(view string) {
	for i := range c.Links {
		c.Links[i].Current = false
	}
	for i := range c.Insights {
		c.Insights[i].Current = strings.HasSuffix(c.Insights[i].Href, "?"+url.Values{"view": {view}}.Encode())
	}
}
