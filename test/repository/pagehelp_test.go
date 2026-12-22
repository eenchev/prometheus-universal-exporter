package repository

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// maxPlainProse is how many characters of fixed text a paragraph of a page
// may show. What a page explains at more length goes behind an ⓘ
// (data-help, pagekit's help.js).
const maxPlainProse = 110

var (
	pageCode      = regexp.MustCompile(`(?s)<script\b.*?</script>|<style\b.*?</style>|<noscript>.*?</noscript>`)
	pageParagraph = regexp.MustCompile(`(?s)<(p|figcaption|span)\b([^>]*(?:"[^"]*"[^>]*)*)>(.*?)</(p|figcaption|span)>`)
	pageHelp      = regexp.MustCompile(`(?s)<div data-help.*?</div>`)
	pageAction    = regexp.MustCompile(`(?s)\{\{.*?\}\}`)
	pageTag       = regexp.MustCompile(`<[^>]*>`)
	// A paragraph of these classes says what state the page, or what it
	// shows, is in, which a reader has to see.
	pageState = regexp.MustCompile(`class="(notice|banner|danger|stale|empty)\b`)
)

// plainProse is the state texts, by id, longer than maxPlainProse.
var plainProse = map[string]bool{
	"bundle":            true, // which bundle is in force, since when
	"fetch-unavailable": true, // why a target cannot be probed now
	"fold-note":         true, // why the editor takes no typing, and how to go on
	"heavy-units-note":  true, // units that weigh too much, and what to do
}

// A long explanation is behind an ⓘ on every page, never a paragraph in
// plain view. A text that reports a state or a problem is no explanation: it
// has a class of pageState, or its id is in plainProse.
func TestLongExplanationsAreBehindAnInfoButton(t *testing.T) {
	pages, err := filepath.Glob(filepath.Join("internal", "*", "pages", "*.html"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("no pages found: %v", err)
	}
	for _, page := range pages {
		content, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range longPlainProse(string(content)) {
			t.Errorf("%s shows a long text in plain view; put data-help on its element, or, if it reports a state, see TestLongExplanationsAreBehindAnInfoButton: %s", filepath.Base(page), text)
		}
	}
}

// longPlainProse is the texts of a page's paragraphs in plain view with more
// than maxPlainProse characters besides what the page fills in.
func longPlainProse(page string) []string {
	page = pageHelp.ReplaceAllString(pageCode.ReplaceAllString(page, ""), "")
	var out []string
	for _, m := range pageParagraph.FindAllStringSubmatch(page, -1) {
		attributes := m[2]
		if strings.Contains(attributes, "data-help") || pageState.MatchString(attributes) {
			continue
		}
		if _, after, ok := strings.Cut(attributes, `id="`); ok {
			if id, _, _ := strings.Cut(after, `"`); plainProse[id] {
				continue
			}
		}
		text := strings.Join(strings.Fields(pageTag.ReplaceAllString(pageAction.ReplaceAllString(m[3], ""), "")), " ")
		if len([]rune(text)) > maxPlainProse {
			out = append(out, text)
		}
	}
	return out
}

func TestLongPlainProse(t *testing.T) {
	long := strings.Repeat("words and ", 15)
	for page, want := range map[string]int{
		`<p class="note">` + long + `</p>`:                            1,
		`<p>` + long + `<code>x</code></p>`:                           1,
		`<p data-help>` + long + `</p>`:                               0,
		`<div data-help="x"><p>` + long + `</p></div>`:                0,
		`<p class="banner error">` + long + `</p>`:                    0,
		`<p class="note" id="fold-note">` + long + `</p>`:             0,
		`<p>{{if eq .A "` + long + `"}}short{{end}}</p>`:              0,
		`<p class="note">short</p><script>"<p>` + long + `"</script>`: 0,
	} {
		if got := longPlainProse(page); len(got) != want {
			t.Errorf("%s: %q, want %d", page, got, want)
		}
	}
}
