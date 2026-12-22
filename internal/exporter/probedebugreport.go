package exporter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// report renders the trace, with the series the run made last.
func (t *probeTrace) report(p debugProbe, verdict string, answer *model.MetricSet, took time.Duration, findings []transform.LintFinding) []byte {
	// The exposition is what a probe serves, to the byte, unless a line of it
	// is cut, which makes it no exposition; the section then says so before
	// it. It is not written to the report to be cut there, because the report
	// would then hold every long line of it twice.
	var exposition []byte
	if answer != nil && len(answer.Metrics) > 0 {
		exposition = debugExposition(answer)
	}
	long := longLines(exposition)
	var b bytes.Buffer
	t.reportHead(&b, p, verdict, answer, long, took, findings)
	if long == 0 {
		b.Write(exposition)
	} else {
		appendCutLines(&b, exposition)
	}
	return b.Bytes()
}

// reportHead renders the trace up to the series the run made, and says that
// long lines of them are cut, or that there are none. Its lines are cut
// where they are longer than a line may be (cutLongLines), but for the
// body's: those before the body when the body is to be written, and those
// after it at the end.
func (t *probeTrace) reportHead(b *bytes.Buffer, p debugProbe, verdict string, answer *model.MetricSet, long int, took time.Duration, findings []transform.LintFinding) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// uncut is where the lines not yet looked at for their length start.
	uncut := 0
	c := p.collector
	writeReportHead(b, p, verdict, took)
	if t.connection != "" {
		b.WriteString(t.connection)
		b.WriteString("\n")
	}
	configured := fetch.ConfiguredQuery(p.slotOf())
	writeRequests(b, p, t.requests.Requests(), configured)

	if t.chain != nil {
		// The chain step by step, with what each read: the text form of
		// the workflow diagram (chaindiagram.go).
		b.WriteString("\nChain\n")
		for _, line := range chainLines(t.chain) {
			b.WriteString(line)
			b.WriteString("\n")
		}
	}

	b.WriteString("\nResponse\n")
	if t.response == nil {
		b.WriteString("  none\n")
	} else if writeResponse(b, t.response, configured, fetch.ResponseLimit(c)) {
		// The body is shown as it is, up to its own bound.
		cutLongLines(b, uncut)
		writeBody(b, t.response.Body, t.convertedFrom)
		uncut = b.Len()
	}

	b.WriteString("\nStages\n")
	for _, s := range t.steps {
		line := fmt.Sprintf("  %-12s %-10s %8s", s.stage, s.outcome, s.took.Round(time.Millisecond))
		if s.note != "" {
			line += "  " + s.note
		}
		b.WriteString(strings.TrimRight(line, " "))
		b.WriteString("\n")
	}

	if t.transform != nil || len(t.failures) > 0 {
		b.WriteString("\nTransform\n")
		writeTransform(b, c, t.transform, t.failures, t.derivedAbsent, t.decoded)
	}

	b.WriteString("\nLogs\n")
	if t.logs.Len() == 0 {
		b.WriteString("  none\n")
	}
	for line := range strings.SplitSeq(strings.TrimRight(t.logs.String(), "\n"), "\n") {
		if line != "" {
			b.WriteString("  ")
			b.WriteString(line)
			b.WriteString("\n")
		}
	}

	writeLint(b, c, findings)

	if p.static != nil {
		b.WriteString("\nMetrics the scrape would have published, without its health series\n")
	} else {
		b.WriteString("\nMetrics a probe would have served\n")
	}
	if answer == nil || len(answer.Metrics) == 0 {
		b.WriteString("  none\n")
	} else if long > 0 {
		served := "a probe serves them whole"
		if p.static != nil {
			served = "the endpoint serves them whole"
		}
		fmt.Fprintf(b, "  Lines longer than %d bytes are cut below (%d of them), so this is not valid exposition as it stands; %s.\n", debugLineLimit, long, served)
	}
	cutLongLines(b, uncut)
}

// writeReportHead writes whose the run is, how long it took, what it would
// have answered (verdict), and what a debug run leaves out.
func writeReportHead(b *bytes.Buffer, p debugProbe, verdict string, took time.Duration) {
	b.WriteString(p.whose())
	b.WriteString("\n")
	switch {
	case p.kind == debugKindPage && p.static != nil:
		fmt.Fprintf(b, "Took %s. The scrape would have published %s.\n", took.Round(time.Millisecond), verdict)
		b.WriteString(debugPageRunLine)
	case p.kind == debugKindPage:
		fmt.Fprintf(b, "Took %s. A probe would have answered %s.\n", took.Round(time.Millisecond), verdict)
		b.WriteString(debugPageRunLine)
	case p.static != nil:
		fmt.Fprintf(b, "Took %s. The scrape would have published %s.\n", took.Round(time.Millisecond), verdict)
		b.WriteString("A debug scrape skips the response cache, publishes nothing on the endpoint, records no self-metric but http_exporter_debug_runs_total and exports nothing over OTLP.\n")
	default:
		fmt.Fprintf(b, "Took %s. A probe would have answered %s.\n", took.Round(time.Millisecond), verdict)
		b.WriteString("A debug probe skips the response cache, shares no trip, records no self-metric but http_exporter_debug_runs_total and exports nothing over OTLP.\n")
	}
	if p.backingOff != "" {
		b.WriteString(p.backingOff)
		b.WriteString(" This run contacted it all the same, and changes nothing of that.\n")
	}
}

// writeRequests writes the Requests section: each request the run sent, its
// URL with the values of the query pairs configured shown and the others
// masked (fetch.ConfiguredQuery), its headers and what came of it, and the
// retries of the collector that made them.
func writeRequests(b *bytes.Buffer, p debugProbe, requests []fetch.TracedRequest, configured func(name, value string) bool) {
	b.WriteString("\nRequests\n")
	if len(requests) == 0 {
		if p.requestURL != "" {
			fmt.Fprintf(b, "  %s %s\n", p.method, p.requestURL)
		} else {
			b.WriteString("  none sent\n")
		}
	}
	// The values of the query pairs the configuration of the collector that
	// made the requests set are shown, every other masked
	// (fetch.ConfiguredQuery).
	for i, req := range requests {
		via := ""
		if req.Page > 0 {
			via = fmt.Sprintf(" (page %d)", req.Page)
		}
		via += chainVia(req)
		if req.Redirect {
			via += " (redirect)"
		}
		if req.Login {
			via += " (login)"
		}
		outcome := req.Outcome
		if outcome == "" {
			outcome = "no answer"
		} else {
			outcome += " in " + req.Duration.Round(time.Millisecond).String()
		}
		fmt.Fprintf(b, "  %d. %s %s%s -> %s\n", i+1, req.Method, shownStart(fetch.RedactRequestURL(req.URL, configured), debugURLLimit), via, outcome)
		writeHeaders(b, req.Header, "     ")
		if len(req.Withheld) > 0 {
			// The names only: the values were not sent, and are not shown.
			fmt.Fprintf(b, "     not sent: %s — %s\n", strings.Join(req.Withheld, ", "), req.WithheldWhy)
		}
		if req.Wait != "" {
			fmt.Fprintf(b, "     %s\n", req.Wait)
		}
	}
	// Which answers are retried is the setting of the collector that made
	// the requests, or a static target's, rather than anything the requests
	// show: it says why an answer was or was not asked for again.
	if requester := p.slotOf(); requester != nil && len(requests) > 0 {
		if retries := fetch.RetriesOf(requester, p.overrides); retries != "" {
			fmt.Fprintf(b, "  Retries: %s.\n", retries)
		}
	}
}

// writeLint writes the Lint section: the metric lint's advice, one finding
// a line, and the rules lint.ignore silences.
func writeLint(b *bytes.Buffer, c *model.Collector, findings []transform.LintFinding) {
	b.WriteString("\nLint\n")
	if len(findings) == 0 {
		b.WriteString("  none\n")
	}
	for _, f := range findings {
		b.WriteString("  ")
		b.WriteString(f.String())
		b.WriteString("\n")
	}
	if len(c.Lint.Ignore) > 0 {
		fmt.Fprintf(b, "  Not applied, as lint.ignore asks: %s\n", strings.Join(c.Lint.Ignore, ", "))
	}
}

// cutLongLines escapes and cuts the lines of the report from the byte uncut
// on: a control character or a byte that is not UTF-8, of a target's text
// such as a status line's reason or an ftp reply, is escaped (escapedLines),
// so the report is UTF-8 text a terminal shows rather than acts on, and a
// line longer than debugLineLimit is cut (appendCutLines). A report without
// either, as nearly every report is, is only read and left as it was written.
func cutLongLines(b *bytes.Buffer, uncut int) {
	written := b.Bytes()[uncut:]
	escaped := escapedLines(written)
	if escaped == nil {
		if longLines(written) == 0 {
			return
		}
		escaped = bytes.Clone(written)
	}
	b.Truncate(uncut)
	appendCutLines(b, escaped)
}

// escapedLines is text with each line escaped (shownLine), or nil when no
// line holds anything to escape.
func escapedLines(text []byte) []byte {
	if utf8.Valid(text) && !bytes.ContainsFunc(text, lineControl) {
		return nil
	}
	var out bytes.Buffer
	for len(text) > 0 {
		line, rest, ended := bytes.Cut(text, []byte("\n"))
		out.WriteString(shownLine(string(line)))
		if ended {
			out.WriteByte('\n')
		}
		text = rest
	}
	return out.Bytes()
}

// lineControl says whether a report escapes r in its text: as in a header's
// value (headerControl), but for the newlines that end its lines.
func lineControl(r rune) bool {
	return r != '\n' && headerControl(r)
}

// shownLine is a line of the report with its control characters and the
// bytes that are not UTF-8 escaped, as a header's value is
// (shownHeaderValue). A carriage return that ends it, of a body whose lines
// end in CRLF, is kept, since it moves nothing a terminal shows.
func shownLine(line string) string {
	if text, crlf := strings.CutSuffix(line, "\r"); crlf {
		return shownHeaderValue(text) + "\r"
	}
	return shownHeaderValue(line)
}

// appendCutLines appends text to the report line by line. A line of
// debugLineLimit bytes or fewer is appended as it is. A longer one is
// appended as its first debugLineLimit bytes (shownHead) and its length, as a
// failure's text says where it was cut (model.CutMark).
func appendCutLines(b *bytes.Buffer, text []byte) {
	for len(text) > 0 {
		line, rest, ended := bytes.Cut(text, []byte("\n"))
		if len(line) > debugLineLimit {
			b.Write(line[:shownHead(line, debugLineLimit)])
			b.WriteString(model.CutMark(len(line), false))
		} else {
			b.Write(line)
		}
		if ended {
			b.WriteByte('\n')
		}
		text = rest
	}
}

// longLines counts the lines of text that are longer than debugLineLimit.
func longLines(text []byte) (long int) {
	for len(text) > 0 {
		line, rest, _ := bytes.Cut(text, []byte("\n"))
		if len(line) > debugLineLimit {
			long++
		}
		text = rest
	}
	return long
}

// shownStart is text when it is no longer than limit bytes, and otherwise
// its first limit bytes (shownHead) and its length. The cut text is made
// anew, and holds nothing of the text it was cut from.
func shownStart(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:shownHead(text, limit)] + model.CutMark(len(text), false)
}

// shownHead is how many bytes of a text longer than limit a report shows. It
// is limit, or up to three fewer where the cut would fall inside a character,
// as a failure's text is cut (model.HeadOf). Where that ends inside a
// <redacted>, it is the few bytes more that show it whole, since `token=<red`
// reads as the start of a token.
func shownHead[T ~string | ~[]byte](text T, limit int) int {
	head := limit
	for start := limit; start > 0 && start > limit-utf8.UTFMax; start-- {
		if utf8.RuneStart(text[start]) {
			head = start
			break
		}
	}
	for had := 1; had < len(fetch.Redacted) && had <= head; had++ {
		if rest := len(fetch.Redacted) - had; len(text)-head >= rest && string(text[head-had:head+rest]) == fetch.Redacted {
			return head + rest
		}
	}
	return head
}

// writeResponse renders the response as the target sent it: its status and
// headers, and a directory's files. It reports whether the response has a
// body for writeBody to render after them, which a directory has not.
func writeResponse(b *bytes.Buffer, r *fetch.HTTPResponse, configured func(name, value string) bool, limit int64) (body bool) {
	switch {
	case r.GRPCCode != nil:
		fmt.Fprintf(b, "  gRPC status %d\n", *r.GRPCCode)
	case r.NoStatus:
	case r.StatusCode != 0:
		fmt.Fprintf(b, "  Status %d %s\n", r.StatusCode, http.StatusText(r.StatusCode))
	}
	for _, line := range tripLines(r, configured) {
		fmt.Fprintf(b, "  %s\n", line)
	}
	if p := r.Pages; p != nil && (len(p.Pages) > 1 || p.MoreLeft) {
		b.WriteString(pagesLine(p))
	}
	if r.Directory == nil {
		fmt.Fprintf(b, "  %s\n", responseSize(len(r.Body), limit))
	}
	if len(r.Headers) > 0 {
		b.WriteString("  Headers\n")
		writeHeaders(b, r.Headers, "    ")
	}
	if d := r.Directory; d != nil {
		writeDirectory(b, d)
		return false
	}
	return true
}

// responseSize says how large a body is against the collector's response
// limit, which tells how much room a target's answers leave before the
// limit fails them.
func responseSize(size int, limit int64) string {
	return fmt.Sprintf("Size %d bytes, %.0f%% of the response limit, %d bytes", size, 100*float64(size)/float64(limit), limit)
}

// tripLines are the jq variables that describe the request apart from its
// answer, each as its name and its value as JSON, for the request of an http
// or graphite collector (fetch.HTTPTrip). They are what the rules read of it
// beside the status, which a report shows. $url is shown as the rules read
// it: its query values are masked as the report masks a request's, except
// that configured ones say the configuration set them, and it is cut as a
// request line is. It is not parsed again, because that would change its
// path's escapes (fetch.RedactShownURLQuery).
func tripLines(r *fetch.HTTPResponse, configured func(name, value string) bool) []string {
	if r.Trip == nil {
		return nil
	}
	var lines []string
	for _, v := range []struct {
		name  string
		value any
	}{{"$timings", r.Trip.JQTimings()}, {"$tls", r.Trip.JQTLS()}, {"$url", shownStart(fetch.RedactShownURLQuery(r.Trip.ShownURL(), configured), debugURLLimit)}, {"$redirects", r.Trip.JQRedirects()}, {"$http_version", r.Trip.JQHTTPVersion()}, {"$remote_ip", r.Trip.JQRemoteIP()}} {
		// As written, not escaped for HTML: the <redacted> of a masked
		// query value reads as it is.
		var value bytes.Buffer
		encoder := json.NewEncoder(&value)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(v.value)
		lines = append(lines, v.name+" "+strings.TrimSuffix(value.String(), "\n"))
	}
	return lines
}

// writeDirectory renders a directory read as its files.
func writeDirectory(b io.Writer, d *fetch.DirectoryRead) {
	fmt.Fprintf(b, "  Directory %s, %d files read\n", d.Path, len(d.Files))
	for _, f := range d.Files {
		if f.Err != nil {
			fmt.Fprintf(b, "    %s: %v\n", f.Name, f.Err)
			continue
		}
		size := 0
		if f.Response != nil {
			size = len(f.Response.Body)
		}
		fmt.Fprintf(b, "    %s: %d bytes\n", f.Name, size)
	}
	for _, name := range d.Skipped {
		fmt.Fprintf(b, "    %s: skipped, over request.max_files\n", name)
	}
}

// pagesLine says what of request.pagination's pages the response is: all
// of them merged, with the status and headers of the first, or the page
// whose status failed the trip; and that the pages stopped at max_pages.
func pagesLine(p *fetch.PagesRead) string {
	line := fmt.Sprintf("  Page %d of request.pagination, whose status the collector does not accept", len(p.Pages))
	if p.Merged {
		line = fmt.Sprintf("  %d pages of request.pagination merged into one document; the status and headers are the first page's", len(p.Pages))
		if len(p.Pages) == 1 {
			line = "  1 page of request.pagination"
		}
	}
	if p.MoreLeft {
		line += ", stopped at request.pagination.max_pages with another page to come"
	}
	return line + "\n"
}

// writeBody renders a body, up to debugBodyLimit, text only. The report is
// UTF-8, so it cannot show the bytes of a body in another encoding as they
// are. Such a body is shown as the same text in UTF-8, under a line that gives
// its size as sent and says what it was converted from. convertedFrom, when
// not empty, is the encoding the body was converted from before it was
// decoded. The report says so, since the rules read the converted text and
// not the bytes shown.
func writeBody(b *bytes.Buffer, body []byte, convertedFrom string) {
	shown := shownBody(body, convertedFrom)
	if !shown.text {
		fmt.Fprintf(b, "  Body: %d bytes, not text\n", len(body))
		return
	}
	note := ""
	if shown.convertedFrom != "" {
		note = " in " + shown.convertedFrom + ", converted to UTF-8 before decoding and shown here as UTF-8"
	}
	fmt.Fprintf(b, "  Body: %d bytes%s\n", len(body), note)
	// It is shown as it is, but for its control characters, such as an
	// escape sequence that a terminal would act on (shownLine).
	for line := range strings.SplitSeq(strings.TrimRight(string(shown.shown), "\n"), "\n") {
		b.WriteString("    ")
		b.WriteString(shownLine(line))
		b.WriteString("\n")
	}
	if shown.cut {
		fmt.Fprintf(b, "    ... cut at %d bytes\n", debugBodyLimit)
	}
}

// debugBody is a body as a report shows it: up to debugBodyLimit of it,
// cut said, and when it was converted from another encoding before it was
// decoded, as the same text in UTF-8.
type debugBody struct {
	shown         []byte
	text, cut     bool
	convertedFrom string
}

// shownBody is body as a report shows it (debugBody).
func shownBody(body []byte, convertedFrom string) debugBody {
	out := debugBody{shown: body}
	if convertedFrom != "" {
		if text, err := decode.TextFrom(body, convertedFrom); err == nil {
			out.shown, out.convertedFrom = text, convertedFrom
		}
	}
	out.cut = len(out.shown) > debugBodyLimit
	if out.cut {
		out.shown = out.shown[:debugBodyLimit]
		// A character cut in two at the limit is dropped, not shown broken.
		for i := 0; i < utf8.UTFMax && len(out.shown) > 0 && !utf8.Valid(out.shown); i++ {
			out.shown = out.shown[:len(out.shown)-1]
		}
	}
	out.text = utf8.Valid(out.shown)
	return out
}

// writeTransform renders the series each metric got, with a derived one
// marked with what it computes. It also renders the rules and derived entries
// that got none, a derived entry with its operands that had no series
// (absent), and the rules that carried on without some. Each rule is shown by
// itself, under its metric name, and with its expression, and its items when
// it has any, where several of the collector's rules export the name
// (sharedRuleNames). A prometheus rule without a name is shown as that.
func writeTransform(b *bytes.Buffer, c *model.Collector, set *model.MetricSet, failures []transform.RuleFailure, absent map[string][]string, decoded string) {
	if decoded != "" {
		fmt.Fprintf(b, "  %s transform of a %s response\n", c.Transform.Type, decoded)
	}
	counts := map[string]int{}
	var order []string
	if set != nil {
		for _, m := range set.Metrics {
			if _, seen := counts[m.Name]; !seen {
				order = append(order, m.Name)
			}
			counts[m.Name]++
		}
	}
	// A derived family is marked as one, with what it computes, so it is
	// not looked for among the rules (transform/derived.go).
	// An entry whose name the target's own series have failed and made
	// none, so the series of that name are not marked as its.
	derived := map[string]string{}
	var derivedNone []string
	for i := range c.Derived {
		if d := &c.Derived[i]; !d.Hidden {
			name := transform.ExportedMetricName(c, d.Name)
			failed := slices.ContainsFunc(failures, func(f transform.RuleFailure) bool { return f.Metric == d.Name })
			if !failed || counts[name] == 0 {
				derived[name] = transform.DescribeDerived(d)
			}
			if counts[name] == 0 {
				none := name
				if operands := absent[d.Name]; len(operands) > 0 {
					parts := make([]string, len(operands))
					for j, operand := range operands {
						parts[j] = "operand " + operand + ": no series"
					}
					none += " (" + strings.Join(parts, "; ") + ")"
				}
				derivedNone = append(derivedNone, none)
			}
		}
	}
	if len(order) == 0 {
		b.WriteString("  no series\n")
	} else {
		b.WriteString("  Series by metric\n")
		for _, name := range order {
			line := fmt.Sprintf("    %s: %d", shownStart(name, debugNameLimit), counts[name])
			if what, ok := derived[name]; ok {
				line += " (derived: " + what + ")"
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
	if len(derivedNone) > 0 {
		b.WriteString("  Derived entries that gave no series: ")
		b.WriteString(strings.Join(derivedNone, ", "))
		b.WriteString("\n")
	}
	var empty []string
	seen := map[string]bool{}
	for _, rule := range c.Metrics {
		// The series are named as they are exported, so the rule is looked
		// for, and listed, by the name its series are exported under.
		name := transform.ExportedMetricName(c, rule.Name)
		if rule.Name == "" || seen[name] || counts[name] > 0 {
			continue
		}
		seen[name] = true
		empty = append(empty, name)
	}
	if len(empty) > 0 && c.Transform.Type != "prometheus" {
		b.WriteString("  Rules that gave no series: ")
		b.WriteString(strings.Join(empty, ", "))
		b.WriteString("\n")
	}
	if len(failures) > 0 {
		b.WriteString("  Rules that carried on without some series\n")
		var shared sharedRuleNames
		for _, f := range failures {
			rule := f.Metric
			if rule == "" {
				// A prometheus rule may have no name, and a line that
				// began with nothing would not read as a rule's.
				rule = "rule without a name"
			}
			if shared.has(c, f.Metric) {
				rule += fmt.Sprintf(" (expression %q", f.Expression)
				if f.Items != "" {
					rule += fmt.Sprintf(", items %q", f.Items)
				}
				rule += ")"
			}
			line := fmt.Sprintf("    %s: %d failed", rule, f.Failures)
			if f.Missing > 0 {
				line += fmt.Sprintf(", %d of them missing values", f.Missing)
			}
			if f.First != nil {
				line += "; first: " + f.First.Error()
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
	}
}

// writeHeaders renders headers, sorted, their credentials redacted: the
// first debugHeaderLimit of them, each value by no more than its first
// debugHeaderValueLimit bytes, and how many there are when there are more.
func writeHeaders(b *bytes.Buffer, h http.Header, indent string) {
	for _, line := range headerLines(h) {
		b.WriteString(indent)
		b.WriteString(line)
		b.WriteString("\n")
	}
}

// headerLines are headers as a report lists them, a line each (writeHeaders).
func headerLines(h http.Header) []string {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	sort.Strings(names)
	var lines []string
	headers := 0
	for _, name := range names {
		for _, value := range h[name] {
			if headers++; headers <= debugHeaderLimit {
				lines = append(lines, name+": "+shownStart(shownHeaderValue(fetch.RedactHeaderValue(name, value)), debugHeaderValueLimit))
			}
		}
	}
	if headers > debugHeaderLimit {
		lines = append(lines, fmt.Sprintf("... (%d headers)", headers))
	}
	return lines
}

// shownHeaderValue is a header's value as a report writes it. A control
// character other than a tab is written as Go writes it in a quoted string
// (\r, \x01 or \u0085), and a byte that is not UTF-8 as \xff, so the report
// is the UTF-8 text its Content-Type says, and the rest as it is. An HTTP
// answer's header holds no control character, since net/http refuses them,
// but may hold bytes past ASCII that are not UTF-8, as Latin-1 text is. A
// tcp answer's X-Tcp-Greeting holds what the server greeted with. That may
// hold a carriage return or an escape sequence that a terminal would act on
// or that would end the report's line.
func shownHeaderValue(value string) string {
	if utf8.ValidString(value) && !strings.ContainsFunc(value, headerControl) {
		return value
	}
	var b strings.Builder
	for i := 0; i < len(value); {
		r, size := utf8.DecodeRuneInString(value[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, "\\x%02x", value[i])
		case headerControl(r):
			quoted := strconv.QuoteRune(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		default:
			b.WriteString(value[i : i+size])
		}
		i += size
	}
	return b.String()
}

// headerControl says whether a report escapes r in a header's value: a C0
// or C1 control character, or DEL, but not a tab, which a header may hold.
func headerControl(r rune) bool {
	return r != '\t' && unicode.IsControl(r)
}

// orNone is s, or "(none)" when it is empty.
func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
