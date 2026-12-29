package exporter

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// everyChainState is a report of a chain with a step in each state: one
// that went through, a fan-out cut by max_items whose skipped items
// failed, one that failed, one that timed out and one not reached.
func everyChainState() *fetch.ChainReport {
	return &fetch.ChainReport{Answer: model.ChainAnswerAll, FailedStep: "detail", Failed: `step "detail"`, Steps: []fetch.ChainStepReport{
		{Name: "first", Method: "GET", URL: "https://api.example/jobs?token=%3Credacted%3E", State: fetch.ChainStepOK, Status: 200, Duration: 12 * time.Millisecond, Requests: 1,
			Values: []fetch.ChainValueReport{{Name: "jobs", Text: `["api","web"]`, Found: true}, {Name: "token", Text: "s3cret", Secret: true, Found: true}}},
		{Name: "builds", Method: "GET", URL: "https://api.example/job/api", State: fetch.ChainStepFailed, ForEach: true, OnItemError: model.ChainItemSkip, ItemsTotal: 4, ItemsCut: 1, ItemsFailed: 1, Requests: 3,
			Items: []fetch.ChainItemReport{{Index: 0, Each: "api", Status: 200}, {Index: 1, Each: "db", Status: 200}, {Index: 2, Each: "web", Error: "received HTTP status 404"}}},
		{Name: "detail", Method: "POST", URL: "https://api.example/detail", State: fetch.ChainStepFailed, Status: 500, Error: "received HTTP status 500"},
		{Name: "slow", Method: "GET", State: fetch.ChainStepTimedOut, Duration: 2100 * time.Millisecond, Deadline: "the trip's deadline", Error: "context deadline exceeded"},
		{Name: "after", Method: "GET", State: fetch.ChainStepNotReached},
	}}
}

// The workflow diagram draws each state with its colour and its word: a
// block that went through green, a failed or timed-out one red with its
// error inside it, a fan-out stacked, amber when its failed items were
// skipped and with an amber note when max_items cut it, and a step not
// reached grey and dashed. Its text equivalent says the same in words, a
// secret value shows as ***, and each block links to its step's details.
func TestTheWorkflowDiagramDrawsEveryState(t *testing.T) {
	html := string(chainDiagram(everyChainState(), chainDiagramOptions{values: true, links: true}))
	for _, want := range []string{
		`<rect class="chain-block chain-ok"`,
		`<rect class="chain-block chain-warned chain-stack"`,
		`<rect class="chain-block chain-failed"`,
		`<rect class="chain-block chain-unreached"`,
		`<a href="#chain-step-detail">`,
		"failed  status 500",
		"received HTTP status 500",
		"timed out after 2.1s, the trip&#39;s deadline ran out",
		"failed items skipped",
		"3 items: 2 went through, 1 failed",
		"item 3 (web): received HTTP status 404",
		`<text class="chain-text chain-note"`, "cut at 3 of 4 (max_items)",
		"not reached",
		"read: jobs=[&#34;api&#34;,&#34;web&#34;], token=***",
		`<ol class="chain-steps"`, `<span class="chain-line">after  GET</span><span class="chain-separator">; </span><span class="chain-line">not reached</span></li>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("no %q in\n%s", want, html)
		}
	}
	if strings.Contains(html, "s3cret") || strings.Contains(html, "<script") {
		t.Fatalf("the diagram holds a secret or a script:\n%s", html)
	}
	if strings.Contains(html, `href="#chain-step-after"`) {
		t.Error("a step not reached links to details it has none of")
	}
	names := string(chainDiagram(everyChainState(), chainDiagramOptions{}))
	if !strings.Contains(names, "read: jobs, token") || strings.Contains(names, "<a href") {
		t.Errorf("the status page's diagram shows values or links:\n%s", names)
	}
	cached := string(chainDiagram(everyChainState(), chainDiagramOptions{cached: time.Date(2026, 11, 25, 10, 2, 15, 0, time.UTC)}))
	if strings.Count(cached, "<rect") != 1 || !strings.Contains(cached, "from the cache, fetched 10:02:15") || !strings.Contains(cached, "a chain of 5 requests, none sent for this answer") || !strings.Contains(cached, "chain-cached") {
		t.Errorf("a trip from the cache is not one grey block:\n%s", cached)
	}
}

// A page can show several diagrams, the static target status page one in a
// closed <details> of the table and another open below it. Each arrow draws
// its own arrowhead, with no id a later diagram would look up in an earlier
// one: a marker found by id in a closed <details> draws no arrowhead.
func TestEveryArrowOfTheWorkflowDiagramHasItsArrowhead(t *testing.T) {
	html := string(chainDiagram(everyChainState(), chainDiagramOptions{}))
	arrows := strings.Count(html, `<line class="chain-arrow"`)
	if arrows == 0 || strings.Count(html, `<path class="chain-arrowhead"`) != arrows {
		t.Errorf("%d arrows, %d arrowheads:\n%s", arrows, strings.Count(html, `<path class="chain-arrowhead"`), html)
	}
	if strings.Contains(html, ` id=`) || strings.Contains(html, "url(#") {
		t.Errorf("the diagram holds an id a second diagram of the page would share:\n%s", html)
	}
}

// The text debug report gives the chain one line per step, its state in
// capitals when it is not ok, with what each read and a fan-out's items.
func TestTheChainLinesOfTheTextReport(t *testing.T) {
	lines := strings.Join(chainLines(everyChainState()), "\n")
	for _, want := range []string{
		"  first   ok          GET https://api.example/jobs?token=%3Credacted%3E -> 200 in 12ms, 0 bytes",
		"          read: jobs=[\"api\",\"web\"], token=***",
		"  builds  FAILED      3 items, 1 failed and skipped, in 0s",
		"          cut at 3 of 4 (max_items)",
		"          item 3 (web): GET  -> received HTTP status 404",
		"  detail  FAILED      received HTTP status 500",
		"  slow    TIMED OUT   context deadline exceeded",
		"  after   NOT REACHED",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("no %q in\n%s", want, lines)
		}
	}
}

// An item that failed under on_item_error fail stops those not begun: the
// step's count is still its list's, as its error says ("item 2 of 3"), with
// the items not asked for said apart, however many had begun when it
// failed.
func TestAFanOutStoppedByAFailedItemCountsItsList(t *testing.T) {
	report := &fetch.ChainReport{FailedStep: "builds", Steps: []fetch.ChainStepReport{
		{Name: "builds", Method: "GET", State: fetch.ChainStepFailed, ForEach: true, OnItemError: model.ChainItemFail, ItemsTotal: 3, ItemsFailed: 1,
			Items: []fetch.ChainItemReport{{Index: 0, Each: "api", Status: 200}, {Index: 1, Each: "web", Error: "received HTTP status 404"}}},
	}}
	if lines := strings.Join(chainLines(report), "\n"); !strings.Contains(lines, "  builds  FAILED      3 items, 1 failed, 1 not asked, in 0s") {
		t.Errorf("the text report says\n%s", lines)
	}
	if html := string(chainDiagram(report, chainDiagramOptions{})); !strings.Contains(html, "3 items: 1 went through, 1 failed, 1 not asked") {
		t.Errorf("the diagram says\n%s", html)
	}
}

// Items cancelled when another failed neither went through nor failed: they
// are counted apart, and the item that failed is shown however many of them
// come before it.
func TestAFanOutsCancelledItemsAreCountedApart(t *testing.T) {
	step := fetch.ChainStepReport{Name: "builds", Method: "GET", State: fetch.ChainStepFailed, ForEach: true, OnItemError: model.ChainItemFail, ItemsTotal: 9, ItemsFailed: 1}
	step.Items = append(step.Items, fetch.ChainItemReport{Index: 0, Each: "done", Status: 200})
	for i := range 7 {
		step.Items = append(step.Items, fetch.ChainItemReport{Index: i + 1, Each: "cut", Error: fetch.ChainItemCancelled})
	}
	step.Items = append(step.Items, fetch.ChainItemReport{Index: 8, Each: "broken", Error: "received HTTP status 404"})
	report := &fetch.ChainReport{FailedStep: "builds", Steps: []fetch.ChainStepReport{step}}
	html := string(chainDiagram(report, chainDiagramOptions{}))
	for _, want := range []string{"9 items: 1 went through, 1 failed, 7 cancelled", "item 9 (broken): received HTTP status 404"} {
		if !strings.Contains(html, want) {
			t.Errorf("no %q in\n%s", want, html)
		}
	}
	if strings.Contains(html, " more") {
		t.Errorf("items that did not fail are counted among those that did:\n%s", html)
	}
	if lines := strings.Join(chainLines(report), "\n"); !strings.Contains(lines, "9 items, 1 failed, 7 cancelled") || !strings.Contains(lines, "and 4 more items, 1 of them failed") {
		t.Errorf("the text report says\n%s", lines)
	}
}

// Past 100 items of a fan-out, the items' requests have no span, and the
// last span the step keeps says how many items were left out.
func TestAFanOutsSpansStopAtAHundredItems(t *testing.T) {
	requests := []fetch.TracedRequest{{Step: "first"}}
	for item := 1; item <= 103; item++ {
		requests = append(requests, fetch.TracedRequest{Step: "each", Item: item})
	}
	untraced, last := chainItemsUntraced(requests)
	if untraced["each"] != 3 || untraced["first"] != 0 || last["each"] != 100 {
		t.Fatalf("untraced %v, last kept %v", untraced, last)
	}
}

// longChain is a report whose every line would run past a block: a long
// step name, a long path and query, long values, a long item error and an
// error of several lines.
func longChain() *fetch.ChainReport {
	long := strings.Repeat("abcdefghij", 12)
	return &fetch.ChainReport{Answer: model.ChainAnswerAll, FailedStep: "detail_of_every_product_in_the_catalogue", Steps: []fetch.ChainStepReport{
		{Name: "first", Method: "GET", URL: "https://dummyjson.com/auth/products?limit=5&select=id&skip=5&" + long, State: fetch.ChainStepOK, Status: 200, Duration: 142 * time.Millisecond,
			Values: []fetch.ChainValueReport{{Name: "ids", Text: "[6,7,8,9,10," + long + "]", Found: true}}},
		{Name: "product", Method: "GET", URL: "https://dummyjson.com/auth/products/6?select=title%2Ccategory%2Cprice%2Cstock%2Crating%2Creviews", State: fetch.ChainStepFailed, ForEach: true, OnItemError: model.ChainItemSkip, ItemsFailed: 1, Duration: 273 * time.Millisecond,
			Items: []fetch.ChainItemReport{{Index: 0, Each: "6", Status: 200}, {Index: 1, Each: long, Error: "received HTTP status 404 " + long}}},
		{Name: "detail_of_every_product_in_the_catalogue", Method: "PATCH", URL: "https://dummyjson.com/" + long, State: fetch.ChainStepTimedOut, Duration: 2100 * time.Millisecond, Deadline: "the trip's deadline", Error: strings.Repeat("context deadline exceeded ", 12)},
	}}
}

// Every line of a block stays inside it: a line is cut to statusviews.LineChars
// characters, its last …, the path of a step's title at its end, so the
// name and the method stay; an error wraps over at most three lines of
// that many.
func TestTheWorkflowDiagramKeepsItsTextInsideTheBlocks(t *testing.T) {
	for _, values := range []bool{false, true} {
		for _, block := range chainBlocks(longChain(), chainDiagramOptions{values: values}) {
			for _, line := range block.Lines {
				if n := len([]rune(line)); n > statusviews.LineChars {
					t.Errorf("a line of %d characters runs past the block: %q", n, line)
				}
			}
		}
	}
	blocks := chainBlocks(longChain(), chainDiagramOptions{values: true})
	if title := blocks[1].Lines[0]; !strings.HasPrefix(title, "product  GET /auth/products/6?select=") || !strings.HasSuffix(title, "…") {
		t.Errorf("the fan-out's title is %q", title)
	}
	if lines := blocks[2].Lines; !strings.HasSuffix(lines[len(lines)-1], "…") || len(lines) != 5 {
		t.Errorf("the timed-out step's error is not cut over three lines: %q", lines)
	}
}

// A step's details on the Collectors page lay its answer out as the page's
// Response does: the status as "200 OK", the answer's headers unindented
// after the request line and the values read, then a blank line and the
// start of the body, with no label. A step with no headers or body, a
// fan-out and a step that had no answer show neither.
func TestAStepsDetailsLayItsAnswerOutAsTheResponseIs(t *testing.T) {
	report := everyChainState()
	report.Steps[0].Headers = http.Header{"Content-Type": {"application/json"}, "X-Ratelimit-Remaining": {"43"}}
	report.Steps[0].Excerpt = `{"jobs":[{"name":"api"},{"name":"web"}]}`
	report.Steps[0].Bytes = 40
	details := chainDetails(report, func(string, string) bool { return false })
	want := []string{
		"GET https://api.example/jobs?token=<redacted> -> 200 OK in 12ms, 40 bytes",
		`read: jobs=["api","web"], token=***`,
		"",
		"Content-Type: application/json",
		"X-Ratelimit-Remaining: 43",
		"",
		`{"jobs":[{"name":"api"},{"name":"web"}]}`,
	}
	if got := details[0].Lines; !slices.Equal(got, want) {
		t.Errorf("the first step's details are\n%q\nwant\n%q", got, want)
	}
	if got := details[2].Lines; !slices.Equal(got, []string{"POST https://api.example/detail -> 500 Internal Server Error in 0s, 0 bytes", "error: received HTTP status 500"}) {
		t.Errorf("a step with neither headers nor body: %q", got)
	}
	for _, step := range details {
		for _, line := range step.Lines {
			if strings.HasPrefix(line, "answer: ") || strings.HasPrefix(line, "  ") {
				t.Errorf("step %s has the line %q", step.ID, line)
			}
		}
	}
}

// The workflow diagram is drawn 560 units wide; in a box narrower than that it
// shrinks rather than making the page scroll sideways, and on a phone's page,
// where its text would be too small to read, the steps are cards instead.
func TestTheWorkflowDiagramFitsANarrowPage(t *testing.T) {
	if !strings.Contains(statusviews.DiagramStyle, "svg.chain-diagram{max-width:100%;height:auto}") {
		t.Error("the diagram's style does not fit it to its box")
	}
	if _, narrow, ok := strings.Cut(statusviews.DiagramStyle, "@media screen and (max-width:40em){"); !ok || !strings.Contains(narrow, "svg.chain-diagram{display:none}") || !strings.Contains(narrow, "ol.chain-steps{position:static") {
		t.Error("a narrow page does not show the steps as cards in place of the diagram")
	}
}

// A step its when skipped is drawn grey, with the condition, and links to its
// details, which give the whole condition; the text report says the same.
func TestAStepItsConditionSkippedIsDrawnAsSkipped(t *testing.T) {
	report := &fetch.ChainReport{Answer: model.ChainAnswerLast, Steps: []fetch.ChainStepReport{
		{Name: "first", Method: "GET", URL: "https://api.example/car", State: fetch.ChainStepOK, Status: 200, Requests: 1},
		{Name: "wake", Method: "POST", When: "$chain.state\n  == \"asleep\"", State: fetch.ChainStepSkipped},
	}}
	html := string(chainDiagram(report, chainDiagramOptions{values: true, links: true}))
	for _, want := range []string{`<rect class="chain-block chain-skipped"`, "when: $chain.state == &#34;asleep&#34;", `<li class="chain-card chain-card-skipped"><span class="chain-line">wake  POST</span>`, `href="#chain-step-wake"`} {
		if !strings.Contains(html, want) {
			t.Errorf("no %q in\n%s", want, html)
		}
	}
	if details := chainDetails(report, nil); len(details) != 2 || details[1].Title != "wake: skipped" || !slices.Equal(details[1].Lines, []string{`when: $chain.state == "asleep" gave false, so no request was made`}) {
		t.Errorf("the details of a skipped step: %+v", details)
	}
	if lines := chainLines(report); len(lines) != 2 || lines[1] != `  wake   SKIPPED     when: $chain.state == "asleep"` {
		t.Errorf("the text report's lines: %q", lines)
	}
}
