package exporter

import (
	"embed"

	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// pageFiles are the HTML of the exporter's pages, each a file of its own
// under pages/ so that an editor reads it as HTML, CSS and JavaScript. What
// the pages share is written once in Go and placed in them by its name,
// @@name@@ (pageParts).
//
//go:embed pages
var pageFiles embed.FS

// pageParts are what a page file may place: the icon, the theme script and
// the stylesheets and scripts of pagekit and of this package.
var pageParts = map[string]string{
	"pageIcon": pageIcon, "themeHead": themeHead, "pageStyle": pageStyle, "landingStyle": landingStyle,
	"pagekit.SortOrderScript": pagekit.SortOrderScript, "pagekit.SortableStyle": pagekit.SortableStyle,
	"pagekit.SortableScript": pagekit.SortableScript, "pagekit.RefreshStyle": pagekit.RefreshStyle,
	"pagekit.LocalTimesScript": pagekit.LocalTimesScript, "pagekit.LateScript": pagekit.LateScript,
	"statusviews.Style": statusviews.Style, "statusviews.Script": statusviews.Script,
	"pagekit.KeepPlaceScript": pagekit.KeepPlaceScript, "debugLib": pageFile("debug-lib.js"), "pickLib": pageFile("pick-lib.js") + pageFile("pick-formats.js"),
	"pickStyle": pageFile("pick.css"), "pickScript": pageFile("pick.js"),
	"paramRowsStyle": pageFile("param-rows.css"), "paramRowsScript": pageFile("param-rows.js"),
}

// pageFile is the file name of pages/ as it is written: a part of the
// pages, such as a stylesheet, which places nothing.
func pageFile(name string) string {
	text, err := pageFiles.ReadFile("pages/" + name)
	if err != nil {
		panic(err)
	}
	return string(text)
}

// page is the page file name of pages/, its parts placed.
func page(name string) string { return pagekit.Fill(pageFile(name), pageParts) }
