// Package statusviews is what the exporter's and the Target Allocator's
// pages of the chained collectors and of a request type share: the workflow
// diagram of a chain, a request type's tables, a cell's long text, and their
// style and script. An exporter shows its own; in allocator mode the
// allocator's leader shows every exporter's, as they push them
// (allocapi.ViewsPath).
package statusviews

import (
	"embed"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

//go:embed pages
var files embed.FS

// file is the file name of pages/ as it is written.
func file(name string) string {
	text, err := files.ReadFile("pages/" + name)
	if err != nil {
		panic(err)
	}
	return string(text)
}

// ChainsView is the name of the chained collectors' view, ?view=chains, and
// ChainsTitle its title. Every other view is a request type's section
// (fetch.RequestType.Status), named by the type.
const (
	ChainsView  = "chains"
	ChainsTitle = "Chained collectors"
)

// Templates are the templates "at", a time; "path", a long name that breaks
// after a slash; "long" and "names", a cell's long text; and "section", a
// request type's tables (fetch.StatusSection). They call Funcs.
var Templates = file("long.html") + file("section.html")

// LongStyle is the style of "long" and "names", Style that of "section" and
// of the chained collectors' page, and Script the functions typedTables and
// chainPicker, which their pages call.
var (
	LongStyle = longStyle
	Style     = file("views.css")
	Script    = file("views.js")
)

// clockSkew is how far ahead of this one another process's clock may be
// before a moment it just noted is said to be still to come.
const clockSkew = 5 * time.Second

// AgeNote says how far at is from now: "12s ago", or "in 5m".
func AgeNote(at, now time.Time) string {
	if at.After(now) {
		if at.Sub(now) < clockSkew {
			return "now"
		}
		return "in " + pagekit.Age(at.Sub(now))
	}
	return pagekit.Age(now.Sub(at)) + " ago"
}
