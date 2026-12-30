package allocator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// The status page, at /, renders Status for a person. It is framed and styled
// like the exporter's pages (pagekit): the same bar with its theme picker, the
// same icon, and the same refresh controls. The controls fetch the page's
// content again (?format=fragment) and swap it in. html/template escapes
// every value, and the script writes text with textContent alone. With
// ?member=<id> it is that member's view instead (memberview.go), and with
// ?job=<name> that probe job's view (jobview.go), in the same frame; with
// ?reads=<item> it says which target reads a metric (readsview.go), and with
// ?view=<name> it shows what every exporter has of a kind of collector
// (exporterviews.go).

// StatusPath is where the status is served as JSON.
const StatusPath = "/v1/status"

// statusDocs is where the page points for documentation.
const statusDocs = "https://github.com/eenchev/prometheus-universal-exporter/blob/main/docs/ALLOCATOR.md"

func (a *Allocator) serveStatus(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	switch {
	case query.Has("member"):
		serveView(w, r, "member", "a member", a.MemberView, "the allocator knows no member ")
	case query.Has("job"):
		// A job's view as JSON keeps every label of a target.
		jobView := func(job, filter string) (JobView, bool) { return a.JobView(job, filter, true) }
		serveView(w, r, "job", "a probe job", jobView, "the probe targets file has no probe job ")
	case query.Has("entry"):
		serveView(w, r, "entry", "a discovered_targets entry", a.EntryView, "the static target file has no discovered_targets entry ")
	case query.Has("rule") && query.Has("endpoint"):
		endpoint := query.Get("endpoint")
		explain := func(rule, _ string) (RuleExplanation, bool) { return a.ExplainRule(rule, endpoint) }
		if endpoint == "" {
			http.Error(w, "the endpoint parameter names the key of an endpoint of the rule's observers, whose evaluation the rule parameter's rule explains", http.StatusBadRequest)
			return
		}
		serveView(w, r, "rule", "a discovery rule", explain, "the input files have no discovery rule ")
	case query.Has("rule"):
		// A rule of the static target file's view, as an entry's is.
		ruleView := func(rule, filter string) (EntryView, bool) {
			view, known := a.EntryView(rule, filter)
			return view, known && (view.Rule || view.Partial)
		}
		serveView(w, r, "rule", "a discovery rule of the static target file", ruleView, "the static target file has no discovery rule ")
	case query.Has("view"):
		view := func(name, _ string) (ViewStatus, bool) { return a.View(name) }
		serveView(w, r, "view", "a kind of collector, such as chains", view, "the configuration has no collector with the view ")
	case query.Has("reads"):
		if strings.TrimSpace(query.Get("reads")) == "" {
			http.Error(w, "the reads parameter names a metric; "+StatusPath+" without it serves the whole status", http.StatusBadRequest)
			return
		}
		writeStatusJSON(w, a.ReadsView(query.Get("reads"), query.Get("part")))
	default:
		writeStatusJSON(w, a.Status())
	}
}

// serveView answers StatusPath?<param>=<name> with the view of what the
// name names as JSON: 400 without a name, saying what the parameter names
// (names), and 404 for one view does not know, saying so (unknown, before
// the name).
func serveView[V any](w http.ResponseWriter, r *http.Request, param, names string, view func(name, filter string) (V, bool), unknown string) {
	name := r.URL.Query().Get(param)
	if name == "" {
		http.Error(w, "the "+param+" parameter names "+names+"; "+StatusPath+" without it serves the whole status", http.StatusBadRequest)
		return
	}
	v, known := view(name, r.URL.Query().Get("filter"))
	if !known {
		http.Error(w, unknown+strconv.Quote(name), http.StatusNotFound)
		return
	}
	writeStatusJSON(w, v)
}

// writeStatusJSON answers v as JSON, which no cache keeps.
func writeStatusJSON(w http.ResponseWriter, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(append(body, '\n'))
}

// serveStatusPage answers the status page, or with ?member=<id> the
// member's view and with ?job=<name> the probe job's; with ?format=fragment its content alone, which the page's
// refresh swaps in; with ?format=role this instance's role alone, as JSON,
// which the page asks for every round of the peers' checks so that it is
// drawn again at once when the role changes (pageRole).
func (a *Allocator) serveStatusPage(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	format := query.Get("format")
	if format == "role" {
		role, _ := a.pageRole()
		writeStatusJSON(w, map[string]string{"role": role})
		return
	}
	if format != "" && format != "html" && format != "fragment" {
		http.Error(w, "the format parameter is html, fragment or role; "+StatusPath+" serves the status as JSON", http.StatusBadRequest)
		return
	}
	s := a.Status()
	frame := pageFrame{Version: s.Instance.Version, Revision: s.Instance.Revision, Docs: statusDocs, JSON: StatusPath[1:]}
	frame.Role, frame.RoleEvery = a.pageRole()
	frame.Views = a.shownViews()
	page, content := statusPageTemplate, statusContentTemplate
	switch {
	case query.Has("member"):
		member := query.Get("member")
		if member == "" {
			http.Error(w, "the member parameter names a member; / without it is the whole status", http.StatusBadRequest)
			return
		}
		// A member the allocator does not know gets a page that says so,
		// answered 200 as its fragment is. Then a view left open, refreshing
		// itself, on a member that has gone shows that it has gone. A 404
		// would be a failed refresh over the gone member's targets. The JSON
		// answers 404.
		view, known := a.MemberView(member, query.Get("filter"))
		frame.Member = &memberPage{MemberView: view, Known: known}
		frame.Content = frame.Member
		frame.JSON += "?" + url.Values{"member": {member}}.Encode()
		if !view.Partial {
			frame.Filter = &filterForm{Param: "member", Value: member, Text: view.Filter, Hidden: !known, Limit: view.Limit}
		}
		page, content = memberPageTemplate, memberContentTemplate
	case query.Has("job"):
		job := query.Get("job")
		if job == "" {
			http.Error(w, "the job parameter names a probe job; / without it is the whole status", http.StatusBadRequest)
			return
		}
		// A job the probe targets file does not have gets a page that says
		// so, answered 200, as a gone member's is. Then a view left open over
		// a reload that renamed the job shows it. The JSON answers 404.
		// ?meta=1 shows the targets' source labels, which the page leaves out
		// otherwise (jobview.go). The URL keeps it, so a refresh, which
		// fetches the URL's fragment, keeps it too.
		sourceLabels := query.Get("meta") == "1"
		view, known := a.JobView(job, query.Get("filter"), sourceLabels)
		frame.Job = jobPageOf(view, known)
		if view.RuleStatus != nil {
			frame.Job.Explain = a.explainFormOf("job", job, query)
		}
		frame.Content = frame.Job
		frame.JSON += "?" + url.Values{"job": {job}}.Encode()
		if !view.Partial {
			// Only a discovered target has source labels: a job whose
			// file lists every target has no box for them.
			frame.Filter = &filterForm{Param: "job", Value: job, Text: view.Filter, Hidden: !known, Limit: view.Limit,
				SourceLabelsBox: len(view.Sources) > 0, SourceLabels: sourceLabels}
		}
		page, content = jobPageTemplate, jobContentTemplate
	case query.Has("entry") || query.Has("rule"):
		param := "entry"
		if !query.Has("entry") {
			param = "rule"
		}
		entry := query.Get(param)
		if entry == "" {
			http.Error(w, "the "+param+" parameter names a discovered_targets entry or rule; / without it is the whole status", http.StatusBadRequest)
			return
		}
		// An entry the static target file does not have is a page that
		// says so, answered 200, as a gone job's is. The JSON answers 404.
		view, known := a.EntryView(entry, query.Get("filter"))
		if param == "rule" && !view.Rule && !view.Partial {
			known = false
		}
		view.Rule = view.Rule || param == "rule"
		frame.Entry = entryPageOf(view, known)
		if view.Rule && known && !view.Partial {
			frame.Entry.Explain = a.explainFormOf(param, entry, query)
		}
		frame.Content = frame.Entry
		frame.JSON += "?" + url.Values{param: {entry}}.Encode()
		if !view.Partial {
			frame.Filter = &filterForm{Param: param, Value: entry, Text: view.Filter, Hidden: !known, Limit: view.Limit}
		}
		page, content = entryPageTemplate, entryContentTemplate
	case query.Has("view"):
		a.showView(&frame, query.Get("view"))
		page, content = viewPageTemplate, viewContentTemplate
	case query.Has("reads"):
		view := a.ReadsView(query.Get("reads"), query.Get("part"))
		frame.Reads = &readsPage{ReadsView: view, Form: a.readsFormOf(view.Reads, view.Part)}
		frame.Content = frame.Reads
		// Without a metric it is the form alone, as the sidebar links it,
		// and there is no answer to have as JSON.
		if view.Reads != "" {
			asked := url.Values{"reads": {view.Reads}}
			if view.Part != "" {
				asked.Set("part", view.Part)
			}
			frame.JSON += "?" + asked.Encode()
		}
		page, content = readsPageTemplate, readsContentTemplate
	default:
		frame.Content = statusPageOf(s)
	}
	t := page
	if format == "fragment" {
		t = content
	} else {
		frame.Refresh = pagekit.NewRefreshControl(0, query.Get("refresh"))
	}
	var data any = frame
	if format == "fragment" {
		data = frame.Content
	}
	var body bytes.Buffer
	if err := t.Execute(&body, data); err != nil {
		a.logger.Error("rendering the status page failed", "error", err)
		http.Error(w, "the page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Its links to the documentation tell no other site the allocator's
	// address and the page's query.
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", pagekit.Policy)
	writeCompressed(w, r, body.Bytes())
}

// pageFrame is what frames a page's content: the bar, the heading, the
// refresh controls and, on a member's or a probe job's view, its way back
// and its filter.
type pageFrame struct {
	Version, Revision string
	Refresh           pagekit.RefreshControl
	Docs              string
	// JSON is where the bar's JSON link points, relative to the page.
	JSON string
	// Member is the member's view, Job the probe job's, Entry the
	// discovered_targets entry's and Reads the reads view's, nil elsewhere.
	Member *memberPage
	Job    *jobPage
	Entry  *entryPage
	Reads  *readsPage
	// View is the page of a kind of collector, nil elsewhere, and Views those
	// the sidebar links.
	View  *viewPage
	Views []fetch.StatusView
	// Filter is a view's filter, nil on the status page and on a view a
	// follower leaves to its leader.
	Filter *filterForm
	// Content is what the content template renders: a statusPage, Member
	// or Job.
	Content any
	// Role is this instance's role as the page was drawn, "" without
	// --peers, and RoleEvery in seconds how often the page asks whether it
	// changed (pageRole).
	Role      string
	RoleEvery float64
	// Endpoints is set on the endpoints page, which the sidebar marks.
	Endpoints bool
}

// IsView says the page is that of the view name.
func (f pageFrame) IsView(name string) bool { return f.View != nil && f.View.View == name }

// Leads reports whether the instance answers for the members and their
// targets: it leads, or has no peers. The pages of one that does not leave
// out the link to Identify metric source, which only a leader answers.
func (f pageFrame) Leads() bool { return f.Role == "" || f.Role == "leader" }

// pageRole is this instance's role among its peers, leader, follower or
// deciding, "" without --peers, and how often it may change: every round of
// the checks. What a page shows depends on it (Status.Partial), so the
// page asks for it at that interval, kept from 5s to 15s (frame.html), and
// is drawn again when it changes.
func (a *Allocator) pageRole() (role string, every float64) {
	p := a.peers
	if p == nil {
		return "", 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.role(a.clock.Now()), p.o.CheckInterval.Seconds()
}

// filterForm is a view's filter. It is outside the content, so a refresh
// keeps what is typed. It is sent with the view's own parameter,
// Param=Value (member or job). Text is the filter in force, Limit the bound
// of a list, and Hidden hides the form while the allocator knows no such
// member or job. SourceLabelsBox puts a Show source labels box in the form,
// only on the view of a job with discovery sources, and SourceLabels ticks
// it (?meta=1).
type filterForm struct {
	Param, Value, Text            string
	Limit                         int
	Hidden                        bool
	SourceLabelsBox, SourceLabels bool
}

// statusPage is what the page's template renders: the status, with the
// spread laid out for its table and bars, and the diagram of this
// instance, its peers and its members (topologyOf), nil for none.
type statusPage struct {
	Status
	View     spreadView
	Topology *topologyView
	// MemberRows are the members, each with its load where it is in the
	// member list, and CommonVersion the version all of them run, "" when
	// they differ, which each row then says.
	MemberRows    []memberRow
	CommonVersion string
}

// memberRow is a member as the table shows it: its status, and its load, nil
// for one that is not in the member list.
type memberRow struct {
	MemberStatus
	Load *spreadRow
}

// memberRowsOf are the rows of the members, and the version all of them run.
func memberRowsOf(members []MemberStatus, loads []spreadRow) ([]memberRow, string) {
	byName := make(map[string]*spreadRow, len(loads))
	for i := range loads {
		byName[loads[i].Member] = &loads[i]
	}
	rows, version := make([]memberRow, 0, len(members)), ""
	for i := range members {
		m := &members[i]
		if i == 0 {
			version = m.Version
		} else if m.Version != version {
			version = ""
		}
		rows = append(rows, memberRow{MemberStatus: *m, Load: byName[m.ID]})
	}
	return rows, version
}

// spreadView is the spread as the page shows it: the load of each member,
// with its bar, and the total. The probe jobs have a table of their own, with
// a row each. FairShareMost is the fair share of the member with the largest
// capacity, which a heavy unit weighs more than, and MaxLoadRatio the most a
// member holds of its fair share.
type spreadView struct {
	Members       []spreadRow
	Total         spreadRow
	FairShareMost float64
	MaxLoadRatio  float64
	Shown         bool
}

// spreadRow is a member's load, or the total's: its targets and their weight. Weight is what it owns and has
// routed, the weight it is placed by. DrainingWeight is what it keeps
// draining, which weighs on the targets' new owners. The bar runs on the
// weight. StaticPct, DrainingPct and ProbePct are its segments' widths, and
// FairPct is where the member's fair share falls. All run from 0 to the most
// a member weighs or a fair share comes to.
type spreadRow struct {
	Member                              string
	Static, Draining, Probe, Total      float64
	Capacity, Weight, DrainingWeight    float64
	FairShare                           float64
	Overloaded                          bool
	StaticPct, DrainingPct, ProbePct    float64
	FairPct                             float64
	StaticText, DrainingText, ProbeText string
}

func statusPageOf(s Status) statusPage {
	page := statusPage{Status: s, Topology: topologyOf(s)}
	if s.Spread != nil {
		page.View = spreadViewOf(s.Spread)
	}
	if s.Members != nil {
		page.MemberRows, page.CommonVersion = memberRowsOf(s.Members.List, page.View.Members)
	}
	return page
}

func spreadViewOf(sp *SpreadStatus) spreadView {
	v := spreadView{Shown: len(sp.Members) > 0, MaxLoadRatio: sp.MaxLoadRatio}
	most := 0.0
	for _, m := range sp.Members {
		most = max(most, m.Weight.Total, m.FairShare)
		v.FairShareMost = max(v.FairShareMost, m.FairShare)
	}
	pct := func(n float64) float64 {
		if most == 0 {
			return 0
		}
		return math.Round(n/most*1000) / 10
	}
	row := func(name string, c, w SpreadCounts) spreadRow {
		return spreadRow{Member: name, Static: c.Static, Draining: c.Draining, Probe: c.Probe, Total: c.Total,
			Weight: w.Static + w.Probe, DrainingWeight: w.Draining}
	}
	for _, m := range sp.Members {
		r := row(m.Member, m.SpreadCounts, m.Weight)
		r.Capacity, r.FairShare, r.Overloaded = m.Capacity, m.FairShare, m.Overloaded
		r.StaticPct, r.DrainingPct, r.ProbePct, r.FairPct = pct(m.Weight.Static), pct(m.Weight.Draining), pct(m.Weight.Probe), pct(m.FairShare)
		r.StaticText = fmt.Sprintf("%s: %s static targets owned, weighing %s", m.Member, count(m.Static), weight(m.Weight.Static))
		r.DrainingText = fmt.Sprintf("%s: %s static targets draining, weighing %s", m.Member, count(m.Draining), weight(m.Weight.Draining))
		r.ProbeText = fmt.Sprintf("%s: %s probe targets routed, weighing %s", m.Member, count(m.Probe), weight(m.Weight.Probe))
		v.Members = append(v.Members, r)
	}
	v.Total = row("Total", sp.Total, sp.TotalWeight)
	return v
}

// count writes a count, average writes an average to a tenth, and
// imbalance a ratio to a hundredth with ×, "–" for none.
func count(n float64) string   { return strconv.FormatFloat(n, 'f', 0, 64) }
func average(n float64) string { return strconv.FormatFloat(n, 'f', 1, 64) }
func imbalance(n float64) string {
	if n == 0 {
		return "–"
	}
	return strconv.FormatFloat(n, 'f', 2, 64) + "×"
}

// weight writes a weight or a capacity as the files write it, to the
// thousandth at most: 2, 0.5, 1.25.
func weight(n float64) string {
	return strconv.FormatFloat(math.Round(n*milli)/milli, 'f', -1, 64)
}

// age writes seconds of an age (how long ago something was) in whole
// seconds, minutes and hours, as the pages write a duration
// (pagekit.Duration): 1m, not 1m0s. The fraction of an age that has run on
// since is no news. An interval configured is written by interval.
func age(s float64) string {
	d := time.Duration(s * float64(time.Second)).Truncate(time.Second)
	if d < time.Second {
		return "0s"
	}
	return pagekit.Duration(d)
}

// interval writes seconds of a configured interval, such as the heartbeat
// interval or a source's refresh interval, as it was given, with its
// fraction kept (pagekit.Duration). A watch interval of 500ms is 500ms, and
// a settle time of 1500ms is 1.5s, where age would write 0s and 1s. The
// seconds are rounded to the nanosecond, a duration's own unit, which is
// what the float of the JSON came from.
func interval(s float64) string {
	return pagekit.Duration(time.Duration(math.Round(s * float64(time.Second))))
}

// shortGeneration is a generation's first 8 characters, which tell
// generations apart on the page; its title has the whole.
func shortGeneration(g string) string {
	if len(g) > 8 {
		return g[:8]
	}
	return g
}

// sourceNames are a probe job's sources' names, a line each, as the probe
// jobs table's filter matches them.
func sourceNames(sources []JobSource) string {
	names := make([]string, 0, len(sources))
	for _, s := range sources {
		names = append(names, s.Name)
	}
	return strings.Join(names, "\n")
}

// jobMatch is a probe job row's data-match: the job, its collector and
// its sources' names, a line each.
func jobMatch(j JobSpread) string {
	return strings.Join([]string{j.Job, j.Collector, sourceNames(j.Sources)}, "\n")
}

var statusFuncs = template.FuncMap{"count": count, "weight": weight, "average": average, "imbalance": imbalance, "age": age, "interval": interval, "duration": pagekit.DurationText, "gen": shortGeneration,
	"listNote": listNote, "match": matchText, "jobMatch": jobMatch, "sourceNames": sourceNames, "plus": plus, "andList": model.AndList,
	"exporterStatus": exporterStatus, "exporterSeries": exporterSeries, "rate": pagekit.Rate, "percent": pagekit.Percent, "resultPill": resultPill, "problem": problem, "nameParts": pagekit.NameParts}

// plus is a + b, for a total of two counts.
func plus(a, b int) int { return a + b }

// statusStyle is the page's own style, after pagekit.Style: its tables, as
// the exporter's status page draws them, numbers right-aligned in figures
// of one width so a column's digits line up, and the bars.
var statusStyle = pagekit.Fill(statusFile("style.css"), map[string]string{"pagekit.SortableStyle": pagekit.SortableStyle}) + statusviews.LongStyle + statusviews.Style

// statusChrome is the page's app shell, the exporter's in its shape
// (pagekit): the sidebar, with the page's cards and the allocator's
// endpoints, and the top bar, with the status page and the view open as
// its sections and the allocator's own links. The frame closes it after its
// main element (statusChromeEnd).
var statusChrome = pagekit.Fill(statusFile("chrome.html"), map[string]string{"pagekit.ThemeToggle": pagekit.ThemeToggle, "pagekit.LogoImage": pagekit.LogoImage, "pagekit.SidebarPlace": pagekit.SidebarPlace})

// statusChromeEnd closes the app shell and runs its script.
var statusChromeEnd = "</div>\n</div>\n<script>" + pagekit.ShellScript + "</script>" + pagekit.Prefetch

// statusTemplate is a page of the frame and the content content
// defines, and contentTemplate its content alone, which a refresh fetches.
func statusTemplate(content string) (page, contentTemplate *template.Template) {
	contentTemplate = template.Must(template.New("content").Funcs(statusFuncs).Funcs(statusviews.Funcs).Parse(statusParts + content))
	page = template.Must(template.Must(template.New("page").Funcs(statusFuncs).Funcs(statusviews.Funcs).Parse(statusParts + content)).Parse(statusFrame))
	return page, contentTemplate
}

var (
	statusPageTemplate, statusContentTemplate = statusTemplate(statusContent)
	memberPageTemplate, memberContentTemplate = statusTemplate(memberContent)
	jobPageTemplate, jobContentTemplate       = statusTemplate(jobContent)
	entryPageTemplate, entryContentTemplate   = statusTemplate(entryContent)
	readsPageTemplate, readsContentTemplate   = statusTemplate(readsContent)
	viewPageTemplate, viewContentTemplate     = statusTemplate(viewContent)
)

// statusFrame frames a page's content (pageFrame).
var statusFrame = statusPageFile("frame.html")

// statusParts are what the status page and the views share: of a member
// (MemberStatus), how long ago its last heartbeat came, marked when one is
// overdue, the bundle it has in force beside the one it is to have, and
// its state; a discovery source's result; a view's targets, labels and the
// note over a list; and the status page's diagram's lines, their texts and
// its boxes (topology.go).
var statusParts = statusPageFile("parts.html") + statusviews.Templates

// statusContent is the page's content, which a refresh swaps in.
var statusContent = statusPageFile("content.html")
