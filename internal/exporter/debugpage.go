package exporter

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
	"github.com/eenchev/prometheus-universal-exporter/internal/webguard"
)

// The debug tools of the Collectors page, with --web.debug at edit or full
// (debuglevel.go), run one collector and show its results: the series a probe would
// answer, the requests, the response, the stages, the log lines and the
// whole debug report. The collector is either written on the page (the YAML
// of one collector, as written under collectors:) or one of the
// configuration in force, by name. The page posts each run to /debug/run.
// That handler builds the run with the same engine as a debug probe
// (runDebug, probedebug.go) and answers its report as JSON.
//
// A collector written on the page is read the same way the loader reads one
// (config.ParseCollector), so a mistake is reported as a load reports it.
// It is never put in force. A run does not read or fill any cache, shares
// no trip, counts in no collector's self-metrics and in no failure log, and
// queues nothing for OTLP. It logs one line at info, which the OTLP log
// export does not take (unexportedLogger). Its log lines go to its answer,
// as a debug probe's go to its report. It counts only in
// http_exporter_debug_runs_total{kind="page"}. The exception is the Python
// worker series of a configured collector that runs a script: they count
// what the workers did, as for a debug probe.
//
// A run reads one of three things:
//
//   - a pasted response: a body, its content type, a status and headers,
//     sent by the page. No request is made. This is the only option at
//     edit, so that at edit nothing a target answers is ever shown.
//   - at full, a target, fetched exactly as /probe?debug=true fetches it.
//     The fetch goes through a configured collector's request block, its
//     target policy, its credentials, its accept_status and its
//     max_concurrent_probes, with the probe parameters it takes. That
//     collector is the one run, if it is configured. Otherwise it is the one
//     request_from names; the page fills this with the collector the
//     playground was copied from. A collector written on the page never
//     makes a request with its own request block.
//   - at full, one scrape of a static target, as /static-targets?debug=<name>
//     makes it, read by the target's collector or by the one run.
//
// The page is for the exporter's operators, behind web.basic_auth when that
// is on. What it receives is a kind of code: an expression runs on the
// server, against the pasted input or what the target sent. So a collector
// written on the page may not do anything that reaches beyond the response:
//
//   - Its request block is inert. No path of a run makes a request with it:
//     a pasted response is decoded as is, and a target is fetched only
//     through a configured collector. So it may be of any request type the
//     build has (a sql or a tlscert collector as well as an http one). Its
//     type only says how the answer is read: its decoder, a sql collector's
//     rows, or the JSON document made from a tlscert collector's handshake.
//   - Python (a python transform or a pre_script) is never run. A script is
//     a program run on the server, with the server's files and network.
//   - A collector that names a file is refused before it is checked. This
//     covers any key of its request ending in _file or _files (such as
//     bearer_token_file, a tls file or an sshfile collector's
//     known_hosts_file) and a login, which reads its secrets from files. So
//     nothing the run answers can carry the content of such a file. The
//     request is never made, so the files a request needs are not required
//     of it (model.Collector.RequestNotMade).
//   - ${NAME} references are left as written, since expanding them would
//     show the server's environment.
//
// --web.debug=dangerous lifts the first three (debuglevel.go). The
// playground then runs Python and may name the server's files. Fetching a
// target with no request_from then makes the request of its own request
// block, as a configured collector's probe does. ${NAME} references stay as
// written.
//
// A configured collector is the operator's own, put in force by the
// configuration, and is run as is, including its Python. A pasted body is
// input chosen by the page's user, just as a target's answer is chosen by
// the target, and the collector's scripts read that on every probe.
//
// A run is bounded like a probe:
//
//   - the request by debugMaxRequestBytes;
//   - a pasted body by debugMaxBodyBytes and by the collector's response limit;
//   - the run by the probe's deadline (scrapetimeout.go);
//   - the runs in progress by debugMaxConcurrent;
//   - a fetch also by the trip limits of the collector it goes through.
//
// A browser sends the exporter's Basic Auth credential with any request to
// it, including one from a page of another site. So a run must carry the
// X-Debug-Run header and a JSON body. A page of another site cannot send
// either without first asking the exporter (a CORS preflight), and the
// exporter never allows that. If a browser states where a request comes
// from (Sec-Fetch-Site), it must say the request comes from the exporter's
// own pages.

// debugPagePath is the prefix of what the collectors page's debug tools
// ask, itself no page, and debugRunPath what their runs post to,
// and debugOTLPTestPath what its OTLP endpoint test posts to
// (debugotlptest.go).
const (
	debugPagePath     = "/debug"
	debugRunPath      = "/debug/run"
	debugDecodePath   = "/debug/decode"
	debugOTLPTestPath = "/debug/otlp-test"
	// debugOTLPPagePath is the page of the OTLP endpoint test, whose
	// buttons post to debugOTLPTestPath.
	debugOTLPPagePath = "/debug/otlp"
)

// debugRunHeader must be on every run (debugSameOrigin).
const debugRunHeader = "X-Debug-Run"

// What a run may send: the whole request, the pasted body and the
// collector's YAML. The body's bound is above the size a collector is
// usually written against, and well under the default response limit. JSON
// escapes make the request longer than its content, so the request's bound
// is twice the body's.
const (
	debugMaxRequestBytes   = 2 << 20
	debugMaxBodyBytes      = 1 << 20
	debugMaxCollectorBytes = 256 << 10
	debugMaxHeaders        = 100
)

// debugMaxConcurrent is how many of the page's runs may be in progress at
// once. Each holds its body, its decoded form and its series, as a trip
// does. The page sends one run at a time and cancels the last one when
// another starts. A debug probe or scrape is bounded by its collector's
// trip slots instead, as a probe is.
const debugMaxConcurrent = 4

// budgetFromDebugPage is where a run's budget comes from when the probe's
// default timeout is off: a run is never unbounded, and given 30 seconds,
// or --probe.max-timeout when that is shorter.
const budgetFromDebugPage = "the Collectors page's own bound, as --probe.default-timeout is 0"

// debugHeaderName is what a pasted header's name may be: an HTTP token.
var debugHeaderName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// debugRunRequest is what /debug/run takes: the collector, either written
// (Collector) or configured (Configured), and what it reads. That is Body
// (a pasted response), Target with RequestFrom (a fetch), or StaticTarget
// (a static target's scrape).
type debugRunRequest struct {
	Collector    *string     `json:"collector"`
	Configured   string      `json:"configured"`
	Body         *string     `json:"body"`
	ContentType  string      `json:"content_type"`
	Status       int         `json:"status"`
	Headers      debugValues `json:"headers"`
	RequestFrom  string      `json:"request_from"`
	Target       *string     `json:"target"`
	StaticTarget string      `json:"static_target"`
	// ReuseConnection has a static target's scrape use the connection kept
	// between its scrapes (request.keep_connection), or make one to keep;
	// without it the run makes one of its own.
	ReuseConnection bool        `json:"reuse_connection"`
	Params          debugValues `json:"params"`
	// Authorization is a credential for the target, for a collector with
	// request.forward_authorization: what a probe forwards as its
	// Authorization header. The run's own Authorization header is the
	// exporter's Basic Auth, and is never the target's.
	Authorization string `json:"authorization"`
	// Steps are the answers pasted for the steps of a chain, each a JSON
	// body by step name, a fan-out step's used for every item.
	Steps map[string]string `json:"steps"`
	// Only has the run read one of the things its collector's scrape reads
	// (fetch.RequestType.ReadItem), such as one metric type.
	Only string `json:"only"`
}

// debugValues are a run's headers or probe parameters. Each name maps to a
// string, or to a list of strings if the name is given more than once. A
// response may repeat a header, as HTTP allows, and a probe may repeat a
// header_<name> parameter, each value of which is forwarded. A JSON object
// cannot hold a name twice. Joining the values with commas would not match
// a response with the header twice, whose first value a decoder reads.
type debugValues map[string][]string

func (v *debugValues) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := make(debugValues, len(raw))
	for name, value := range raw {
		var one string
		if err := json.Unmarshal(value, &one); err == nil {
			out[name] = []string{one}
			continue
		}
		var many []string
		if err := json.Unmarshal(value, &many); err != nil {
			return fmt.Errorf("%q has neither a string nor a list of strings", name)
		}
		out[name] = many
	}
	*v = out
	return nil
}

// count is the number of values, every value of a name counted.
func (v debugValues) count() int {
	n := 0
	for _, values := range v {
		n += len(values)
	}
	return n
}

// names are v's names in order, so that values are added, and a run
// refused, the same way each time.
func (v debugValues) names() []string {
	return slices.Sorted(maps.Keys(v))
}

// debugSource is what a run reads.
type debugSource uint8

const (
	debugSourcePasted debugSource = iota
	debugSourceTarget
	debugSourceStatic
)

// sources counts the sources req names; a run must name one.
func (req debugRunRequest) sources() (debugSource, int) {
	var source debugSource
	n := 0
	if req.Body != nil {
		source, n = debugSourcePasted, n+1
	}
	if req.Target != nil || req.RequestFrom != "" {
		source, n = debugSourceTarget, n+1
	}
	if req.StaticTarget != "" {
		source, n = debugSourceStatic, n+1
	}
	return source, n
}

// debugAnswer is what /debug/run answers: the run's report as JSON. Error
// alone means the run was refused before it ran. Otherwise:
//
//   - Series is what a probe would have served, as Prometheus text, which
//     the page's table reads its rows from too (samplesOf in
//     pages/debug-lib.js), so the series are sent once; series beyond a
//     page are left to /debug/series, and SeriesMore says so;
//   - Verdict is what the probe would have answered;
//   - Requests and Response are what was sent and what came back, each
//     request with when it began and its timed phases, from the run's start;
//   - Stages and Notes are the stages and the log lines;
//   - Lint is the metric lint's advice;
//   - Report is the report as /probe?debug=true writes it, but for its last
//     section's series. ReportSeries says to put Series after it, so the
//     series are sent once, and a page at a time when they are many. A
//     debug probe cuts their long lines; here they are whole.
type debugAnswer struct {
	OK      bool   `json:"ok"`
	Verdict string `json:"verdict,omitempty"`
	// Partial says the run succeeded without all it was to read, which
	// Verdict says.
	Partial bool   `json:"partial,omitempty"`
	Series  string `json:"series"`
	// SeriesMore says what of the series Series does not carry, when they
	// are more than a page (debugseries.go).
	SeriesMore *debugSeriesMore `json:"series_more,omitempty"`
	// Connection says whether the run used a kept connection, for a
	// collector with request.keep_connection, or that it had a session of its
	// own (fetch.OwnSession).
	Connection string                  `json:"connection,omitempty"`
	Requests   []debugShownRequest     `json:"requests,omitempty"`
	Response   *debugShownResponse     `json:"response,omitempty"`
	Stages     []debugStage            `json:"stages,omitempty"`
	Notes      []string                `json:"notes,omitempty"`
	Lint       []transform.LintFinding `json:"lint,omitempty"`
	Report     string                  `json:"report,omitempty"`
	// ReportSeries says Report ends where Series begins: the whole report
	// is Report and Series one after the other.
	ReportSeries bool   `json:"report_series,omitempty"`
	Error        string `json:"error,omitempty"`
	// Dangerous says the run was made with --web.debug=dangerous, whose
	// playground runs Python, names the server's files and makes its own
	// request.
	Dangerous bool `json:"dangerous,omitempty"`
	// OTLP is what the next OTLP export would send of the run's series,
	// with otlp.enabled alone (debugotlp.go).
	OTLP *debugOTLP `json:"otlp,omitempty"`
	// Chain is the workflow diagram of a chained collector's run, as the
	// elements the page makes of it, and each step's details below it
	// (chaindiagram.go); nil for a run that made no chain.
	Chain *debugChain `json:"chain,omitempty"`
}

// debugChain is a chain as the Collectors page shows it: its diagram's
// elements, and each step's details.
type debugChain struct {
	Diagram []statusviews.Node `json:"diagram"`
	Steps   []debugChainStep   `json:"steps"`
}

// debugStage is a stage of the run. Fetch says it is the one that made the
// run's requests, which no stage of a run on a pasted response is. StartMS is when it began and DurationMS how long it took,
// in milliseconds from the run's start, as a request's are.
type debugStage struct {
	Stage      string  `json:"stage"`
	Outcome    string  `json:"outcome"`
	Took       string  `json:"took"`
	Note       string  `json:"note,omitempty"`
	Fetch      bool    `json:"fetch,omitempty"`
	StartMS    float64 `json:"start_ms"`
	DurationMS float64 `json:"duration_ms"`
}

// debugShownRequest and debugShownResponse are a request and the response
// as the text report shows them: redacted and bounded alike (headerLines,
// shownBody).
type debugShownRequest struct {
	Method      string   `json:"method"`
	URL         string   `json:"url"`
	Page        int      `json:"page,omitempty"`
	Step        string   `json:"step,omitempty"`
	Item        int      `json:"item,omitempty"`
	Redirect    bool     `json:"redirect,omitempty"`
	Login       bool     `json:"login,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
	Took        string   `json:"took,omitempty"`
	Headers     []string `json:"headers,omitempty"`
	Withheld    []string `json:"withheld,omitempty"`
	WithheldWhy string   `json:"withheld_why,omitempty"`
	Wait        string   `json:"wait,omitempty"`
	// Failed says the request got no answer, or one its type takes for a
	// failure, an HTTP status of 400 or more among them, or is the one a
	// chain's trip failed on. Cancelled says a chain's fan-out cancelled it
	// when another item failed first, which is no failure. Attempt is which
	// attempt of the request it is under request.retry, from 0. StartMS is
	// when the request began, and DurationMS how long it took, in
	// milliseconds from the run's start; both are left out for a request
	// that was never sent. Phases are its timed phases (dns, connect, tls
	// and first_byte, or a connection's of another type), each left out
	// when it was not timed, as on a connection kept from before.
	Failed     bool              `json:"failed,omitempty"`
	Cancelled  bool              `json:"cancelled,omitempty"`
	Attempt    int               `json:"attempt,omitempty"`
	StartMS    *float64          `json:"start_ms,omitempty"`
	DurationMS *float64          `json:"duration_ms,omitempty"`
	Phases     []debugShownPhase `json:"phases,omitempty"`
}

// debugShownPhase is one timed phase of a request, its start and end in
// milliseconds from the run's start.
type debugShownPhase struct {
	Name    string  `json:"name"`
	StartMS float64 `json:"start_ms"`
	EndMS   float64 `json:"end_ms"`
}

// milliseconds is d in milliseconds, to the microsecond.
func milliseconds(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

type debugShownResponse struct {
	Status        string   `json:"status,omitempty"`
	Variables     []string `json:"variables,omitempty"`
	Headers       []string `json:"headers,omitempty"`
	BodyBytes     int      `json:"body_bytes"`
	Size          string   `json:"size,omitempty"`
	Body          string   `json:"body"`
	BodyNotText   bool     `json:"body_not_text,omitempty"`
	BodyCut       bool     `json:"body_cut,omitempty"`
	ConvertedFrom string   `json:"converted_from,omitempty"`
	Files         []string `json:"files,omitempty"`
}

// debugAnswerOf writes report as the page's JSON.
func debugAnswerOf(report *debugReport) debugAnswer {
	out := debugAnswer{OK: report.ok, Verdict: report.verdict, Lint: report.lint, Report: string(report.head())}
	if report.answer != nil {
		out.Series = string(debugExposition(report.answer))
		out.ReportSeries = out.Series != ""
		out.Partial = report.ok && report.answer.Partial != ""
	}
	t, p := report.trace, report.probe
	t.mu.Lock()
	defer t.mu.Unlock()
	out.Connection = t.connection
	configured := fetch.ConfiguredQuery(p.slotOf())
	for _, req := range t.requests.Requests() {
		shown := debugShownRequest{
			Method: req.Method, URL: shownStart(redact.RequestURL(req.URL, configured), debugURLLimit),
			Page: req.Page, Step: req.Step, Item: req.Item, Redirect: req.Redirect, Login: req.Login, Outcome: req.Outcome, Headers: headerLines(req.Header),
			Withheld: req.Withheld, WithheldWhy: req.WithheldWhy, Wait: req.Wait, Attempt: req.Attempt, Failed: req.Failed || req.Status >= 400 || req.TripFailed, Cancelled: req.Cancelled,
		}
		if req.Outcome != "" {
			shown.Took = shownScrapeDuration(req.Duration)
			start, took := milliseconds(req.Started().Sub(report.started)), milliseconds(req.Duration)
			shown.StartMS, shown.DurationMS = &start, &took
		}
		for _, phase := range req.Phases {
			shown.Phases = append(shown.Phases, debugShownPhase{Name: phase.Name, StartMS: milliseconds(phase.Start.Sub(report.started)), EndMS: milliseconds(phase.End.Sub(report.started))})
		}
		out.Requests = append(out.Requests, shown)
	}
	if len(out.Requests) == 0 && p.requestURL != "" {
		out.Requests = []debugShownRequest{{Method: p.method, URL: p.requestURL}}
	}
	if r := t.response; r != nil {
		shown := &debugShownResponse{Headers: headerLines(r.Headers)}
		switch {
		case r.GRPCCode != nil:
			shown.Status = fmt.Sprintf("gRPC status %d", *r.GRPCCode)
		case r.NoStatus:
		case r.StatusCode != 0:
			shown.Status = fmt.Sprintf("%d %s", r.StatusCode, http.StatusText(r.StatusCode))
		}
		shown.Variables = tripLines(r, configured)
		if d := r.Directory; d != nil {
			var b strings.Builder
			writeDirectory(&b, d)
			shown.Files = strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
		} else {
			body := shownBody(r.Body, t.convertedFrom)
			shown.BodyBytes, shown.BodyNotText, shown.BodyCut, shown.ConvertedFrom = len(r.Body), !body.text, body.cut, body.convertedFrom
			shown.Size = responseSize(len(r.Body), fetch.ResponseLimit(p.collector))
			if body.text {
				shown.Body = string(body.shown)
			}
		}
		out.Response = shown
	}
	if t.chain != nil {
		out.Chain = &debugChain{Diagram: chainDiagramNodes(t.chain, chainDiagramOptions{values: true, links: true}), Steps: chainDetails(t.chain, configured)}
	}
	requester := p.collector
	if p.requester != nil {
		requester = p.requester
	}
	fetchStage := fetch.FetchStage(requester)
	for _, step := range t.steps {
		out.Stages = append(out.Stages, debugStage{
			Stage: step.stage, Outcome: step.outcome, Took: shownScrapeDuration(step.took), Note: step.note, Fetch: step.stage == fetchStage && p.pasted == nil,
			StartMS: milliseconds(step.start.Sub(report.started)), DurationMS: milliseconds(step.took),
		})
	}
	for line := range strings.SplitSeq(strings.TrimRight(t.logs.String(), "\n"), "\n") {
		if line != "" {
			out.Notes = append(out.Notes, shownStart(line, debugLineLimit))
		}
	}
	return out
}

// writeDebugAnswer writes answer as JSON with status code.
func writeDebugAnswer(w http.ResponseWriter, code int, answer debugAnswer) {
	writeDebugJSON(w, code, answer)
}

// debugSameOrigin refuses a run that a page of another site could have
// sent. That is a run without the X-Debug-Run header or a JSON body (no such
// page can send those without a CORS preflight, which the exporter never
// allows), or one a browser says came from another site. The Origin is not
// compared with the Host, because a reverse proxy may rewrite the Host.
func debugSameOrigin(r *http.Request) error {
	if r.Header.Get(debugRunHeader) == "" {
		return fmt.Errorf("a debug run must carry the %s header, which the Collectors page sends; another site's page cannot send it", debugRunHeader)
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return fmt.Errorf("the browser says this run comes from another site (Sec-Fetch-Site: %s); runs are taken from the exporter's own Collectors page only", site)
	}
	if why, cross := webguard.CrossSite(r); cross {
		return fmt.Errorf("the browser says this run comes from another site (%s); runs are taken from the exporter's own Collectors page only", why)
	}
	return nil
}

// refusedOnDebugPage refuses, before it is checked, a collector written on
// the Collectors page that the page does not run: one with Python, or one that
// names a server file. Its request may be of any type the build has, since
// its request block is never made. The type only says how the answer is
// read (fetch.RequestType's decoder, rows or JSON document).
func refusedOnDebugPage(x *model.Collector) error {
	if runsPython(x) {
		return fmt.Errorf("collector %q runs Python (transform.type python or transform.pre_script); a collector written on the Collectors page never runs Python, since a script is a program run on the server. Put it in the configuration and run it here by name instead", x.Name)
	}
	if files := serverFileKeys(x.Request); len(files) > 0 {
		return fmt.Errorf("collector %q sets request.%s, which names a file on the server; a collector written on the Collectors page reads no file of the server's. Leave it out: a pasted response needs no credential, and a target is fetched through a configured collector (request_from), with its credentials", x.Name, strings.Join(files, ", request."))
	}
	// A value_map_file is a file of the server's too, and its entries are
	// what the series it maps are labelled with.
	for i := range x.Metrics {
		if x.Metrics[i].ValueMapFile != "" || slices.ContainsFunc(x.Metrics[i].Labels, func(l model.LabelRule) bool { return l.ValueMapFile != "" }) {
			return fmt.Errorf("collector %q sets value_map_file, which names a file on the server; a collector written on the Collectors page reads no file of the server's. Write the entries in value_map instead", x.Name)
		}
	}
	// The protobuf decoder reads the files that describe its message, and
	// what is wrong with one is said with what it holds.
	if p := x.Decoder.Protobuf; p.ProtosetFile != "" || len(p.ProtoFiles) > 0 || len(p.ProtoImportPaths) > 0 {
		return fmt.Errorf("collector %q sets decoder.protobuf's files, which are files on the server; a collector written on the Collectors page reads no file of the server's. Put it in the configuration and run it here by name instead", x.Name)
	}
	return nil
}

// serverFileKeys returns the keys of a request block that name a server
// file, in the block's order. These are every key ending in _file or
// _files, of any type, at the top of the block or in a mapping it holds
// (such as tls.ca_file) or in a list's items (statements[0].statement_file,
// after the others), except max_files (a count), plus login, which
// reads its secrets from files and sends them. A key inside one already
// returned is not returned again.
func serverFileKeys(r model.RequestConfig) []string {
	var files []string
	for _, key := range r.Order {
		if slices.ContainsFunc(files, func(named string) bool { return strings.HasPrefix(key, named+".") }) {
			continue
		}
		last := key[strings.LastIndex(key, ".")+1:]
		if key == "login" || strings.HasSuffix(last, "_file") || strings.HasSuffix(last, "_files") && last != "max_files" {
			files = append(files, key)
		}
	}
	// Order holds no key of a list's items.
	var own yaml.Node
	if r.Own != nil && own.Encode(r.Own) == nil {
		files = append(files, itemFileKeys(&own, "", false)...)
	}
	return files
}

// itemFileKeys are the keys ending in _file or _files that the items of a
// list in n, at path, hold; inItem says that n is in one.
func itemFileKeys(n *yaml.Node, path string, inItem bool) []string {
	var files []string
	switch n.Kind {
	case yaml.SequenceNode:
		for i, item := range n.Content {
			files = append(files, itemFileKeys(item, path+"["+strconv.Itoa(i)+"]", true)...)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := n.Content[i].Value
			at := strings.TrimPrefix(path+"."+key, ".")
			if inItem && (strings.HasSuffix(key, "_file") || strings.HasSuffix(key, "_files") && key != "max_files") {
				files = append(files, at)
				continue
			}
			files = append(files, itemFileKeys(n.Content[i+1], at, inItem)...)
		}
	}
	return files
}

// readsWhatFetches reports whether reader (the collector run) may read what
// fetcher (another collector) fetches. That holds when both have the same
// request type, so the reader reads the answer as its type reads one: a sql
// collector's rows, or a tlscert collector's JSON document.
func readsWhatFetches(reader, fetcher *model.Collector) error {
	if reader.Request.Type == fetcher.Request.Type {
		return nil
	}
	return fmt.Errorf("collector %q reads what a collector of its request type, %s, fetches only, and collector %q is of request type %s", reader.Name, reader.Request.Type, fetcher.Name, fetcher.Request.Type)
}

// collectorFormOf is the form the page asks a run of c to fill.
func collectorFormOf(c *model.Collector) collectorForm {
	f := collectorForm{RequestType: c.Request.Type, KeepConnection: c.Request.KeepConnection, Answer: fetch.AnswerHintOf(c), HTTPAnswer: fetch.AnswersHTTP(c)}
	f.Params, f.OtherParams = formParamsOf(c)
	if f.Answer == "" {
		f.Answer = "Paste what the target answers"
	}
	// The decoder of a type that makes its answer, or reads rows, is its
	// own: a Content-Type would choose nothing.
	if rt := fetch.RequestTypes[c.Request.Type]; rt == nil || f.HTTPAnswer || !rt.JSONAnswer && !rt.Rows && rt.Decoder == "" {
		f.ContentType = true
	}
	f.ReadItem, f.ReadItemHint = fetch.ReadItemOf(c)
	required := errors.Is(fetch.CheckTarget(c, "", false), fetch.ErrMissingTarget)
	f.NoTarget, f.ForwardAuthorization = fetch.TargetPromptOf(c).None, c.Request.ForwardAuthorization
	if !f.NoTarget {
		f.TargetRequired = required
		f.TargetLabel, f.TargetHint = targetHint(c, required)
	}
	return f
}

// debugExample and debugExampleBody are what the playground starts with: a
// collector and a response it reads.
const debugExample = `name: example
request:
  type: http
decoder:
  type: json
transform:
  type: jq
metrics:
  - name: room_temperature_celsius
    description: Temperature of each room
    type: gauge
    items: .rooms[]
    expression: .celsius
    labels:
      - name: room
        expression: .name
`

const debugExampleBody = `{"rooms": [{"name": "kitchen", "celsius": 21.5}, {"name": "attic", "celsius": 17}]}
`

// playgroundForm is the form of the playground the page opens with (the
// example), based on its request type. In a build without that type, the
// example runs nothing and its form asks for a response the way it asks for
// an HTTP response. The example
// is read once.
var playgroundForm = sync.OnceValue(func() collectorForm {
	if cfg, err := config.ParseCollector([]byte(debugExample), nil); err == nil {
		return collectorFormOf(&cfg.Collectors[0])
	}
	return collectorForm{Answer: "Paste what the target answers", ContentType: true, HTTPAnswer: true}
})

// typeForms are the forms of a playground of each request type the build
// has, by its name, as the type says them of a collector that sets nothing
// else: the page follows the request.type written in the editor with them.
func typeForms() map[string]collectorForm {
	forms := map[string]collectorForm{}
	for _, name := range fetch.BuiltRequestTypes() {
		forms[name] = collectorFormOf(&model.Collector{Request: model.RequestConfig{Type: name}})
	}
	return forms
}

// formParamsOf returns what the page offers of the probe parameters of c:
// a row for each {{param_<name>}} placeholder of its request and its labels
// (fetch.RequestParams), with its default; and, as names to choose, the
// other parameters its type takes from a probe, such as header_<name> for
// the headers it forwards. It returns none when c takes none. timeout is
// left out, because the page's own timeout bounds the run.
func formParamsOf(c *model.Collector) ([]formParam, []string) {
	var own []formParam
	for _, p := range fetch.RequestParams(c) {
		own = append(own, formParam{Name: p.Name, Default: p.Default, Required: p.Required})
	}
	var others []string
	if rt := fetch.RequestTypes[c.Request.Type]; rt != nil {
		for _, key := range rt.Overrides {
			switch {
			case key == "timeout" || key == fetch.PathParamPrefix:
				continue
			case key == "header_":
				for _, name := range forwardableHeaders(c.Request) {
					others = append(others, "header_"+name)
				}
				continue
			case rt.CheckOverride != nil && rt.CheckOverride(c, key) != nil:
				continue
			}
			others = append(others, key)
		}
	}
	return own, others
}

func (s *Server) debugRunHandler(w http.ResponseWriter, r *http.Request) {
	// Every refusal is counted invalid: the run was asked for, and did not
	// run for what was asked.
	refuse := func(code int, format string, args ...any) {
		s.countDebugRun(debugKindPage, debugInvalid)
		writeDebugAnswer(w, code, debugAnswer{Error: fmt.Sprintf(format, args...)})
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		refuse(http.StatusMethodNotAllowed, "use POST to run a collector on the Collectors page")
		return
	}
	if err := debugSameOrigin(r); err != nil {
		refuse(http.StatusForbidden, "%v", err)
		return
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		refuse(http.StatusUnsupportedMediaType, "a debug run is a JSON body, sent with Content-Type: application/json")
		return
	}
	req, code, err := readDebugRunRequest(w, r)
	if err != nil {
		refuse(code, "%v", err)
		return
	}
	if source, _ := req.sources(); source != debugSourcePasted && s.debug < DebugFull {
		refuse(http.StatusForbidden, "fetching a target or scraping a static target shows what the target answers, so it needs --web.debug=full (the chart's server.debug: full); at --web.debug=edit, paste a response instead")
		return
	}
	p, notes, code, err := s.prepareDebugRun(r, req)
	if err != nil {
		refuse(code, "%v", err)
		return
	}
	select {
	case s.debugSlots <- struct{}{}:
		defer func() { <-s.debugSlots }()
	default:
		// Taken, and not run: as a probe its collector's trip limit refuses.
		s.countDebugRun(debugKindPage, debugFailure)
		writeDebugAnswer(w, http.StatusServiceUnavailable, debugAnswer{Error: fmt.Sprintf("the Collectors page already has %d runs in progress; try again when one has finished", debugMaxConcurrent)})
		return
	}
	report := s.runDebug(r.Context(), p)
	answer := debugAnswerOf(report)
	answer.Notes = append(notes, answer.Notes...)
	answer.Dangerous = s.playgroundUnbound()
	answer.OTLP = s.debugOTLPOf(report, time.Now())
	s.pageSeries(&answer, time.Now())
	s.countDebugRun(debugKindPage, report.result())
	s.unexportedLogger().Info("debug run served", "collector", p.collector.Name, "edited", p.edited, "on", p.source)
	writeDebugAnswer(w, http.StatusOK, answer)
}

// readDebugRunRequest reads and checks a run's request, and says with which
// status to refuse one that is wrong.
func readDebugRunRequest(w http.ResponseWriter, r *http.Request) (debugRunRequest, int, error) {
	var req debugRunRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, debugMaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return req, http.StatusRequestEntityTooLarge, fmt.Errorf("a debug run may be at most %d bytes", debugMaxRequestBytes)
		}
		return req, http.StatusBadRequest, fmt.Errorf("the run is not the JSON the Collectors page takes: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, http.StatusBadRequest, errors.New("the run is not the JSON the Collectors page takes: more follows the object")
	}
	source, sources := req.sources()
	switch {
	case req.Collector != nil && len(*req.Collector) > debugMaxCollectorBytes:
		return req, http.StatusRequestEntityTooLarge, fmt.Errorf("the collector is %d bytes; the Collectors page takes one of at most %d", len(*req.Collector), debugMaxCollectorBytes)
	case req.Body != nil && len(*req.Body) > debugMaxBodyBytes:
		return req, http.StatusRequestEntityTooLarge, fmt.Errorf("the pasted body is %d bytes; the Collectors page takes one of at most %d", len(*req.Body), debugMaxBodyBytes)
	case req.Collector != nil && req.Configured != "":
		return req, http.StatusBadRequest, errors.New("a run takes one collector: send collector, the YAML of one written here, or configured, the name of one of the configuration in force, not both")
	case req.Collector == nil && req.Configured == "":
		return req, http.StatusBadRequest, errors.New("a run needs a collector: send collector, the YAML of one written here, or configured, the name of one of the configuration in force")
	case sources > 1:
		return req, http.StatusBadRequest, errors.New("a run reads one response, not several: send body, a pasted response; target, with request_from for a written collector; or static_target")
	case sources == 0:
		return req, http.StatusBadRequest, errors.New("a run needs a response: send body, a pasted response; target, with request_from for a written collector; or static_target")
	case source != debugSourcePasted && (req.ContentType != "" || req.Status != 0 || len(req.Headers) > 0):
		return req, http.StatusBadRequest, errors.New("content_type, status and headers describe a pasted body; a fetched target's response has its own")
	case source == debugSourceStatic && len(req.Params) > 0:
		return req, http.StatusBadRequest, errors.New("params are not taken with static_target: a static target's scrape is made with the target's own settings")
	case source != debugSourceStatic && req.ReuseConnection:
		return req, http.StatusBadRequest, errors.New("reuse_connection is taken with static_target only: any other run makes a connection of its own")
	case source != debugSourceTarget && req.Authorization != "":
		return req, http.StatusBadRequest, errors.New("authorization is a credential for a target fetched; a pasted response needs none, and a static target's scrape sends its own")
	case source == debugSourcePasted && req.Only != "":
		return req, http.StatusBadRequest, errors.New("only narrows what is read of a target, and a pasted response reads none")
	case req.Status != 0 && (req.Status < 100 || req.Status > 599):
		return req, http.StatusBadRequest, fmt.Errorf("status %d is no HTTP status; give one from 100 to 599", req.Status)
	case req.Headers.count() > debugMaxHeaders:
		return req, http.StatusBadRequest, fmt.Errorf("%d headers; a pasted response may have at most %d", req.Headers.count(), debugMaxHeaders)
	case source != debugSourcePasted && len(req.Steps) > 0:
		return req, http.StatusBadRequest, errors.New("steps are the answers pasted for a chain's steps; a fetched target's chain asks the target")
	case len(req.Steps) > model.MaxChainSteps:
		return req, http.StatusBadRequest, fmt.Errorf("%d steps; a chain has at most %d", len(req.Steps), model.MaxChainSteps)
	}
	for name, body := range req.Steps {
		if len(body) > debugMaxBodyBytes {
			return req, http.StatusRequestEntityTooLarge, fmt.Errorf("the answer pasted for step %q is %d bytes; the Collectors page takes one of at most %d", name, len(body), debugMaxBodyBytes)
		}
	}
	if err := req.checkNames(); err != nil {
		return req, http.StatusBadRequest, err
	}
	return req, 0, nil
}

// checkNames checks the headers and the parameters a run gives.
func (req debugRunRequest) checkNames() error {
	if err := fetch.CheckHeaderValue(req.Authorization); err != nil {
		return fmt.Errorf("authorization %w", err)
	}
	for _, name := range req.Headers.names() {
		if !debugHeaderName.MatchString(name) {
			return fmt.Errorf("header name %q is not one HTTP allows", name)
		}
		for _, value := range req.Headers[name] {
			if err := fetch.CheckHeaderValue(value); err != nil {
				return fmt.Errorf("header %s %w", name, err)
			}
		}
	}
	for _, key := range req.Params.names() {
		if probeIdentityParam(key) || key == probeDebugParam {
			return fmt.Errorf("params holds %s, which the Collectors page sets itself: give the target as target, and the collector as collector, configured or request_from", key)
		}
	}
	return nil
}

// prepareDebugRun resolves the run's collector and what it reads. It checks
// the parameters as /probe checks a probe's: the run collector's for a
// pasted body, and for a fetch those of the collector whose request fetches
// the target. Besides the run, it returns the warnings a load would give
// for a collector written on the page.
func (s *Server) prepareDebugRun(r *http.Request, req debugRunRequest) (debugProbe, []string, int, error) {
	followed := s.reconcile()
	p := debugProbe{kind: debugKindPage, generation: followed.generation}
	c, notes, code, err := s.debugRunCollector(followed, req)
	if err != nil {
		return p, nil, code, err
	}
	p.collector, p.edited = c, req.Configured == ""
	source, _ := req.sources()
	if source == debugSourceStatic {
		static, code, err := s.staticDebugRun(p, req.StaticTarget)
		if err != nil {
			return p, nil, code, err
		}
		if through := static.slotOf(); req.ReuseConnection && !through.Request.KeepConnection {
			return p, nil, http.StatusBadRequest, fmt.Errorf("reuse_connection is given, and collector %q keeps no connection: it has no request.keep_connection", through.Name)
		}
		static.reuseConnection = req.ReuseConnection
		if err := readOnlyRun(&static, static.slotOf(), req.Only); err != nil {
			return p, nil, http.StatusBadRequest, err
		}
		return static, notes, 0, nil
	}
	query := url.Values{}
	// Every value is given, so a parameter given twice is refused as
	// /probe refuses it, and a header_<name> given twice forwards both.
	for _, key := range req.Params.names() {
		for _, value := range req.Params[key] {
			query.Add(key, value)
		}
	}
	requester := c
	if source == debugSourceTarget {
		if requester, code, err = s.debugRunRequester(followed, &p, req); err != nil {
			return p, nil, code, err
		}
	}
	overrides, err := checkDebugRunParams(query, requester, c, source == debugSourcePasted)
	if err != nil {
		return p, nil, http.StatusBadRequest, err
	}
	budget, budgetSource := s.probeDeadline(r.Header, overrides)
	if budget <= 0 {
		budget, budgetSource = min(DefaultProbeTimeout, s.maxProbeTimeout), budgetFromDebugPage
	}
	p.overrides, p.budget, p.budgetSource = overrides, budget, budgetSource
	if source == debugSourcePasted {
		if err := pasteDebugResponse(&p, req); err != nil {
			return p, nil, http.StatusBadRequest, err
		}
		return p, notes, 0, nil
	}
	if req.Authorization != "" && !requester.Request.ForwardAuthorization {
		return p, nil, http.StatusBadRequest, fmt.Errorf("authorization is given, and collector %q does not forward one: it has no request.forward_authorization", requester.Name)
	}
	s.fetchDebugTarget(&p, followed, requester, query, req.Authorization)
	if err := readOnlyRun(&p, requester, req.Only); err != nil {
		return p, nil, http.StatusBadRequest, err
	}
	return p, notes, 0, nil
}

// readOnlyRun has the run p read only, one of what a scrape by requester
// reads, "" for all of it. Such a run is of a part of the target, so it
// answers with no stale result, which would be of the whole.
func readOnlyRun(p *debugProbe, requester *model.Collector, only string) error {
	if only = strings.TrimSpace(only); only == "" {
		return nil
	}
	label, _ := fetch.ReadItemOf(requester)
	if label == "" {
		return fmt.Errorf("only is given, and collector %q reads its target whole: only a type whose scrape reads several things, as gcpmonitoring reads metric types, reads one alone", requester.Name)
	}
	p.overrides.ReadOnly, p.staleKey = only, ""
	p.source += fmt.Sprintf(", %s %s alone", strings.ToLower(label), only)
	return nil
}

// debugRunCollector is the collector a debug run runs: one of the
// configuration in force, by its name, or one written on the page. notes
// are what the load of a written one says of it.
func (s *Server) debugRunCollector(followed *followedConfig, req debugRunRequest) (c *model.Collector, notes []string, code int, err error) {
	if req.Configured != "" {
		c = followed.collectorOf(followed.config, req.Configured)
		if c == nil {
			return nil, nil, http.StatusBadRequest, fmt.Errorf("unknown collector %q in configured; name a collector of the configuration in force", req.Configured)
		}
		return c, nil, 0, nil
	}
	refuse, opts := refusedOnDebugPage, []config.ParseOption{config.WithDeniedTargets(followed.config.DeniedTargets)}
	if s.playgroundUnbound() {
		// --web.debug=dangerous: nothing is refused, and a playground that
		// fetches a target with no request_from makes its own request,
		// which is checked as a load checks a request.
		refuse = nil
		if source, _ := req.sources(); source == debugSourceTarget && req.RequestFrom == "" {
			opts = append(opts, config.WithRequestMade())
		}
	}
	cfg, err := config.ParseCollector([]byte(*req.Collector), refuse, opts...)
	if err != nil {
		return nil, nil, http.StatusUnprocessableEntity, err
	}
	return &cfg.Collectors[0], cfg.Warnings, 0, nil
}

// staticDebugRun is the debug run of p's collector on the static target
// named: the target's scrape, read by the collector run.
func (s *Server) staticDebugRun(p debugProbe, name string) (debugProbe, int, error) {
	c := p.collector
	static, code, err := s.staticDebugProbe(name)
	if err != nil {
		return p, code, err
	}
	through := static.collector
	static.kind, static.edited = debugKindPage, p.edited
	if p.edited || through.Name != c.Name {
		// Another collector reads what the target's fetches: the target's
		// request, read by the collector run.
		if err := readsWhatFetches(c, through); err != nil {
			return p, http.StatusBadRequest, fmt.Errorf("static target %q is scraped through collector %q: %w. Run collector %q itself on it, or a copy of it", static.static.Name, through.Name, err, through.Name)
		}
		static.collector, static.requester, static.generation = c, through, p.generation
		// The stale result would be the target's collector's, not this
		// one's, and so would its backoff.
		static.staleKey, static.backoffKey = "", ""
	}
	static.source = fmt.Sprintf("static target %q, scraped through collector %q", static.static.Name, through.Name)
	return static, 0, nil
}

// debugRunRequester is the collector a debug run fetches its target
// through, its own or the one request_from names, and sets p's target.
func (s *Server) debugRunRequester(followed *followedConfig, p *debugProbe, req debugRunRequest) (*model.Collector, int, error) {
	c, requester := p.collector, p.collector
	switch {
	case req.RequestFrom != "":
		requester = followed.collectorOf(followed.config, req.RequestFrom)
		if requester == nil {
			return nil, http.StatusBadRequest, fmt.Errorf("unknown collector %q in request_from; name a collector of the configuration in force", req.RequestFrom)
		}
	case p.edited && !s.playgroundUnbound():
		return nil, http.StatusBadRequest, errors.New("a collector written on the Collectors page makes no request of its own: name in request_from the configured collector to fetch the target through")
	}
	if p.edited || requester.Name != c.Name {
		if err := readsWhatFetches(c, requester); err != nil {
			return nil, http.StatusBadRequest, fmt.Errorf("request_from: %w", err)
		}
	}
	target := ""
	if req.Target != nil {
		target = *req.Target
	}
	if err := fetch.CheckTarget(requester, target, false); err != nil {
		if errors.Is(err, fetch.ErrMissingTarget) {
			return nil, http.StatusBadRequest, fmt.Errorf("a target is required to fetch through collector %q", requester.Name)
		}
		return nil, http.StatusBadRequest, err
	}
	p.target = target
	return requester, 0, nil
}

// checkDebugRunParams holds a debug run's parameters to what /probe takes
// of the requester and of the collector run, and reads what they override.
// A parameter that only a request needs may be missing where that request
// is not made: that of a collector run on a pasted response, and that of
// one run on what another fetches. The steps of a chain are shown with the
// URLs they would ask, so a chain needs all of its parameters.
func checkDebugRunParams(query url.Values, requester, c *model.Collector, pasted bool) (fetch.RequestOverrides, error) {
	if err := checkProbeParams(query, probeRequestParam(requester)); err != nil {
		return fetch.RequestOverrides{}, err
	}
	overrides, err := fetch.ParseRequestOverrides(query)
	if err != nil {
		return fetch.RequestOverrides{}, err
	}
	if err := fetch.CheckOverrideParams(requester, query); err != nil {
		return fetch.RequestOverrides{}, err
	}
	if err := checkForwardedHeaderParams(query, requester.Request); err != nil {
		return fetch.RequestOverrides{}, err
	}
	switch {
	case pasted && fetch.CollectorPolicy(c).Chain == nil:
		err = fetch.CheckPastedParams(c, overrides)
	case requester != c:
		err = fetch.CheckReadThroughParams(requester, c, overrides)
	default:
		err = fetch.CheckPathParams(c, overrides)
	}
	if err != nil {
		return fetch.RequestOverrides{}, err
	}
	return overrides, nil
}

// pasteDebugResponse makes p's response of what is pasted: the body, its
// headers and status, the answer of each step of a chain, and a sql
// collector's rows.
func pasteDebugResponse(p *debugProbe, req debugRunRequest) error {
	c := p.collector
	headers := make(http.Header, len(req.Headers)+1)
	for _, name := range req.Headers.names() {
		for _, value := range req.Headers[name] {
			headers.Add(name, value)
		}
	}
	if req.ContentType != "" {
		headers.Set("Content-Type", req.ContentType)
	}
	status := req.Status
	if status == 0 {
		status = http.StatusOK
	}
	p.pasted = &fetch.HTTPResponse{StatusCode: status, Headers: headers, Body: []byte(*req.Body), Collector: c.Name}
	if err := checkPastedSteps(c, req.Steps); err != nil {
		return err
	}
	for _, name := range model.SortedKeys(req.Steps) {
		if p.pastedSteps == nil {
			p.pastedSteps = map[string]*fetch.HTTPResponse{}
		}
		p.pastedSteps[name] = &fetch.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(req.Steps[name]), Collector: c.Name}
	}
	if rt := fetch.RequestTypes[c.Request.Type]; rt != nil && rt.Rows {
		// A sql collector's answer is the rows its driver read, which
		// its decoder hands on as they are: what is pasted is those
		// rows, as a run's response shows them.
		if err := p.pasteRows(c, *req.Body); err != nil {
			return err
		}
	}
	p.source = "a pasted response"
	return nil
}

// checkPastedSteps refuses an answer pasted for a step that the chain of c
// does not have, which nothing would read.
func checkPastedSteps(c *model.Collector, steps map[string]string) error {
	if len(steps) == 0 {
		return nil
	}
	chain := fetch.CollectorPolicy(c).Chain
	if chain == nil {
		return fmt.Errorf("steps are the answers pasted for a chain's steps, and collector %q has no request.then", c.Name)
	}
	names := make([]string, len(chain))
	for i := range chain {
		names[i] = chain[i].Name
	}
	for _, name := range model.SortedKeys(steps) {
		if !slices.Contains(names, name) {
			return fmt.Errorf("steps has an answer for %q, which is no step of collector %q; its steps are %s", name, c.Name, strings.Join(names, ", "))
		}
	}
	return nil
}

// fetchDebugTarget sets what a debug run that fetches p's target through
// requester sends, and, for a configured collector fetching for itself,
// the stale result and backoff of the probe it is.
func (s *Server) fetchDebugTarget(p *debugProbe, followed *followedConfig, requester *model.Collector, query url.Values, authorization string) {
	c, overrides := p.collector, p.overrides
	// Only the header_<name> parameters and the credential given for the
	// target are forwarded, and none of the browser's own headers: the
	// page's request carries the exporter's credential and the browser's
	// cookies, which are not the target's.
	own := http.Header{}
	if authorization != "" {
		own.Set("Authorization", authorization)
	}
	p.forwarded = forwardedHeaders(&http.Request{Header: own, URL: &url.URL{RawQuery: query.Encode()}}, requester.Request)
	p.logTarget = fetch.DisplayTarget(requester, p.target)
	p.source = fmt.Sprintf("target %s, fetched through collector %q", orNone(p.logTarget), requester.Name)
	p.method = fetch.RequestMethodFor(requester, overrides)
	if label, err := fetch.RequestLabelFor(p.target, requester, overrides); err == nil {
		p.requestURL = label
	}
	if requester != c {
		p.requester = requester
	} else if !p.edited && (model.UsesCache(c) || c.FailureBackoff != nil) {
		// A configured collector fetching for itself is a debug probe of
		// it, whose stale answer and backoff are the same probe's
		// (probeHandler).
		key := s.probeCacheKey(followed.config, c, p.target, probeKeyQuery(c.Name, p.target, overrides), p.forwarded)
		if model.UsesCache(c) {
			p.staleKey = key
		}
		if c.FailureBackoff != nil {
			p.backoffKey = key
		}
	}
}

// pasteRows reads a pasted body as what the driver of c, a collector of the
// sql type, hands on: the rows of its statement, or, of several
// (request.statements), each one's rows by its name.
func (p *debugProbe) pasteRows(c *model.Collector, body string) error {
	statements := fetch.SQLStatementNames(c)
	if len(statements) == 0 {
		var list []map[string]any
		err := decodePasted(body, &list, "list")
		if err == nil && list == nil {
			err = errors.New("it is null; a statement that returned no rows is []")
		}
		if err == nil {
			p.pasted.Rows, p.pasted.Columns, err = pastedRows(list)
		}
		if err != nil {
			return fmt.Errorf("collector %q is a %s collector, whose answer is the rows its statement returned: paste them as JSON, a list of objects of each row's columns by name, such as [{\"state\": \"open\", \"jobs\": 3}]; %w", c.Name, c.Request.Type, err)
		}
		return nil
	}
	named, err := pastedNamedRows(body, statements)
	if err != nil {
		return fmt.Errorf("collector %q runs several statements (%s), and its answer is each one's rows by its name: paste them as JSON, an object of lists of objects, such as {%q: [{\"state\": \"open\", \"jobs\": 3}]} with every statement's; %w", c.Name, strings.Join(statements, ", "), statements[0], err)
	}
	p.pasted.NamedRows = named
	return nil
}

// decodePasted reads the whole of a pasted body, which is one JSON value of
// the kind named, into v, its numbers as they are written.
func decodePasted(body string, v any, kind string) error {
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("it is not: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more follows the " + kind)
	}
	return nil
}

// pastedNamedRows reads a pasted body as the rows of several statements
// (fetch.HTTPResponse.NamedRows): a JSON object of each one's list of rows
// by its name. A run always has every statement, one without rows as an empty
// list, so a name the collector does not have, and one left out, are refused.
func pastedNamedRows(body string, statements []string) (map[string]any, error) {
	var lists map[string][]map[string]any
	if err := decodePasted(body, &lists, "object"); err != nil {
		return nil, err
	}
	for _, name := range model.SortedKeys(lists) {
		if !slices.Contains(statements, name) {
			return nil, fmt.Errorf("it has %q, which is no statement of the collector", name)
		}
	}
	named := make(map[string]any, len(statements))
	for _, name := range statements {
		if lists[name] == nil {
			return nil, fmt.Errorf("it has no list for %s; a statement that returned no rows is []", name)
		}
		rows, _, err := pastedRows(lists[name])
		if err != nil {
			return nil, fmt.Errorf("of %s, %w", name, err)
		}
		named[name] = rows
	}
	return named, nil
}

// pastedRows makes the rows of a statement of a pasted list of objects, each
// holding a row's columns by name, as a driver's rows are handed on
// (fetch.HTTPResponse.Rows). A whole number becomes an int and any other
// number a float64, as with a driver. true and false become 1 and 0. null
// leaves the column out of its row, as NULL does. The columns are every name
// any row has, sorted.
func pastedRows(list []map[string]any) ([]any, []string, error) {
	seen := map[string]bool{}
	var columns []string
	rows := make([]any, 0, len(list))
	for i, pastedRow := range list {
		if pastedRow == nil {
			return nil, nil, fmt.Errorf("row %d is not an object", i+1)
		}
		row := make(map[string]any, len(pastedRow))
		for name, v := range pastedRow {
			switch x := v.(type) {
			case nil:
				continue
			case json.Number:
				if n, err := x.Int64(); err == nil {
					row[name] = int(n)
				} else if f, err := x.Float64(); err == nil {
					row[name] = f
				} else {
					return nil, nil, fmt.Errorf("row %d's %s, %s, is no number a column holds", i+1, name, x)
				}
			case bool:
				row[name] = 0
				if x {
					row[name] = 1
				}
			case string:
				row[name] = x
			default:
				return nil, nil, fmt.Errorf("row %d's %s is a list or an object; a column holds a number, text or null", i+1, name)
			}
			if !seen[name] {
				seen[name] = true
				columns = append(columns, name)
			}
		}
		rows = append(rows, row)
	}
	sort.Strings(columns)
	return rows, columns, nil
}

// pastedResponse is a copy of a pasted response for a trip to decode, held
// to the response limit of c as a fetched body is held to it: a body over it
// fails the trip as a target's would.
func pastedResponse(c *model.Collector, pasted *fetch.HTTPResponse) (*fetch.HTTPResponse, error) {
	if limit := fetch.ResponseLimit(c); int64(len(pasted.Body)) > limit {
		return nil, model.MarkError(fmt.Errorf("response size %d exceeds limit %d", len(pasted.Body), limit), model.ErrLimitExceeded)
	}
	response := *pasted
	response.Headers = pasted.Headers.Clone()
	return &response, nil
}
