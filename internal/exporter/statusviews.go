package exporter

import (
	"net/url"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The status page's views, ?view=<name>: what a kind of collector has to show
// of its own, each a page that the sidebar links under Help while the
// configuration in force has such a collector. They are the status page with
// other content, so they refresh and answer as it does.

// chainsView is the view of the chained collectors. Every other view is a
// request type's section (fetch.RequestType.Status), named by the type.
const chainsView = "chains"

// chainsTitle is the title of the chained collectors' page.
const chainsTitle = "Chained collectors"

// statusView is what the view asked for shows: a request type's Section, or,
// with none, the chained collectors. Gone says the configuration in force has
// nothing for it, as after a reload under an open page.
type statusView struct {
	Title, About string
	Section      *fetch.StatusSection
	Gone         bool
}

// statusViewFor is the view name of page.
func statusViewFor(name string, page *staticStatusPage) *statusView {
	if name == chainsView {
		return &statusView{Title: chainsTitle, Gone: len(page.Chains) == 0,
			About: "The last trip of each collector with request.then, a static target's scrape or a probe, step by step: green went through, red failed or timed out, amber had failed items skipped, grey dashed was not reached. A debug run's trip is shown in its own report alone."}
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
	chained, types := false, map[string]bool{}
	for i := range collectors {
		types[collectors[i].Request.Type] = true
		chained = chained || fetch.CollectorPolicy(&collectors[i]).Chain != nil
	}
	link := func(label, view string) chromeLink {
		return chromeLink{Label: label, Href: status + "?" + url.Values{"view": {view}}.Encode()}
	}
	var links []chromeLink
	if chained {
		links = append(links, link(chainsTitle, chainsView))
	}
	for _, name := range fetch.BuiltRequestTypes() {
		if title := fetch.RequestTypes[name].StatusTitle; title != "" && types[name] {
			links = append(links, link(title, name))
		}
	}
	return links
}

// markView marks the view's link as the page shown, in place of the status
// page's.
func (c *pageChrome) markView(view string) {
	for i := range c.Links {
		c.Links[i].Current = false
	}
	for i := range c.Help {
		c.Help[i].Current = strings.HasSuffix(c.Help[i].Href, "?"+url.Values{"view": {view}}.Encode())
	}
}
