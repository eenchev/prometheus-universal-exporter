package statusviews

import (
	"fmt"
	"html/template"
	"strings"
	"unicode/utf8"
)

// A page cell of free text (an error, which can quote a whole URL or a
// target's answer, or a target's address) has no length of its own. One
// long value would make its table as tall as the text. Past
// LongPreviewRunes characters or longPreviewLines lines, a cell shows the
// start of the text, with the whole text one click away. The template
// "long" writes a <details> whose summary is the start and whose body is the
// whole text. A page without JavaScript opens it in place, and a page's
// script may show the body in a dialog instead (the status page does).
// Shorter text is written as it is.
const (
	LongPreviewRunes = 160
	longPreviewLines = 3
)

// longText is a cell's text as the template "long" writes it: Text whole,
// and, when it is Long, Preview, its start. Kind names the text in the
// control that shows it whole, "show the whole <Kind>".
type longText struct {
	Kind, Text, Preview string
	Long                bool
}

// ClipLong is the template function long: text as a cell writes it.
func ClipLong(kind, text string) longText {
	preview, cut := text, false
	if lines := strings.SplitN(text, "\n", longPreviewLines+1); len(lines) > longPreviewLines {
		preview, cut = strings.Join(lines[:longPreviewLines], "\n"), true
	}
	if utf8.RuneCountInString(preview) > LongPreviewRunes {
		preview, cut = string([]rune(preview)[:LongPreviewRunes]), true
	}
	if !cut {
		return longText{Kind: kind, Text: text}
	}
	return longText{Kind: kind, Text: text, Preview: strings.TrimRight(preview, " \t\n") + "…", Long: true}
}

// Funcs are the functions the templates of this package call (Templates).
var Funcs = template.FuncMap{"long": ClipLong, "longNames": longNames, "slashed": slashed}

// slashed is s in parts that each end after a slash, where a long name may
// go on to the next line.
func slashed(s string) []string {
	parts := strings.SplitAfter(s, "/")
	if last := len(parts) - 1; last > 0 && parts[last] == "" {
		return parts[:last]
	}
	return parts
}

// longNamesShown is how many of a list's names a cell shows, when it has at
// least two more.
const longNamesShown = 2

// longNames is a list of names, joined by commas, as the template "names"
// writes it: the first of a long one, and the whole one name a line, one
// click away. Every shard of a target reads the same entries, so the list
// would make each of their rows as tall as itself.
func longNames(list string) longText {
	names := strings.Split(list, ", ")
	if len(names) < longNamesShown+2 {
		return longText{Text: list}
	}
	return longText{Kind: "list", Text: strings.Join(names, "\n"), Preview: fmt.Sprintf("%s and %d more", strings.Join(names[:longNamesShown], ", "), len(names)-longNamesShown), Long: true}
}

// longStyle is the style of the template "long", {{template "long" (long
// "error" .Err)}}. The summary's name says what it does, since its text is
// only the start of the value: a screen reader hears the start, then "(show
// the whole <Kind>)" from text only it reads, and not a label in place of the
// text it shows (WCAG 2.5.3, the name holds the visible text). The body is a
// <pre> so the whole text keeps its lines. The start is also cut at three
// lines, however narrow the cell. The summary says it opens, or, when opened
// in place without a script, that it closes. A <details> is its own block, so
// a line break after it would leave a blank line.
var longStyle = file("long.css")
