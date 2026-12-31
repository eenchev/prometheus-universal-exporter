//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// longErrorServer is a server with two scraped static targets: one whose
// error is long, since it names a long metric and quotes the target's
// answer, markup and all, and
// one whose error is short.
func longErrorServer(t *testing.T) (*Server, string) {
	t.Helper()
	long := testutil.Serving(t, "text/plain", "value=<script>alert(1)</script>"+strings.Repeat(" and more of the page", 20)+"\n")
	down := testutil.Failing(t, http.StatusInternalServerError, "nope")
	strict := testutil.Collector("strict", "text")
	strict.Metrics[0].ErrorMode = "fail"
	strict.Metrics[0].Expression = `value=(.+)`
	strict.Metrics[0].Name = "demo_value" + strings.Repeat("_of_a_rather_long_name", 4)
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text"), strict}}
	file := &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{
		{Name: "long", Collector: "strict", Target: long.URL},
		{Name: "short", Collector: "text", Target: down.URL},
	}}
	server := newStaticServer(t, cfg, file)
	server.logger = testutil.QuietLogger(t)
	for _, target := range server.manager.StaticTargets() {
		server.scrapeTarget(t.Context(), server.manager.Get(), target)
	}
	var longError string
	for _, row := range statusJSON(t, server, "/static-targets/status").Rows {
		if row.Name == "long" {
			longError = row.LastError
		}
	}
	if len([]rune(longError)) <= statusviews.LongPreviewRunes || !strings.Contains(longError, "<script>") {
		t.Fatalf("the long target's error is %q; the test needs one past %d characters quoting markup", longError, statusviews.LongPreviewRunes)
	}
	return server, longError
}

// A long error is shown as its start, in a <details> whose summary is a
// control labelled for what it does and whose body is the whole error, so
// the whole of it is on the page without JavaScript; both are escaped. A
// short error is shown whole, with no control.
func TestTheStatusPageShowsALongErrorsStartAndTheWholeOne(t *testing.T) {
	server, longError := longErrorServer(t)
	page := getPage(t, server, "/static-targets/status")
	if strings.Contains(page, "<script>alert") {
		t.Fatalf("the page has the error as markup:\n%s", page)
	}
	preview := statusviews.ClipLong("error", longError).Preview
	requireContains(t, page,
		`<td role="cell" class="err"><details class="long"><summary data-kind="error"><span class="preview">`+templateEscaped(preview)+`</span><span class="sr-only"> (show the whole error)</span></summary><pre class="whole">`+templateEscaped(longError)+`</pre></details><br>`,
		`<td role="cell" class="err">received HTTP status 500<br>`)
	if strings.Count(page, `<details class="long">`) != 1 {
		t.Errorf("the page has a control for other than the one long error:\n%s", page)
	}
}

// The dialog that shows a long text whole is outside the content a refresh
// swaps, so a refresh cannot take it away or empty it; the fragment has the
// long texts' markup, which the page's listener opens, and no dialog.
func TestTheStatusPagesDialogIsOutsideTheSwappedContent(t *testing.T) {
	server, _ := longErrorServer(t)
	page := getPage(t, server, "/static-targets/status")
	content := strings.Index(page, `<div id="status-content" class="stack">`)
	end := strings.Index(page, "\n</div>\n<dialog id=\"whole\"")
	script := strings.Index(page, "<script>")
	if content < 0 || end < content || script < end || strings.Count(page, "<dialog") != 1 {
		t.Fatalf("the dialog does not follow the content element, before the script:\n%s", page)
	}
	requireContains(t, page[end:script], `<dialog id="whole" aria-label="The whole text">`, `<pre id="whole-text"></pre>`, `<button type="button" class="primary" id="whole-close">Close</button>`)
	// The dialog has no heading; its label names the text for a screen
	// reader, set to the kind of text it opens.
	if strings.Contains(page[end:script], "<h2") || !strings.Contains(page, `whole.setAttribute("aria-label", "The whole " + summary.dataset.kind);`) {
		t.Error("the dialog has a heading, or its label does not name the text it holds")
	}
	fragment := getPage(t, server, "/static-targets/status?format=fragment")
	if strings.Contains(fragment, "<dialog") || !strings.Contains(fragment, `<details class="long">`) {
		t.Errorf("the fragment has a dialog, or no long text's markup:\n%s", fragment)
	}
}

// The page's script opens a long text by a listener on the content element,
// which a refresh keeps, copies the text with textContent, never parsing it,
// skips a refresh while the dialog is open, holds the answer of one that
// was on its way when it opened, swapping it in only when it closes, resumes
// when it closes, and gives focus back to the control that opened it.
func TestTheStatusPagesScriptOpensLongTextsAndHoldsTheRefresh(t *testing.T) {
	server, _ := longErrorServer(t)
	page := getPage(t, server, "/static-targets/status")
	_, script, found := strings.Cut(page, "<script>")
	if !found {
		t.Fatalf("the page has no script:\n%s", page)
	}
	requireContains(t, script,
		`content.addEventListener("click", (event) => {`,
		`event.target.closest("details.long > summary")`,
		`$("whole-text").textContent = summary.parentElement.querySelector("pre.whole").textContent;`,
		`whole.showModal();`,
		`if (inFlight || whole.open) return;`,
		`whole.addEventListener("click", (event) => { if (event.target === whole) whole.close(); });`,
		`if (opener && opener.isConnected) opener.focus();`,
		"if (whole.open) held = fragment;\n      else swap(fragment);")
	_, closing, _ := strings.Cut(script, `whole.addEventListener("close"`)
	closing, _, _ = strings.Cut(closing, "\n  });")
	if !strings.Contains(closing, "schedule();") {
		t.Errorf("closing the dialog does not resume the refresh:\n%s", closing)
	}
	if focus, swapped := strings.Index(closing, "opener.focus();"), strings.Index(closing, "swap(fragment);"); swapped < 0 || focus > swapped || !strings.Contains(closing, "held = null;") {
		t.Errorf("closing the dialog does not swap in the fragment held, after focus is back on its opener:\n%s", closing)
	}
	// The one innerHTML is the swap of the fragment the exporter rendered.
	if n := regexp.MustCompile(`innerHTML`).FindAllStringIndex(script, -1); len(n) != 1 || !strings.Contains(script, "content.innerHTML = fragment;") {
		t.Errorf("the script sets innerHTML other than to swap the fragment:\n%s", script)
	}
}

// Controls on one line line up: the Collectors page's Run button and its timeout
// box have one height and their bottoms aligned under the box's label, the
// hint beside Run centred on them, the
// fields of a row on the debug and collectors pages align at their bottoms
// when a label wraps, and the status page's Refresh button, auto-refresh
// choice and its label are centred on one line at one height.
func TestThePagesControlsOnOneLineLineUp(t *testing.T) {
	server := newStaticServer(t, weatherConfig(), nil)
	server.SetDebug(DebugFull)
	debug := getPage(t, server, "/collectors?playground=1")
	requireContains(t, debug,
		".actions { display: flex; align-items: flex-end;",
		".actions button, .actions input { height: 1.875rem; }",
		// The hint beside Run, level with Run and the box, not with the
		// middle of the row the box's label makes taller.
		".actions .run-hint { flex: 0 1 auto; align-self: flex-end; display: flex; align-items: center; gap: 0.3em; min-height: 1.875rem; margin: 0; }",
		".row { display: flex; align-items: flex-end;")
	requireContains(t, getPage(t, server, "/collectors"), ".row { display: flex; align-items: flex-end;")
	requireContains(t, getPage(t, server, "/static-targets/status"),
		"form.refresh label { display: inline-flex; align-items: center; gap: 6px;",
		"form.refresh a.button, form.refresh button, form.refresh select { display: inline-flex; align-items: center; height: 1.875rem;")
}

// The pages break a long word anywhere; in the status page's tables only
// the cells of long text may, bounded in width, so a long target or error
// does not squeeze the short columns until their words break: the headers
// and every other cell keep their words whole.
func TestTheStatusPagesShortColumnsKeepTheirWordsWhole(t *testing.T) {
	server, _ := longErrorServer(t)
	page := getPage(t, server, "/static-targets/status")
	requireContains(t, page,
		`th { color: var(--text-secondary); font-size: var(--fs-sm); font-weight: 500; white-space: nowrap; }`,
		`td { overflow-wrap: normal; }`,
		`td.what { overflow-wrap: anywhere; min-width: 14em; max-width: 26em; }`,
		`overflow-wrap: anywhere; }`,
		`<td role="cell" class="what"><a href="../static-targets?targets=`,
		// A facts table, two columns with no scroll of its own, holds an
		// error too, which must not hold it wider than a phone.
		`table.facts td, table.facts td.err { overflow-wrap: anywhere; min-width: 0; }`,
	)
	for line := range strings.SplitSeq(page, "\n") {
		if strings.HasPrefix(line, "td.err ") && (!strings.Contains(line, "overflow-wrap: anywhere") || !strings.Contains(line, "min-width")) {
			t.Errorf("an error cell may squeeze or overflow: %s", line)
		}
	}
}
