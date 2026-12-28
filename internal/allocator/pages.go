package allocator

import (
	"embed"

	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// pageFiles are the HTML and the stylesheet of the status pages, each a
// file of its own under pages/ so that an editor reads them as what they
// are. What they share with the exporter's pages is written once in Go and
// placed in them by its name, @@name@@ (statusPageParts).
//
//go:embed pages
var pageFiles embed.FS

// statusPageParts are what a page file may place.
var statusPageParts = map[string]string{
	"pagekit.Icon": pagekit.Icon, "pagekit.ThemeHead": pagekit.ThemeHead, "pagekit.Style": pagekit.Style,
	"pagekit.SortableStyle": pagekit.SortableStyle, "pagekit.SortableScript": pagekit.SortableScript,
	"pagekit.RefreshStyle": pagekit.RefreshStyle, "pagekit.LocalTimesScript": pagekit.LocalTimesScript,
	"pagekit.LateScript": pagekit.LateScript, "pagekit.KeepPlaceScript": pagekit.KeepPlaceScript,
	"statusviews.Script": statusviews.Script,
	"statusStyle":        statusStyle, "memberStyle": memberStyle, "statusChrome": statusChrome, "statusChromeEnd": statusChromeEnd,
}

// statusFile is the file name of pages/ as it is written.
func statusFile(name string) string {
	text, err := pageFiles.ReadFile("pages/" + name)
	if err != nil {
		panic(err)
	}
	return string(text)
}

// statusPageFile is the file name of pages/, its parts placed.
func statusPageFile(name string) string { return pagekit.Fill(statusFile(name), statusPageParts) }
