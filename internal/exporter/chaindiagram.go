package exporter

import (
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// A chained collector's trip (fetch/chain.go) is drawn as a workflow: one
// block per step, in order, with arrows between them. The diagram is shown
// in the debug report of a probe, of the Collectors page's run and of a static
// target's debug run, on the status page for each chained collector's last
// trip, and on the static target status page for each chained target's
// last scrape. The text debug report gives the same chain as one line per
// step (chainLines).
//
// Each block shows the step's name, its method and path with credentials
// masked, its state, its status and its duration, and the names of the
// values it read; the debug report adds their values, a secret one as ***.
// A fan-out is a stacked block saying how many items it asked for, how many
// went through, failed and were cut, and up to 5 failed items. The states:
//
//   - ok: a green border;
//   - failed, or timed out: a red border and tint, with the error, and for
//     a timeout whose deadline ran out;
//   - a fan-out with failures: red under on_item_error: fail, amber under
//     skip;
//   - cut by max_items: an amber note under the block;
//   - skipped by its when: a grey border, with the condition;
//   - not reached: a grey dashed border.
//
// A trip answered from the cache is one grey block. Each state also has its
// word in the block, so the diagram reads in print and for a reader who
// cannot tell the colours apart. The diagram is an SVG the exporter writes,
// with no script, followed by its text equivalent, an ordered list of the
// steps and their states, for screen readers, which a phone shows as cards in
// place of the diagram. In the debug report each
// block links to its step's details below it.

// chainDiagramOptions say what a diagram shows beyond each step's state.
type chainDiagramOptions struct {
	// values shows the values each step read, a secret one as ***, as the
	// debug report does; the status pages show their names alone.
	values bool
	// links makes each block a link to the element of id chainStepID.
	links bool
	// cached, when set, draws the trip as answered from the cache, fetched
	// then.
	cached time.Time
}

// The most lines of a step's error, or of its condition, and the most failed items a block shows.
const (
	maxErrorLines = 3
	maxShownItems = 5
)

// chainStepID is the id of the element of a step's details in a debug
// report, which its block links to.
func chainStepID(name string) string { return "chain-step-" + name }

// chainDiagram is the diagram of report, with its text equivalent, as
// markup for a page's template.
func chainDiagram(report *fetch.ChainReport, options chainDiagramOptions) template.HTML {
	if report == nil {
		return ""
	}
	return statusviews.Diagram(chainBlocks(report, options))
}

// chainDiagramNodes are the elements of the diagram of report.
func chainDiagramNodes(report *fetch.ChainReport, options chainDiagramOptions) []statusviews.Node {
	return statusviews.DiagramNodes(chainBlocks(report, options))
}

// chainBlocks are the blocks of report's diagram.
func chainBlocks(report *fetch.ChainReport, options chainDiagramOptions) []statusviews.Block {
	if !options.cached.IsZero() {
		return []statusviews.Block{{Class: "cached", Word: "from the cache", Lines: []string{
			"from the cache, fetched " + options.cached.Format("15:04:05"),
			fmt.Sprintf("a chain of %d requests, none sent for this answer", len(report.Steps)),
		}}}
	}
	blocks := make([]statusviews.Block, 0, len(report.Steps))
	for i := range report.Steps {
		blocks = append(blocks, stepBlock(&report.Steps[i], report.FailedStep, options))
	}
	return blocks
}

// stepBlock is the block of one step; failedStep is the step the trip failed
// at, whose failed items were not skipped.
func stepBlock(step *fetch.ChainStepReport, failedStep string, options chainDiagramOptions) statusviews.Block {
	block := statusviews.Block{Class: "ok", Word: "ok"}
	if options.links && step.State != fetch.ChainStepNotReached {
		block.Link = chainStepID(step.Name)
	}
	title := step.Name + "  " + step.Method
	if step.URL != "" {
		title += " " + pathOf(step.URL)
	}
	block.Lines = append(block.Lines, fitted(title))
	switch step.State {
	case fetch.ChainStepNotReached:
		block.Class, block.Word = "unreached", "not reached"
		block.Lines = append(block.Lines, "not reached")
		block.Stacked = step.ForEach
		return block
	case fetch.ChainStepSkipped:
		block.Class, block.Word = "skipped", "skipped"
		block.Lines = append(append(block.Lines, "skipped"), wrapped("when: "+oneLine(step.When), statusviews.LineChars, maxErrorLines)...)
		block.Stacked = step.ForEach
		return block
	case fetch.ChainStepTimedOut:
		block.Class, block.Word = "failed", "timed out"
	case fetch.ChainStepFailed:
		block.Class, block.Word = "failed", "failed"
		if step.ForEach && step.OnItemError == model.ChainItemSkip && step.ItemsFailed > 0 && step.Name != failedStep {
			block.Class, block.Word = "warned", "failed items skipped"
		}
	}
	state := block.Word
	if step.State == fetch.ChainStepTimedOut {
		state = "timed out after " + step.Duration.Round(100*time.Millisecond).String()
		if step.Deadline != "" {
			state += ", " + step.Deadline + " ran out"
		}
	}
	if step.Status != 0 && !step.ForEach {
		state += fmt.Sprintf("  status %d", step.Status)
	}
	state += "  " + shownScrapeDuration(step.Duration)
	block.Lines = append(block.Lines, fitted(state))
	if len(step.Values) > 0 {
		block.Lines = append(block.Lines, fitted("read: "+shownValues(step.Values, options.values)))
	}
	if step.ForEach {
		block.Stacked = true
		counts := fmt.Sprintf("%d item%s: %d went through, %d failed", listItems(*step), model.Plural(listItems(*step)), len(step.Items)-step.ItemsFailed-step.ItemsCancelled(), step.ItemsFailed)
		if cancelled := step.ItemsCancelled(); cancelled > 0 {
			counts += fmt.Sprintf(", %d cancelled", cancelled)
		}
		if notAsked := listItems(*step) - len(step.Items); notAsked > 0 {
			counts += fmt.Sprintf(", %d not asked", notAsked)
		}
		block.Lines = append(block.Lines, counts)
		shown := 0
		for _, item := range step.Items {
			if !item.Failed() {
				continue
			}
			if shown == maxShownItems {
				block.Lines = append(block.Lines, fmt.Sprintf("and %d more", step.ItemsFailed-shown))
				break
			}
			block.Lines = append(block.Lines, fitted(fmt.Sprintf("item %d (%s): %s", item.Index+1, item.Each, item.Error)))
			shown++
		}
		if step.ItemsCut > 0 {
			block.Note = fmt.Sprintf("cut at %d of %d (max_items)", step.ItemsTotal-step.ItemsCut, step.ItemsTotal)
		}
	}
	if block.Class != "ok" && step.Error != "" && (!step.ForEach || step.State == fetch.ChainStepTimedOut) {
		block.Lines = append(block.Lines, wrapped(step.Error, statusviews.LineChars, maxErrorLines)...)
	}
	return block
}

// pathOf is a masked URL's path and query, which a block shows: the origin
// is the target's for every step.
func pathOf(shown string) string {
	if i := strings.Index(shown, "://"); i >= 0 {
		if j := strings.IndexByte(shown[i+3:], '/'); j >= 0 {
			return shown[i+3+j:]
		}
		return "/"
	}
	return shown
}

// shownValues are the values a step read: their names, or with values
// their values too, a secret one as ***.
func shownValues(values []fetch.ChainValueReport, withValues bool) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		if !withValues {
			parts = append(parts, v.Name)
			continue
		}
		parts = append(parts, v.Name+"="+shownChainValue(v))
	}
	return strings.Join(parts, ", ")
}

// shownChainValue is a value as a report shows it: *** for a secret one,
// "(not found)" for an optional one not found.
func shownChainValue(v fetch.ChainValueReport) string {
	switch {
	case v.Secret:
		return "***"
	case !v.Found:
		return "(not found)"
	}
	return shownStart(v.Text, 64)
}

// oneLine is a condition on one line, however the configuration writes it.
func oneLine(text string) string { return strings.Join(strings.Fields(text), " ") }

// fitted is a line of a block cut to statusviews.LineChars characters, the last of them
// … when it goes on, so it stays inside the block.
func fitted(line string) string {
	runes := []rune(line)
	if len(runes) <= statusviews.LineChars {
		return line
	}
	return string(runes[:statusviews.LineChars-1]) + "…"
}

// wrapped is text in lines of at most width characters, at most lines of
// them, the last ending with … when text goes on, within the width.
func wrapped(text string, width, lines int) []string {
	var out []string
	runes := []rune(text)
	for len(runes) > 0 && len(out) < lines {
		n := min(width, len(runes))
		if n < len(runes) {
			if space := strings.LastIndex(string(runes[:n]), " "); space > width/2 {
				n = len([]rune(string(runes[:n])[:space])) + 1
			}
		}
		out = append(out, strings.TrimSpace(string(runes[:n])))
		runes = runes[n:]
	}
	if len(runes) > 0 && len(out) > 0 {
		last := []rune(out[len(out)-1])
		out[len(out)-1] = string(last[:min(len(last), width-1)]) + "…"
	}
	return out
}

// chainLines are the chain of a trip as the text debug report gives it: a
// line for each step, its name, its state in capitals when it is not ok,
// and what went wrong or how it went; then its values and, for a fan-out,
// its first items.
func chainLines(report *fetch.ChainReport) []string {
	width := 0
	for _, step := range report.Steps {
		width = max(width, len(step.Name))
	}
	var out []string
	for _, step := range report.Steps {
		state := strings.ToUpper(step.State)
		if step.State == fetch.ChainStepOK {
			state = "ok"
		}
		line := fmt.Sprintf("  %-*s  %-11s", width, step.Name, state)
		switch {
		case step.State == fetch.ChainStepSkipped:
			line += " when: " + shownStart(oneLine(step.When), 128)
		case !step.Reached():
		case step.ForEach && step.State != fetch.ChainStepTimedOut:
			line += fmt.Sprintf(" %d item%s, %d failed", listItems(step), model.Plural(listItems(step)), step.ItemsFailed)
			if step.OnItemError == model.ChainItemSkip && step.ItemsFailed > 0 && step.Name != report.FailedStep {
				line += " and skipped"
			}
			if cancelled := step.ItemsCancelled(); cancelled > 0 {
				line += fmt.Sprintf(", %d cancelled", cancelled)
			}
			if notAsked := listItems(step) - len(step.Items); notAsked > 0 {
				line += fmt.Sprintf(", %d not asked", notAsked)
			}
			line += ", in " + shownScrapeDuration(step.Duration)
		case step.Error != "":
			line += " " + step.Error
		default:
			line += fmt.Sprintf(" %s %s -> %d in %s, %d bytes", step.Method, step.URL, step.Status, shownScrapeDuration(step.Duration), step.Bytes)
		}
		out = append(out, strings.TrimRight(line, " "))
		if !step.Reached() {
			continue
		}
		indent := strings.Repeat(" ", width+4)
		if len(step.Values) > 0 {
			out = append(out, indent+"read: "+shownValues(step.Values, true))
		}
		if step.ItemsCut > 0 {
			out = append(out, fmt.Sprintf("%scut at %d of %d (max_items)", indent, step.ItemsTotal-step.ItemsCut, step.ItemsTotal))
		}
		for i, item := range step.Items {
			if i == maxShownItems {
				out = append(out, fmt.Sprintf("%sand %d more item%s, %d of them failed", indent, len(step.Items)-i, model.Plural(len(step.Items)-i), failedAfter(step.Items, i)))
				break
			}
			outcome := fmt.Sprintf("%d in %s", item.Status, shownScrapeDuration(item.Duration))
			if item.Error != "" {
				outcome = item.Error
			}
			out = append(out, fmt.Sprintf("%sitem %d (%s): %s %s -> %s", indent, item.Index+1, shownStart(item.Each, 64), step.Method, item.URL, outcome))
		}
	}
	return out
}

// chainVia is what the Requests section of a debug report adds to a
// request a chain made: its step, and its fan-out item.
func chainVia(req fetch.TracedRequest) string {
	switch {
	case req.Step == "":
		return ""
	case req.Item > 0:
		return fmt.Sprintf(" (step %s, item %d)", req.Step, req.Item)
	}
	return " (step " + req.Step + ")"
}

// failedAfter counts the items from i on that failed.
func failedAfter(items []fetch.ChainItemReport, i int) int {
	n := 0
	for _, item := range items[i:] {
		if item.Failed() {
			n++
		}
	}
	return n
}

// debugChainStep is a step's details in the Collectors page's report, under
// the id its block links to: its title and its lines, which the page sets
// as text.
type debugChainStep struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Lines []string `json:"lines"`
}

// chainDetails are the details of each step of report below its diagram in
// the Collectors page's report: its condition, what it sent and its status, an error, the values
// it read, then its answer laid out as the page's Response is, its headers,
// a blank line and the start of its body; for a fan-out, each item, those
// that failed first. configured says which query values the configuration
// set, which are shown (fetch.ConfiguredQuery).
func chainDetails(report *fetch.ChainReport, configured func(name, value string) bool) []debugChainStep {
	var out []debugChainStep
	for _, step := range report.Steps {
		if step.State == fetch.ChainStepNotReached {
			continue
		}
		// The whole condition, which the diagram may show the start of alone.
		var lines []string
		if step.When != "" && step.State != fetch.ChainStepSkipped {
			lines = append(lines, "when: "+oneLine(step.When))
		}
		if step.State == fetch.ChainStepSkipped {
			out = append(out, debugChainStep{ID: chainStepID(step.Name), Title: step.Name + ": " + step.State, Lines: []string{"when: " + oneLine(step.When) + " gave false, so no request was made"}})
			continue
		}
		answered := !step.ForEach && step.Status != 0
		if !step.ForEach && !answered {
			lines = append(lines, fmt.Sprintf("%s %s -> no answer", step.Method, redact.RequestURL(step.URL, configured)))
		} else if answered {
			status := strings.TrimSpace(fmt.Sprintf("%d %s", step.Status, http.StatusText(step.Status)))
			lines = append(lines, fmt.Sprintf("%s %s -> %s in %s, %d bytes", step.Method, redact.RequestURL(step.URL, configured), status, shownScrapeDuration(step.Duration), step.Bytes))
		}
		if step.Error != "" {
			lines = append(lines, "error: "+step.Error)
		}
		if len(step.Values) > 0 {
			lines = append(lines, "read: "+shownValues(step.Values, true))
		}
		if answered {
			if headers := headerLines(step.Headers); len(headers) > 0 {
				lines = append(lines, "")
				lines = append(lines, headers...)
			}
			if step.Excerpt != "" {
				lines = append(lines, "", shownStart(step.Excerpt, 512))
			}
		}
		if step.ItemsCut > 0 {
			lines = append(lines, fmt.Sprintf("cut at %d of %d (max_items)", step.ItemsTotal-step.ItemsCut, step.ItemsTotal))
		}
		items := append([]fetch.ChainItemReport(nil), step.Items...)
		// The items that failed first, each group in order.
		sortItemsFailedFirst(items)
		for _, item := range items {
			outcome := fmt.Sprintf("%d in %s", item.Status, shownScrapeDuration(item.Duration))
			if item.Error != "" {
				outcome = item.Error
			}
			lines = append(lines, fmt.Sprintf("item %d (%s): %s %s -> %s", item.Index+1, shownStart(item.Each, 64), step.Method, redact.RequestURL(item.URL, configured), outcome))
		}
		out = append(out, debugChainStep{ID: chainStepID(step.Name), Title: step.Name + ": " + step.State, Lines: lines})
	}
	return out
}

// sortItemsFailedFirst puts the items that failed first, then those that
// were cancelled, keeping the order of each group.
func sortItemsFailedFirst(items []fetch.ChainItemReport) {
	rank := func(item fetch.ChainItemReport) int {
		switch {
		case item.Failed():
			return 0
		case item.Cancelled():
			return 1
		}
		return 2
	}
	slices.SortStableFunc(items, func(a, b fetch.ChainItemReport) int { return rank(a) - rank(b) })
}

// listItems is how many items a fan-out step had to ask for: its list's
// entries, but those max_items cut. An item that failed under on_item_error
// fail stops those not begun yet, so fewer may have been asked
// (len(step.Items)); the count is the list's, as the step's error says it
// ("item 2 of 3"), however many had begun when one failed.
func listItems(step fetch.ChainStepReport) int { return step.ItemsTotal - step.ItemsCut }
