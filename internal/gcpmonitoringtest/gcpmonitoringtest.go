// Package gcpmonitoringtest is a stand-in Cloud Monitoring API for the
// gcpmonitoring request type's tests. It answers metricDescriptors.list
// (with starts_with filters, activeOnly and pages) and timeSeries.list (by
// metric.type and project, within the window asked, with pages) from what a
// test sets, as the v3 REST API answers; metricsScopes.get; the Prometheus API's instant
// query (v1 projects.location.prometheus.api.v1.query), with the answer a
// test sets for each query, since it evaluates no PromQL; Resource Manager's
// projects.search (by parent and state, with pages), for the allocator's
// gcp_projects source; and the metadata server's token endpoint. A request
// without a token it gave is answered 401.
package gcpmonitoringtest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Descriptor is a metric descriptor; Active says it has recent data, which
// activeOnly keeps.
type Descriptor struct {
	Type, Kind, ValueType, Unit, Description string
	IngestDelay, SamplePeriod                string
	Active                                   bool
}

// Series is a time series of a project, as the API writes one; its
// resource's labels get the project's project_id.
type Series struct {
	Project string
	JSON    map[string]any
}

// Call is a request the stand-in was asked.
type Call struct {
	Path   string
	Query  url.Values
	Header http.Header
}

// API is the stand-in. A test sets its fields before it is asked, or
// within Edit.
type API struct {
	mu sync.Mutex
	// URL is its address, http://127.0.0.1:port, the endpoint and the
	// metadata host alike.
	URL string
	// Descriptors are the types each project has, by project ID.
	Descriptors map[string][]Descriptor
	// Series are the series of every project.
	Series []Series
	// Scopes are the projects each scoping project's metrics scope
	// monitors, beyond itself, and those under each folder or
	// organization, keyed folders/<number> or organizations/<number>.
	Scopes map[string][]string
	// Numbers are the projects' numbers, by ID, which metricsScopes.get
	// gives and a filter takes as it takes the ID; a project without one is
	// given by its ID.
	Numbers map[string]string
	// PageSize is how many descriptors a page of a listing holds; 2 unless
	// set, so a test sees pages.
	PageSize int
	// RefuseRead and RefuseList answer the read of a type, or a listing
	// of a prefix, with that status.
	RefuseRead map[string]int
	// RefuseReadsAfter answers 429 to every read but the first so many, 0
	// for none.
	RefuseReadsAfter int
	RefuseList       map[string]int
	// Incomplete are fields added to each page of a type's read, such as
	// executionErrors and unreachable, which say it is incomplete.
	Incomplete map[string]map[string]any
	// RefuseListFrom answers 500 to a listing's page from that page token
	// on, 0 for none, as a listing that fails part way.
	RefuseListFrom int
	// RejectToken is a token answered 401, as one Google revoked.
	RejectToken string
	// Delay is how long a call of the API takes, and MaxInFlight the most
	// reads it answered at once.
	Delay       time.Duration
	MaxInFlight int
	// Projects are what projects.search finds, each as Resource Manager
	// writes a project: name, parent, projectId, state, displayName and
	// labels.
	Projects []map[string]any
	// Tokens counts the tokens given.
	Tokens int
	// PromQL are the answers to PromQL queries, by project ID and query:
	// the Prometheus API's JSON, written as it is, answered 200 unless
	// Status sets another. A query not set is answered 400, bad_data.
	PromQL map[string]map[string]PromAnswer

	inFlight, reads int

	calls []Call
}

// PromAnswer is the answer to a PromQL query: its status, 200 unless set,
// and its body.
type PromAnswer struct {
	Status int
	Body   string
}

// Vector is the Prometheus API's answer of an instant vector, each sample
// its labels and value, evaluated at the time given.
func Vector(at float64, samples ...Sample) PromAnswer {
	result := make([]any, 0, len(samples))
	for _, s := range samples {
		result = append(result, map[string]any{"metric": s.Labels, "value": []any{at, s.Value}})
	}
	body, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": result}})
	return PromAnswer{Body: string(body)}
}

// Sample is a sample of an instant vector: its labels, __name__ among them
// when it has a name, and its value as the API writes one, such as "1.5"
// or "NaN".
type Sample struct {
	Labels map[string]string
	Value  string
}

// Start starts a stand-in with nothing in it, closed when the test ends.
// GCE_METADATA_HOST names it, so the metadata server's token comes from
// it.
func Start(t *testing.T) *API {
	t.Helper()
	a := &API{Descriptors: map[string][]Descriptor{}, Scopes: map[string][]string{}, RefuseRead: map[string]int{}, RefuseList: map[string]int{}, PromQL: map[string]map[string]PromAnswer{}, PageSize: 2}
	server := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(server.Close)
	a.URL = server.URL
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	return a
}

// Edit changes the stand-in under its lock.
func (a *API) Edit(edit func(*API)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	edit(a)
}

// Calls are the API calls asked so far, the token requests left out.
func (a *API) Calls() []Call {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

// Gauge is a GAUGE DOUBLE series of a project with one point.
func Gauge(project, metricType, resourceType string, labels map[string]string, value float64, end string) Series {
	return Series{Project: project, JSON: map[string]any{
		"metric":     map[string]any{"type": metricType, "labels": labels},
		"resource":   map[string]any{"type": resourceType, "labels": map[string]any{"zone": "europe-west1-b"}},
		"metricKind": "GAUGE", "valueType": "DOUBLE",
		"points": []any{map[string]any{"interval": map[string]any{"endTime": end}, "value": map[string]any{"doubleValue": value}}},
	}}
}

var (
	startsWith = regexp.MustCompile(`^metric\.type = starts_with\("([^"]*)"\)$`)
	typeIs     = regexp.MustCompile(`metric\.type = "([^"]*)"`)
	projectIs  = regexp.MustCompile(`project = "([^"]*)"`)
)

func (a *API) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	delay := a.Delay
	if strings.HasSuffix(r.URL.Path, "/timeSeries") {
		a.inFlight++
		a.MaxInFlight = max(a.MaxInFlight, a.inFlight)
		defer func() { a.mu.Lock(); a.inFlight--; a.mu.Unlock() }()
	}
	a.mu.Unlock()
	if delay > 0 && (strings.HasPrefix(r.URL.Path, "/v3/") || strings.HasPrefix(r.URL.Path, "/v1/")) {
		time.Sleep(delay)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/token" {
		if r.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "missing Metadata-Flavor", http.StatusForbidden)
			return
		}
		a.Tokens++
		writeJSON(w, map[string]any{"access_token": fmt.Sprintf("token-%d", a.Tokens), "expires_in": 3600})
		return
	}
	a.calls = append(a.calls, Call{Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone()})
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer token-") || (a.RejectToken != "" && r.Header.Get("Authorization") == "Bearer "+a.RejectToken) {
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, googleError(http.StatusUnauthorized, "UNAUTHENTICATED", "Request had invalid authentication credentials."))
		return
	}
	if r.URL.Path == "/v3/projects:search" {
		a.search(w, r)
		return
	}
	if project, ok := strings.CutPrefix(r.URL.Path, "/v1/locations/global/metricsScopes/"); ok {
		name := "locations/global/metricsScopes/" + a.number(project)
		monitored := []any{map[string]any{"name": name + "/projects/000", "isTombstoned": true}}
		for _, p := range a.Scopes[project] {
			monitored = append(monitored, map[string]any{"name": name + "/projects/" + a.number(p)})
		}
		writeJSON(w, map[string]any{"name": name, "monitoredProjects": monitored})
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/v1/projects/"); ok {
		a.promql(w, r, rest)
		return
	}
	// A folder or an organization is read as the projects Scopes gives it,
	// "folders/<number>" its key; its types are listed in no call, as
	// Google lists a project's alone.
	for _, parent := range []string{"folders", "organizations"} {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/v3/"+parent+"/"); ok {
			id, rest, _ := strings.Cut(rest, "/")
			if rest != "timeSeries" {
				w.WriteHeader(http.StatusNotFound)
				writeJSON(w, googleError(http.StatusNotFound, "NOT_FOUND", "the stand-in serves a "+parent+"'s timeSeries alone, as Google lists a project's types alone"))
				return
			}
			a.read(w, r, parent+"/"+id)
			return
		}
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v3/projects/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	project, rest, _ := strings.Cut(rest, "/")
	switch rest {
	case "metricDescriptors":
		a.list(w, r, project)
	case "timeSeries":
		a.read(w, r, project)
	default:
		http.NotFound(w, r)
	}
}

// number is a project's number, or its ID without one.
func (a *API) number(project string) string {
	if n := a.Numbers[project]; n != "" {
		return n
	}
	return project
}

// scope is the projects a project's reads see: itself and those it
// monitors.
func (a *API) scope(project string) []string {
	if strings.Contains(project, "/") { // a folder or an organization
		return a.Scopes[project]
	}
	return append([]string{project}, a.Scopes[project]...)
}

func (a *API) list(w http.ResponseWriter, r *http.Request, project string) {
	q := r.URL.Query()
	m := startsWith.FindStringSubmatch(q.Get("filter"))
	if m == nil {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, googleError(http.StatusBadRequest, "INVALID_ARGUMENT", "the stand-in lists by metric.type = starts_with(...) alone"))
		return
	}
	if status := a.RefuseList[m[1]]; status != 0 {
		w.WriteHeader(status)
		writeJSON(w, googleError(status, "REFUSED", "refused by the test"))
		return
	}
	if from, _ := strconv.Atoi(q.Get("pageToken")); a.RefuseListFrom > 0 && from >= a.RefuseListFrom {
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, googleError(http.StatusInternalServerError, "INTERNAL", "failed part way, by the test"))
		return
	}
	var found []map[string]any
	seen := map[string]bool{}
	for _, p := range a.scope(project) {
		for _, d := range a.Descriptors[p] {
			if !strings.HasPrefix(d.Type, m[1]) || seen[d.Type] || (q.Get("activeOnly") == "true" && !d.Active) {
				continue
			}
			seen[d.Type] = true
			found = append(found, descriptorJSON(d))
		}
	}
	from, _ := strconv.Atoi(q.Get("pageToken"))
	to := min(from+a.PageSize, len(found))
	page := map[string]any{"metricDescriptors": found[min(from, len(found)):to]}
	if to < len(found) {
		page["nextPageToken"] = strconv.Itoa(to)
	}
	writeJSON(w, page)
}

func (a *API) read(w http.ResponseWriter, r *http.Request, project string) {
	q := r.URL.Query()
	m := typeIs.FindStringSubmatch(q.Get("filter"))
	if m == nil || q.Get("interval.endTime") == "" || q.Get("view") != "FULL" {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, googleError(http.StatusBadRequest, "INVALID_ARGUMENT", "want a metric.type filter, an interval and view FULL"))
		return
	}
	if status := a.RefuseRead[m[1]]; status != 0 {
		w.WriteHeader(status)
		writeJSON(w, googleError(status, "REFUSED", "refused by the test"))
		return
	}
	a.reads++
	if a.RefuseReadsAfter > 0 && a.reads > a.RefuseReadsAfter {
		w.WriteHeader(http.StatusTooManyRequests)
		writeJSON(w, googleError(http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "refused by the test"))
		return
	}
	// The projects a filter names, one or several joined by OR.
	var only []string
	for _, p := range projectIs.FindAllStringSubmatch(q.Get("filter"), -1) {
		only = append(only, p[1])
	}
	scope := a.scope(project)
	var found []any
	for _, s := range a.Series {
		metric, _ := s.JSON["metric"].(map[string]any)
		if metric["type"] != m[1] || !slices.Contains(scope, s.Project) || (len(only) > 0 && !slices.Contains(only, s.Project) && !slices.Contains(only, a.number(s.Project))) {
			continue
		}
		if series := inWindow(withProject(s), q.Get("interval.startTime"), q.Get("interval.endTime")); series != nil {
			onlyGrouped(series, q)
			found = append(found, series)
		}
	}
	size, _ := strconv.Atoi(q.Get("pageSize"))
	if size <= 0 {
		size = 100_000
	}
	from, _ := strconv.Atoi(q.Get("pageToken"))
	to := min(from+size, len(found))
	page := map[string]any{"timeSeries": found[min(from, len(found)):to]}
	maps.Copy(page, a.Incomplete[m[1]])
	if to < len(found) {
		page["nextPageToken"] = strconv.Itoa(to)
	}
	writeJSON(w, page)
}

// quoted is a metadata label's name as a groupByFields writes it: in quotes
// when it holds a character other than a letter, a digit and _.
func quoted(name string) string {
	if strings.ContainsFunc(name, func(r rune) bool {
		return r != '_' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	}) {
		return strconv.Quote(name)
	}
	return name
}

// onlyGrouped leaves of a series' metadata the labels the read's reducer
// groups by, as the API returns no other.
func onlyGrouped(series map[string]any, q url.Values) {
	metadata, _ := series["metadata"].(map[string]any)
	for group, field := range map[string]string{"systemLabels": "metadata.system_labels.", "userLabels": "metadata.user_labels."} {
		labels, _ := metadata[group].(map[string]any)
		for name := range labels {
			if q.Get("aggregation.crossSeriesReducer") == "" || !slices.Contains(q["aggregation.groupByFields"], field+quoted(name)) {
				delete(labels, name)
			}
		}
	}
}

// parentIs is a parent term of a projects.search query.
var parentIs = regexp.MustCompile(`parent:((folders|organizations)/[0-9]+)`)

// search answers projects.search: the projects whose parent the query
// names, or every one without, of state ACTIVE when it asks for that, a
// page of pageSize at a time.
func (a *API) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := q.Get("query")
	var parents []string
	for _, m := range parentIs.FindAllStringSubmatch(query, -1) {
		parents = append(parents, m[1])
	}
	var found []map[string]any
	for _, p := range a.Projects {
		parent, _ := p["parent"].(string)
		if len(parents) > 0 && !slices.Contains(parents, parent) {
			continue
		}
		if strings.Contains(query, "state:ACTIVE") && p["state"] != "ACTIVE" {
			continue
		}
		found = append(found, p)
	}
	size, _ := strconv.Atoi(q.Get("pageSize"))
	if size <= 0 || size > a.PageSize {
		size = a.PageSize
	}
	from, _ := strconv.Atoi(q.Get("pageToken"))
	to := min(from+size, len(found))
	page := map[string]any{"projects": found[min(from, len(found)):to]}
	if to < len(found) {
		page["nextPageToken"] = strconv.Itoa(to)
	}
	writeJSON(w, page)
}

// inWindow is series with the points that end within [start, end] alone,
// as the API reads a window, nil when none does. A point the stand-in
// cannot read the end of is kept.
func inWindow(series map[string]any, start, end string) map[string]any {
	from, errFrom := time.Parse(time.RFC3339Nano, start)
	to, errTo := time.Parse(time.RFC3339Nano, end)
	points, _ := series["points"].([]any)
	var kept []any
	for _, p := range points {
		interval, _ := p.(map[string]any)["interval"].(map[string]any)
		text, _ := interval["endTime"].(string)
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil || errFrom != nil || errTo != nil || !at.Before(from) && !at.After(to) {
			kept = append(kept, p)
		}
	}
	if len(points) > 0 && len(kept) == 0 {
		return nil
	}
	series["points"] = kept
	return series
}

// withProject is a series' JSON with its project's project_id among its
// resource's labels.
func withProject(s Series) map[string]any {
	b, _ := json.Marshal(s.JSON)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	resource, _ := out["resource"].(map[string]any)
	if resource == nil {
		resource = map[string]any{}
		out["resource"] = resource
	}
	labels, _ := resource["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		resource["labels"] = labels
	}
	labels["project_id"] = s.Project
	return out
}

func descriptorJSON(d Descriptor) map[string]any {
	out := map[string]any{"type": d.Type, "metricKind": d.Kind, "valueType": d.ValueType, "unit": d.Unit, "description": d.Description}
	if d.IngestDelay != "" || d.SamplePeriod != "" {
		out["metadata"] = map[string]any{"ingestDelay": d.IngestDelay, "samplePeriod": d.SamplePeriod}
	}
	return out
}

// promql answers an instant query of a project, rest the path after
// /v1/projects/, with the answer set for it.
func (a *API) promql(w http.ResponseWriter, r *http.Request, rest string) {
	project, path, _ := strings.Cut(rest, "/")
	if path != "location/global/prometheus/api/v1/query" || r.Method != http.MethodGet {
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, googleError(http.StatusNotFound, "NOT_FOUND", "the stand-in answers a GET of location/global/prometheus/api/v1/query alone"))
		return
	}
	query := r.URL.Query().Get("query")
	answer, ok := a.PromQL[project][query]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"status": "error", "errorType": "bad_data", "error": fmt.Sprintf("the stand-in has no answer for %q of project %s", query, project)})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if answer.Status != 0 {
		w.WriteHeader(answer.Status)
	}
	_, _ = w.Write([]byte(answer.Body))
}

func googleError(code int, status, message string) map[string]any {
	return map[string]any{"error": map[string]any{"code": code, "status": status, "message": message}}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
