package exporter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
)

// The bounds of a debug report (probedebug.go): no line of it but the
// body's is longer than debugLineLimit, a request's URL, a metric's name and
// a header's value are shown by their start and their length, and the
// headers are listed up to debugHeaderLimit. The tests here run in every
// build: they probe a request type of their own (registerShapedType), whose
// answer is whatever a test gives it.

// debugTrip is a debug probe's trip as serveDebugProbe makes it, kept so
// that its report can be written again.
type debugTrip struct {
	trace   *probeTrace
	probe   debugProbe
	verdict string
	answer  *model.MetricSet
}

// debugTripTook is how long every trip of these tests is said to have
// taken, so that two reports of one trip differ in nothing else.
const debugTripTook = 1500 * time.Millisecond

func (d debugTrip) report() string {
	return string(d.trace.report(d.probe, d.verdict, d.answer, debugTripTook, nil))
}

// debugTripOf makes the trip of a debug probe of collector at target, with
// the probe's other parameters in query, as probeHandler and serveDebugProbe
// make it.
func debugTripOf(t *testing.T, server *Server, collector, target string, query url.Values) debugTrip {
	t.Helper()
	cfg, _ := server.manager.InForce()
	c := model.CollectorByName(cfg, collector)
	if c == nil {
		t.Fatalf("no collector %q", collector)
	}
	overrides, err := fetch.ParseRequestOverrides(query)
	if err != nil {
		t.Fatal(err)
	}
	p := debugProbe{
		upstreamProbe: upstreamProbe{collector: c, target: target, logTarget: fetch.DisplayTarget(c, target), overrides: overrides},
		method:        fetch.RequestMethodFor(c, overrides),
	}
	if label, err := fetch.RequestLabelFor(target, c, overrides); err == nil {
		p.requestURL = label
	}
	ctx, trace := newProbeTrace(context.Background())
	if limited := server.trips.tryAcquire(collector, maxConcurrentProbes(c)); limited != nil {
		t.Fatal(limited.message)
	}
	verdict, answer, _, _ := server.debugTrip(ctx, trace, p)
	return debugTrip{trace: trace, probe: p, verdict: verdict, answer: answer}
}

// lineLimit is the bound of a report's line as the documentation gives it,
// written out here so that the tests do not follow the constant wherever it
// goes.
const lineLimit = 8192

// cutAsDocumented is a report with the line rule applied to it as the
// documentation states the rule, by the test's own reading of it: every
// line outside the body that is longer than 8,192 bytes is its first 8,192
// bytes, or fewer where that would end inside a character, and `... (N
// bytes)` with its whole length. The body's lines are those from the line
// that gives its size to the heading of the stages.
func cutAsDocumented(report string) string {
	var b strings.Builder
	body := false
	for _, line := range strings.SplitAfter(report, "\n") {
		text := strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(text, "  Body: "):
			body = true
		case text == "Stages":
			body = false
		}
		if body || len(text) <= lineLimit {
			b.WriteString(line)
			continue
		}
		head := lineLimit
		for head > lineLimit-utf8.UTFMax && !utf8.RuneStart(text[head]) {
			head--
		}
		fmt.Fprintf(&b, "%s... (%d bytes)%s", text[:head], len(text), line[len(text):])
	}
	return b.String()
}

// longestLine is the longest line of a report outside its body, and the
// line.
func longestLine(report string) (longest int, line string) {
	body := false
	for text := range strings.SplitSeq(report, "\n") {
		switch {
		case strings.HasPrefix(text, "  Body: "):
			body = true
		case text == "Stages":
			body = false
		}
		if !body && len(text) > longest {
			longest, line = len(text), text
		}
	}
	return longest, line
}

// mostCutLine is the longest a line of a report can be: the bound, the rest
// of a <redacted> the bound fell inside, and the length of a line of any
// size.
const mostCutLine = lineLimit + len(redact.Mask) + len("... (18446744073709551615 bytes)")

// requireSame fails with the place two reports first differ at.
func requireSame(t *testing.T, what, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	from := max(0, at-80)
	t.Fatalf("%s: the reports, of %d and %d bytes, differ at byte %d:\n got %q\nwant %q", what, len(got), len(want), at, got[from:min(len(got), at+120)], want[from:min(len(want), at+120)])
}

// registerShapedType registers a request type, shaped, whose fetch answers
// what answer gives for the target: a response of any shape a request type
// can give — any headers, a directory's files, a gRPC status — or an error,
// without a target that has to be made to send it.
func registerShapedType(t *testing.T, answer func(target string) (*fetch.HTTPResponse, error)) {
	t.Helper()
	fetch.RequestTypes["shaped"] = &fetch.RequestType{
		Name:         "shaped",
		Fields:       []string{"path"},
		TargetFields: []string{"path"},
		Requester: fetchOnly(func(_ context.Context, target string, c *model.Collector, _ fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
			response, err := answer(target)
			if err != nil {
				return nil, err
			}
			response.Target, response.Collector = target, c.Name
			return response, nil
		}),
	}
	t.Cleanup(func() { delete(fetch.RequestTypes, "shaped") })
}

// shapedCollector passes the Prometheus text of a shaped answer through.
func shapedCollector() model.Collector {
	return model.Collector{
		Name:          "shaped",
		Request:       model.RequestConfig{Type: "shaped", Path: "/data"},
		Transform:     model.TransformConfig{Type: "prometheus"},
		ErrorHandling: model.ErrorHandling{OnFetchError: "fail", OnDecodeError: "fail", OnTransformError: "fail"},
	}
}

// textAnswer is a shaped answer of status 200 with headers and a body of
// Prometheus text.
func textAnswer(headers http.Header, body string) *fetch.HTTPResponse {
	if headers == nil {
		headers = http.Header{}
	}
	if headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "text/plain; version=0.0.4")
	}
	return &fetch.HTTPResponse{StatusCode: http.StatusOK, Headers: headers, Body: []byte(body)}
}

// shapedServer is an exporter of the shaped collector and of the collectors
// given, with debug probes enabled, answering what answer gives.
func shapedServer(t *testing.T, answer func(target string) (*fetch.HTTPResponse, error), more ...model.Collector) *Server {
	t.Helper()
	testutil.CaptureLogs(t)
	registerShapedType(t, answer)
	server := pathServer(t, append([]model.Collector{shapedCollector()}, more...)...)
	server.SetDebug(DebugFull)
	return server
}

// What a report shows of a text longer than its bound ends where a
// failure's text does (model.HeadOf): at the bound, or up to three bytes
// before it where the bound falls inside a character, and at the bound in a
// text that is no UTF-8 there. Where it would end inside a <redacted> it
// ends after it, so that no part of the word is shown as if it were the
// start of a value, and a cut just before or just after one is left where
// it is. A report's lines are cut by the same rule as the documentation
// states it, whatever they are: lines of exactly the bound stay, a line
// without its new-line and empty lines are kept as they are.
func TestWhatAReportShowsOfALongTextEndsBetweenCharactersAndOutsideARedaction(t *testing.T) {
	rng := rand.New(rand.NewPCG(39, 42))
	pieces := []string{"a", "b", "é", "я", "€", "😀", "\xff", "\x80", "\xe2\x82"}
	for range alloctest.UnlessRaced(4000, 800) {
		var text strings.Builder
		for range 1 + rng.IntN(40) {
			text.WriteString(pieces[rng.IntN(len(pieces))])
		}
		limit := 1 + rng.IntN(text.Len()+2)
		if text.Len() <= limit || strings.Contains(text.String(), "<") {
			continue
		}
		want := model.HeadOf(text.String(), limit)
		if got := shownHead(text.String(), limit); got != want {
			t.Fatalf("%q at %d: %d bytes are shown, and a failure's text shows %d", text.String(), limit, got, want)
		}
		if got := shownHead([]byte(text.String()), limit); got != want {
			t.Fatalf("%q at %d, as bytes: %d bytes are shown, and a failure's text shows %d", text.String(), limit, got, want)
		}
		if got, cut := shownStart(text.String(), limit), text.String()[:want]+fmt.Sprintf("... (%d bytes)", text.Len()); got != cut {
			t.Fatalf("%q at %d is shown as %q, want %q", text.String(), limit, got, cut)
		}
	}
	if got := shownStart("whole", 5); got != "whole" {
		t.Errorf("a text of its bound is shown as %q", got)
	}
	// The bound falls after each byte of the word that stands for a
	// credential, before it and after it.
	const before, after = "http://db.internal/status?token=", "&view=<redacted>&page=<redacted>"
	text := before + redact.Mask + after
	for inside := 0; inside <= len(redact.Mask); inside++ {
		want := before
		if inside > 0 {
			want += redact.Mask
		}
		want += fmt.Sprintf("... (%d bytes)", len(text))
		if got := shownStart(text, len(before)+inside); got != want {
			t.Errorf("cut %d bytes into the redaction: shown as %q, want %q", inside, got, want)
		}
	}
	// A text that ends inside what only starts like one is cut at its bound.
	if got := shownStart("token=<redirect>&more", 10); got != "token=<red... (21 bytes)" {
		t.Errorf("a text that is no redaction is shown as %q", got)
	}

	line := func(size int, piece string) string { return strings.Repeat(piece, size/len(piece)+1)[:size] }
	texts := []string{
		"", "\n", "\n\n", "short\n", "no new-line",
		line(lineLimit, "x") + "\n",
		line(lineLimit+1, "x") + "\n",
		line(lineLimit+1, "x"),
		"first\n" + line(3*lineLimit, "y") + "\n\nlast\n",
	}
	// A character of two, three and four bytes across the bound, with one,
	// two and three of its bytes before it, is left out whole.
	for _, tc := range []struct {
		before, piece string
		head          int
	}{
		{"a", "я", lineLimit - 1}, {"", "я", lineLimit},
		{"a", "€", lineLimit - 1}, {"", "€", lineLimit - 2}, {"ab", "€", lineLimit},
		{"abc", "😀", lineLimit - 1}, {"ab", "😀", lineLimit - 2}, {"a", "😀", lineLimit - 3}, {"", "😀", lineLimit},
	} {
		straddled := tc.before + strings.Repeat(tc.piece, lineLimit/len(tc.piece)+3)
		var b bytes.Buffer
		appendCutLines(&b, []byte(straddled+"\n"))
		if got, want := b.String(), straddled[:tc.head]+fmt.Sprintf("... (%d bytes)\n", len(straddled)); got != want || !utf8.ValidString(got) {
			t.Errorf("a line of %q after %q is cut to %d bytes, valid UTF-8 %t, want its first %d and its length", tc.piece, tc.before, len(got), utf8.ValidString(got), tc.head)
		}
		texts = append(texts, straddled+"\n", "before\n"+straddled)
	}
	for range alloctest.UnlessRaced(200, 40) {
		var text strings.Builder
		for range 1 + rng.IntN(6) {
			text.WriteString(line(rng.IntN(3)*(lineLimit-2)+rng.IntN(5), pieces[rng.IntN(6)]))
			if rng.IntN(5) > 0 {
				text.WriteString("\n")
			}
		}
		texts = append(texts, text.String())
	}
	for _, text := range texts {
		var b bytes.Buffer
		b.WriteString("kept\n")
		appendCutLines(&b, []byte(text))
		if got, want := b.String(), "kept\n"+cutAsDocumented(text); got != want {
			requireSame(t, fmt.Sprintf("a text of %d bytes", len(text)), got, want)
		}
		// The lines written to a report are cut where they stand, and those
		// before them are not looked at again.
		b.Reset()
		before := line(lineLimit+5, "k") + "\n"
		b.WriteString(before)
		b.WriteString(text)
		cutLongLines(&b, len(before))
		// They are escaped first, a character a line was cut in two in
		// being bytes that are not UTF-8 (escapedLines).
		escaped := text
		if e := escapedLines([]byte(text)); e != nil {
			escaped = string(e)
		}
		requireSame(t, fmt.Sprintf("a text of %d bytes, written after a line that was not to be cut", len(text)), b.String(), before+cutAsDocumented(escaped))
		if long, cut := longLines([]byte(text)), strings.Count(cutAsDocumented(text), "... (")-strings.Count(text, "... ("); long != cut {
			t.Errorf("a text of %d bytes has %d long lines, and %d are cut", len(text), long, cut)
		}
	}
}

// The headers of a response are listed up to a hundred, and then how many
// there are: of five thousand, the first hundred by name, each value of a
// name counted, and `... (5001 headers)`, where the report had a line for
// each. A hundred are listed as they were, and a hundred and one are a
// hundred and their number. A value longer than 1,024 bytes is shown by its
// first 1,024 and its length, cut before a character the bound falls
// inside, and the megabyte of it is not in the report; a value under a name
// that reads as a credential's is withheld whatever its length, and nothing
// of it is shown.
func TestTheHeadersOfAReportAreListedUpToAHundredAndTheirValuesShownByTheirStart(t *testing.T) {
	var answer *fetch.HTTPResponse
	server := shapedServer(t, func(string) (*fetch.HTTPResponse, error) { return answer, nil })
	many := func(count int) http.Header {
		headers := http.Header{"Content-Type": {"text/plain; version=0.0.4"}}
		for i := 1; i < count; i++ {
			headers.Set(fmt.Sprintf("X-Shaped-%04d", i), "v")
		}
		return headers
	}
	headerLines := func(report string) []string {
		_, after, _ := strings.Cut(report, "\n  Headers\n")
		listed, _, _ := strings.Cut(after, "\n  Body: ")
		return strings.Split(listed, "\n")
	}

	headers := many(5000)
	headers.Add("X-Shaped-0001", "twice")
	answer = textAnswer(headers, "up 1\n")
	trip := debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	report := trip.report()
	lines := headerLines(report)
	if len(lines) != debugHeaderLimit+1 || lines[0] != "    Content-Type: text/plain; version=0.0.4" || lines[1] != "    X-Shaped-0001: v" || lines[2] != "    X-Shaped-0001: twice" || lines[99] != "    X-Shaped-0098: v" || lines[100] != "    ... (5001 headers)" {
		t.Fatalf("5,001 headers are listed in %d lines, the last %q:\n%.400s", len(lines), lines[len(lines)-1], report)
	}
	if len(report) > 8<<10 {
		t.Errorf("the report is %d bytes", len(report))
	}

	answer = textAnswer(many(debugHeaderLimit), "up 1\n")
	trip = debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	if lines := headerLines(trip.report()); len(lines) != debugHeaderLimit || strings.Contains(lines[len(lines)-1], "headers)") {
		t.Errorf("a hundred headers are listed in %d lines, the last %q", len(lines), lines[len(lines)-1])
	}
	answer = textAnswer(many(debugHeaderLimit+1), "up 1\n")
	if lines := headerLines(debugTripOf(t, server, "shaped", "shaped://target", url.Values{}).report()); len(lines) != debugHeaderLimit+1 || lines[100] != "    ... (101 headers)" {
		t.Errorf("a hundred and one headers are listed in %d lines, the last %q", len(lines), lines[len(lines)-1])
	}

	size := alloctest.UnlessRaced(1<<20, 1<<16)
	answer = textAnswer(http.Header{
		"X-Long":       {strings.Repeat("h", size)},
		"X-Characters": {"a" + strings.Repeat("é", size/2)},
		"X-Api-Key":    {"s3cret-" + strings.Repeat("k", size)},
		"X-Whole":      {strings.Repeat("w", debugHeaderValueLimit)},
	}, "up 1\n")
	trip = debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	report = trip.report()
	assertContains(t, report,
		"\n    X-Long: "+strings.Repeat("h", debugHeaderValueLimit)+fmt.Sprintf("... (%d bytes)\n", size),
		"\n    X-Characters: a"+strings.Repeat("é", (debugHeaderValueLimit-1)/2)+fmt.Sprintf("... (%d bytes)\n", 1+2*(size/2)),
		"\n    X-Api-Key: <redacted>\n",
		"\n    X-Whole: "+strings.Repeat("w", debugHeaderValueLimit)+"\n",
	)
	if strings.Contains(report, "s3cret") || strings.Contains(report, "kkk") || !utf8.ValidString(report) {
		t.Errorf("the report shows a credential, or is not valid UTF-8 (%t)", utf8.ValidString(report))
	}
	if len(report) > 8<<10 {
		t.Errorf("the report is %d bytes", len(report))
	}
}

// A metric's name in the Transform section is shown as the failure of the
// validation shows it: by its first 200 bytes and its length, with the
// number of its series after it. A name of 200 bytes is listed whole, and
// the megabyte of a longer one is neither in the section nor in the line
// that says what a probe would have answered, where the report had it
// whole.
func TestAMetricsNameInAReportIsShownAsItsFailureShowsIt(t *testing.T) {
	size := alloctest.UnlessRaced(1<<20, 1<<16)
	name, whole := "h"+strings.Repeat("a", size), "w"+strings.Repeat("b", debugNameLimit-1)
	server := shapedServer(t, func(string) (*fetch.HTTPResponse, error) {
		return textAnswer(nil, whole+"{id=\"1\"} 1\n"+whole+"{id=\"2\"} 2\n"+name+" 3\n"), nil
	})
	trip := debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	report := trip.report()
	head := name[:debugNameLimit]
	assertContains(t, report,
		"\n  Series by metric\n    "+whole+": 2\n    "+head+fmt.Sprintf("... (%d bytes): 1\n", len(name)),
		// The failure quotes the name, and shows as much of it.
		fmt.Sprintf("A probe would have answered 502: collector shaped validation failed: invalid metric name %q... (%d bytes): longer than limits.max_metric_name_length 200.\n", head, len(name)),
	)
	// The body, which is the name, is shown up to its own bound.
	if len(report) > debugBodyLimit+16<<10 {
		t.Errorf("the report is %d bytes", len(report))
	}
	if longest, line := longestLine(report); longest > 2*model.MaxFailureBytes {
		t.Errorf("a line of the report is %d bytes, %.80q", longest, line)
	}
}

// The body of a report keeps its own bound and no other: a body of 64 KiB
// and a byte in one line is shown by its first 64 KiB, in one line, and the
// line that says it was cut, and a body whose lines are longer than any
// other line of a report may be is shown with them whole.
func TestTheBodyOfAReportKeepsItsOwnBound(t *testing.T) {
	var answer *fetch.HTTPResponse
	server := shapedServer(t, func(string) (*fetch.HTTPResponse, error) { return answer, nil })
	answer = textAnswer(nil, "# "+strings.Repeat("x", debugBodyLimit-1))
	trip := debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	report := trip.report()
	assertContains(t, report, "\n  Body: 65537 bytes\n    # "+strings.Repeat("x", debugBodyLimit-2)+"\n    ... cut at 65536 bytes\n\nStages\n")

	answer = textAnswer(nil, "# "+strings.Repeat("y", 3*lineLimit)+"\nup 1\n# "+strings.Repeat("z", lineLimit+1)+"\n")
	trip = debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	report = trip.report()
	assertContains(t, report, "\n    # "+strings.Repeat("y", 3*lineLimit)+"\n    up 1\n    # "+strings.Repeat("z", lineLimit+1)+"\n\nStages\n", "A probe would have answered 200 with 1 series.")
}

// A failure at its own bound, 2,000 bytes ending with its length, is not
// cut again by the line that quotes it: the line of what a probe would have
// answered, the stage's and the log's each end with the failure's length,
// that of an error of a megabyte, and not with their own.
func TestALineOfAReportDoesNotCutAFailureAtItsBoundAgain(t *testing.T) {
	size := alloctest.UnlessRaced(1<<20, 1<<16)
	server := shapedServer(t, func(string) (*fetch.HTTPResponse, error) {
		return nil, errors.New("the target said " + strings.Repeat("no ", size/3))
	})
	trip := debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
	report := trip.report()
	mark := fmt.Sprintf("... (%d bytes)", len("the target said ")+size/3*3)
	failure := regexp.MustCompile(`the target said (no )+n?o?` + regexp.QuoteMeta(mark))
	found := failure.FindAllString(report, -1)
	if len(found) != 3 {
		t.Fatalf("the failure is in %d lines of the report with its length, want the answer's, the stage's and the log's:\n%.400s", len(found), report)
	}
	for _, text := range found {
		if len(text) != model.MaxFailureBytes {
			t.Errorf("the failure is shown in %d bytes, want the %d of any failure", len(text), model.MaxFailureBytes)
		}
	}
	assertContains(t, report, mark+".\n", "  http         failed", `error="the target said no no`)
}

// What the report of a hostile response allocates is what it shows, not
// what the response holds: with a metric name of ten megabytes, and with a
// header value of one, the report is written in no more than eight times the
// 64 KiB it shows of a body, half a megabyte, where it allocated the name or
// the value twice over, for the line and for the report as it grew. Under
// the race detector the name and the value are a megabyte each.
func TestTheReportOfAHostileResponseAllocatesWhatItShows(t *testing.T) {
	var answer *fetch.HTTPResponse
	server := shapedServer(t, func(string) (*fetch.HTTPResponse, error) { return answer, nil })
	for name, tc := range map[string]struct {
		size   int
		answer func(size int) *fetch.HTTPResponse
	}{
		"a metric's name": {alloctest.UnlessRaced(10<<20, 1<<20), func(size int) *fetch.HTTPResponse {
			return textAnswer(nil, "h"+strings.Repeat("a", size)+" 1\n")
		}},
		"a header's value": {1 << 20, func(size int) *fetch.HTTPResponse {
			return textAnswer(http.Header{"X-Long": {strings.Repeat("h", size)}}, "up 1\n")
		}},
	} {
		answer = tc.answer(tc.size)
		trip := debugTripOf(t, server, "shaped", "shaped://target", url.Values{})
		const most = 8 * debugBodyLimit
		if got := alloctest.BytesAtMost(1, most, func() { _ = trip.report() }); got > most {
			t.Errorf("%s of %d bytes: the report allocates %d bytes, want at most %d", name, tc.size, got, most)
		}
	}
}

// A static target's debug report is written by the same writer: a header
// value of a megabyte is shown by its first 1,024 bytes and its length, a
// line of twelve kilobytes by its first 8,192, and the series the scrape
// would have published are listed as Prometheus text.
func TestAStaticTargetsDebugReportIsBoundedAsAProbesIs(t *testing.T) {
	size := alloctest.UnlessRaced(1<<20, 1<<16)
	registerShapedType(t, func(string) (*fetch.HTTPResponse, error) {
		return textAnswer(http.Header{"X-Long": {strings.Repeat("h", size)}, "X-" + strings.Repeat("N", 12_000): {"short"}}, "up 1\n"), nil
	})
	testutil.CaptureLogs(t)
	cfg := &model.Config{Collectors: []model.Collector{shapedCollector()}}
	file := &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "shaped", Collector: "shaped", Target: "shaped://target"}}}
	server := newStaticServer(t, cfg, file)
	server.SetDebug(DebugFull)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/static-targets?debug=shaped", nil))
	report := recorder.Body.String()
	if recorder.Code != http.StatusOK {
		t.Fatalf("answered %d: %.300s", recorder.Code, report)
	}
	assertContains(t, report,
		`Debug scrape of static target "shaped", collector "shaped"`,
		"The scrape would have published target up 1 with 1 series.",
		"\n    X-Long: "+strings.Repeat("h", debugHeaderValueLimit)+fmt.Sprintf("... (%d bytes)\n", size),
		"\n    X-"+strings.Repeat("N", lineLimit-len("    X-"))+fmt.Sprintf("... (%d bytes)\n", len("    X-: short")+12_000),
		"\nMetrics the scrape would have published, without its health series\n# TYPE up untyped\nup{static_target=\"shaped\"} 1\n",
	)
	if longest, line := longestLine(report); longest > mostCutLine || len(report) > 16<<10 {
		t.Errorf("the report is %d bytes and its longest line %d, %.80q", len(report), longest, line)
	}
}
