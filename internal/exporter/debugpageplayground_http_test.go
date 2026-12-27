//go:build !select_request_types || request_type_http

package exporter

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// debugPageScript is the Collectors page's script, its strings and comments in.
func debugPageScript(page string) string {
	return page[strings.Index(page, "<script>"):strings.LastIndex(page, "</script>")]
}

// The collector written on the page is the playground, by that name, in the
// list, the editor's label and the notes; the page names it nothing else.
func TestTheDebugPageCallsItsWrittenCollectorThePlayground(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	server.SetDebug(DebugFull)
	for _, path := range []string{"/collectors?playground=1", "/collectors?collector=rooms"} {
		page := getPage(t, server, path)
		requireContains(t, page, `<strong>Playground</strong>`, "The playground never runs Python",
			`"Playground: the YAML of a collector, which runs"`, `"Playground, a copy of " + copiedFrom + ": the YAML of a collector, which runs"`,
			"<em>Edit a copy</em> makes the playground a copy of it")
		for _, gone := range []string{"written on this page", "written here", "The one written"} {
			if strings.Contains(page, gone) {
				t.Errorf("%s still says %q", path, gone)
			}
		}
	}
	requireContains(t, getPage(t, server, "/collectors?playground=1"), `<label for="collector" id="collector-label">Playground: the YAML of a collector, which runs</label>`)
}

// Runs happen when Run is pressed and at no other time: there is no switch
// to run as one types, and no timer that would.
func TestTheDebugPageHasNoRunAsYouType(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	page := getPage(t, server, "/collectors?playground=1")
	// The page's own script, without the shared shell's, the page's last,
	// whose dropdown and tooltip time their own things, and without what says
	// that an answer is late, which times only that.
	own := page[:strings.LastIndex(page, "<script>")]
	before, rest, _ := strings.Cut(own, "function late(show, clear) {")
	_, after, found := strings.Cut(rest, "const lateButton = ")
	if !found {
		t.Fatal("the page lacks pagekit.LateScript")
	}
	own = before + after
	requireContains(t, own, `$("run").addEventListener("click", run);`)
	for _, gone := range []string{"Run as you type", `id="live"`, `role="switch"`, "clearTimeout", ".switch"} {
		if strings.Contains(own, gone) {
			t.Errorf("the page still has %q", gone)
		}
	}
	// Its one timer only waits, for a collector to be read and drawn.
	if timers, waits := strings.Count(own, "setTimeout("), strings.Count(own, "setTimeout(done"); timers != waits {
		t.Errorf("the page has %d timers, %d of which only wait", timers, waits)
	}
	requireContains(t, page, `<button type="button" class="primary" id="run">Run</button>`, `$("run").addEventListener("click", run);`)
}

// A target is fetched through the collector chosen on the left, or through
// the one the playground was copied from, and through no collector picked
// apart from it: there is no Fetch through list. A playground copied from
// nothing makes no request, so Probe a target is offered disabled, with a
// note saying how to make it available.
func TestTheDebugPageFetchesThroughTheCollectorChosenOrCopied(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	server.SetDebug(DebugFull)
	for _, path := range []string{"/collectors?playground=1", "/collectors?collector=rooms"} {
		page := getPage(t, server, path)
		for _, gone := range []string{"request-from", "Fetch through", "The configured collector run"} {
			if strings.Contains(page, gone) {
				t.Errorf("%s still has %q", path, gone)
			}
		}
	}
	playground := getPage(t, server, "/collectors?playground=1")
	requireContains(t, playground, `<input type="radio" name="mode" value="fetch" id="mode-fetch" disabled> Probe a target`,
		`<p class="note" id="fetch-unavailable">Choose a configured collector, or <em>Edit a copy</em> of one, to probe a target or scrape a static target.</p>`,
		`<p class="note" id="fetched-through"></p>`)
	chosen := getPage(t, server, "/collectors?collector=rooms")
	requireContains(t, chosen, `<input type="radio" name="mode" value="fetch" id="mode-fetch" checked> Probe a target`,
		`<p class="note" id="fetch-unavailable" hidden>`, `<p class="note" id="fetched-through"></p>`)
	script := debugPageScript(chosen)
	// The playground's fetch names the collector it was copied from, which
	// Edit a copy remembers while the page is open; the fetch radio is
	// disabled while there is neither it nor a configured collector chosen.
	requireContains(t, script,
		`if (request.collector !== undefined) request.request_from = copiedFrom;`,
		`editCopy($("configured").value)`, `copiedFrom = name;`,
		`const fetcher = () => $("configured").value || copiedFrom;`,
		`radio.disabled = full ? through === "" && !dangerous : !chosen;`,
		`"Probed through " + through + ", the collector this playground was copied from."`)
	if n := strings.Count(script, "request_from"); n != 1 {
		t.Errorf("the script sets request_from %d times, want once, from copiedFrom", n)
	}
}

// The example body fits the example collector only: with a configured
// collector chosen the body starts empty, with a placeholder, and the
// script empties or restores it on a change of collector only while it is
// empty or the example, never what the visitor wrote.
func TestTheDebugPagesBodyFitsTheCollectorChosen(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	body := regexp.MustCompile(`<textarea id="body"[^>]*>([^<]*)</textarea>`)
	attributes := `<textarea id="body" rows="14" spellcheck="false" autocomplete="off" placeholder="Paste what the target answers: the body, with its Content-Type, status and headers" data-example="` + html.EscapeString(debugExampleBody) + `">`
	playground := getPage(t, server, "/collectors?playground=1")
	requireContains(t, playground, attributes)
	if got := body.FindStringSubmatch(playground); got == nil || html.UnescapeString(got[1]) != debugExampleBody {
		t.Errorf("the playground's body is %q, want the example", got)
	}
	chosen := getPage(t, server, "/collectors?collector=rooms")
	requireContains(t, chosen, attributes)
	if got := body.FindStringSubmatch(chosen); got == nil || got[1] != "" {
		t.Errorf("a configured collector's body is %q, want it empty", got)
	}
	requireContains(t, debugPageScript(chosen),
		`if (![example, "", ...Object.values(pickExamples)].includes(body.value)) return;`,
		`body.value = $("configured").value === "" && copiedFrom === "" ? example : "";`)
}

// The page opens with the example playground, an http collector, whatever
// was written or copied on it before: nothing of the playground, the body
// or the collector it was copied from is kept in the browser, and a copy
// lasts while the page is open. Back to the example, offered while the
// playground is a copy, puts the example back.
func TestTheDebugPageOpensWithTheExamplePlayground(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	server.SetDebug(DebugFull)
	page := getPage(t, server, "/collectors?playground=1")
	requireContains(t, page, `<textarea id="collector" spellcheck="false" autocomplete="off" data-example="`+html.EscapeString(debugExample)+`">`+html.EscapeString(debugExample)+`</textarea>`,
		`<button type="button" class="secondary" id="back-to-example" hidden>Back to the example</button>`)
	script := debugPageScript(page)
	for _, gone := range []string{`"debug.collector"`, `"debug.body"`, `"debug.copied"`, `"debug." + id`, "sessionStorage", "function keep()"} {
		if strings.Contains(script, gone) {
			t.Errorf("the script still keeps the playground: %q", gone)
		}
	}
	requireContains(t, script,
		`let written = $("collector").dataset.example;`, `let copiedFrom = "";`,
		`$("back-to-example").hidden = name !== "" || copiedFrom === "";`,
		`$("back-to-example").addEventListener("click", () => {
  written = $("collector").dataset.example;
  writtenType = requestTypeOf(written);
  copiedFrom = "";
  showCollector();`)
	// The choice of table or text is the visitor's own, and still kept.
	requireContains(t, script, `store.setItem("debug.view", view);`)
}

// The playground has a box for the answer of each step of a chain, by the
// steps' names in the YAML as it is typed.
func TestThePlaygroundReadsTheNamesOfAChainsSteps(t *testing.T) {
	page := getPage(t, debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}}), "/collectors?playground=1")
	_, script, found := strings.Cut(page, "function stepNamesOf(text) {")
	if !found {
		t.Fatal("the page has no stepNamesOf")
	}
	script, _, _ = strings.Cut(script, "\n}\n")
	for yaml, want := range map[string]string{
		"request:\n  then:\n    - name: a\n      path: /a\n    - path: /b\n      name: b\nmetrics:\n  - name: m\n":   `["a","b"]`,
		"request:\n  then:\n  -   path: /a\n      name: a\n  - {name: b, path: /b}\n  path: /\n":                     `["a","b"]`,
		"request:\n  then:\n    -\n      path: /a\n      name: a\n":                                                  `["a"]`,
		"request:\n  then:\n    - name: a\n      list:\n        - name: not_a_step\n          x: 1\n    - name: b\n": `["a","b"]`,
		"request:\n  then: [{name: a}, {path: /b, name: b}]\nmetrics:\n  - name: m\n":                                `["a","b"]`,
		"request:\n  path: /\nmetrics:\n  - name: m\n":                                                               `[]`,
	} {
		quoted, _ := json.Marshal(yaml)
		if got := runDebugLib(t, "function stepNamesOf(text) {"+script+"\n}\nprocess.stdout.write(JSON.stringify(stepNamesOf("+string(quoted)+")));"); got != want {
			t.Errorf("%s\ngives %s, want %s", yaml, got, want)
		}
	}
}
