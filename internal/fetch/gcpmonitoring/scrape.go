package gcpmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// scrapeNow is the clock of a scrape's windows; a test sets it.
var scrapeNow = hook.New(time.Now)

// document is what a scrape found, as the transforms read it.
type document struct {
	// Target is the target's name, which the calls name.
	Target string   `json:"target"`
	Series []series `json:"series"`
	// Types are the types read, each with how its read went.
	Types           []typeRead `json:"types"`
	Errors          []string   `json:"errors"`
	Calls           int64      `json:"calls"`
	SeriesReturned  int64      `json:"series_returned"`
	Duplicates      int64      `json:"duplicates"`
	Dropped         int64      `json:"dropped"`
	DurationSeconds float64    `json:"duration_seconds"`
}

// series is a time series as the answer keeps it: its newest point.
type series struct {
	Type           string            `json:"type"`
	Kind           string            `json:"kind"`
	ValueType      string            `json:"value_type"`
	Unit           string            `json:"unit"`
	ResourceType   string            `json:"resource_type"`
	ProjectID      string            `json:"project_id"`
	MetricLabels   map[string]string `json:"metric_labels"`
	ResourceLabels map[string]string `json:"resource_labels"`
	MetadataLabels map[string]string `json:"metadata_labels"`
	// Value is the point's value; a distribution's is its count.
	Value        number     `json:"value"`
	EndTime      time.Time  `json:"end_time"`
	Distribution *histogram `json:"distribution,omitempty"`
	key          string     // seriesKey
	help         string     // the descriptor's description
}

// histogram is a distribution as Prometheus counts it: buckets by their
// upper bound, cumulative, the last +Inf.
type histogram struct {
	Count   float64  `json:"count"`
	Sum     number   `json:"sum"`
	Buckets []bucket `json:"buckets"`
}

type bucket struct {
	LE    float64 `json:"le"`
	Count float64 `json:"count"`
}

// MarshalJSON writes the bound as Prometheus writes le, a string, so the
// last is "+Inf", which JSON has no number for.
func (b bucket) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		LE    string  `json:"le"`
		Count float64 `json:"count"`
	}{fetch.PromValue(b.LE), b.Count})
}

// UnmarshalJSON reads a bucket as MarshalJSON writes it.
func (b *bucket) UnmarshalJSON(data []byte) error {
	var written struct {
		LE    string  `json:"le"`
		Count float64 `json:"count"`
	}
	if err := json.Unmarshal(data, &written); err != nil {
		return err
	}
	le, err := strconv.ParseFloat(written.LE, 64)
	if err != nil {
		return err
	}
	b.LE, b.Count = le, written.Count
	return nil
}

// typeRead is how one type's read went, with what its descriptor says of
// it and the window read.
type typeRead struct {
	Type      string `json:"type"`
	Kind      string `json:"kind"`
	ValueType string `json:"value_type"`
	Unit      string `json:"unit"`
	// SamplePeriod and IngestDelay are the descriptor's, as Google writes
	// a duration, such as "60s"; empty when it gives none.
	SamplePeriod string    `json:"sample_period,omitempty"`
	IngestDelay  string    `json:"ingest_delay,omitempty"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	// Projects are the monitored projects the read named, of an entry with
	// shard_by project.
	Projects int     `json:"projects,omitempty"`
	Series   int     `json:"series"`
	Seconds  float64 `json:"seconds"`
	// Error is why the read failed, or what is missing from one that is
	// incomplete.
	Error string `json:"error,omitempty"`
}

// Fetch performs one scrape of a gcpmonitoring collector: the types to
// read, their reads, and the answer of what they returned.
func (gcpRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	r := gcpRequest(c)
	name, part, err := parseTarget(target)
	if err != nil {
		return nil, fmt.Errorf("%s %w", target, err)
	}
	shown, _ := targetName(target)
	if len(r.PromQL) > 0 {
		return fetchPromQL(ctx, target, name, shown, part, c, overrides, r)
	}
	rendered, user, lookback, err := render(r, overrides.Params)
	if err != nil {
		return nil, err
	}
	sc := &scrapeRun{r: r, name: name, shown: shown, part: part, lookback: lookback, only: overrides.ReadOnly, static: staticOf(c, target, overrides)}
	if sc.only != "" {
		if rendered, err = onlyEntries(sc.only, name, part, rendered); err != nil {
			return nil, fmt.Errorf("%s: %w", shown, err)
		}
	}
	reads := make([]string, len(rendered))
	for i, m := range rendered {
		reads[i] = m.Prefix + m.Type
	}
	sc.reads = strings.Join(reads, ", ")
	tokens, err := fetch.SharedGCPTokens(r.CredentialsFile, fetch.GCPMonitoringReadScope)
	if err != nil {
		return nil, err
	}
	sc.k = &caller{c: c, overrides: overrides, endpoint: r.APIURL, tokens: tokens, user: strings.TrimPrefix(user, "projects/"), charged: name, account: accountOf(c.Name)}
	if sc.k.user != "" {
		sc.k.charged = "projects/" + sc.k.user
	}
	// Cloud Monitoring lists a project's types alone, so a folder's or an
	// organization's are listed in user_project.
	sc.types = name
	if !strings.HasPrefix(name, "projects/") {
		if sc.k.user == "" {
			return nil, fmt.Errorf("%s: a folder or an organization needs request.user_project, the project its metric types are listed in, which Cloud Monitoring lists for a project alone", name)
		}
		sc.types = sc.k.charged
	}
	sc.doc = &document{Target: shown, Series: []series{}, Types: []typeRead{}, Errors: []string{}}
	reading, done := readingTime(ctx)
	defer done()
	// Asked for once before the calls that are made at once need it.
	if _, _, err := tokens.Token(reading); err != nil {
		err = fmt.Errorf("%s: %w", shown, &tokenError{err})
		sc.failed(c.Name, err)
		return nil, err
	}
	plan, err := sc.plan(reading, rendered)
	if err != nil {
		sc.failed(c.Name, err)
		return nil, err
	}
	kept, err := sc.readAll(ctx, reading, plan)
	if err != nil {
		sc.failed(c.Name, err)
		return nil, err
	}
	doc := sc.doc
	for _, key := range model.SortedKeys(kept) {
		doc.Series = append(doc.Series, *kept[key])
	}
	doc.Calls = sc.k.calls.Load()
	for _, t := range doc.Types {
		doc.SeriesReturned += int64(t.Series)
	}
	var text []byte
	if c.Request.Format == formatStackdriver {
		var left int
		text, left = exposition(doc.Series, r.Timestamps)
		if left > 0 {
			doc.Dropped += int64(left)
			doc.Errors = append(doc.Errors, fmt.Sprintf("%d series left out, as their names and labels in stackdriver_exporter's form are another series'; request.format document tells them apart", left))
		}
	}
	sc.k.account.duplicates.Add(doc.Duplicates)
	sc.k.account.dropped.Add(doc.Dropped)
	doc.DurationSeconds = time.Since(start).Seconds()
	sc.record(c.Name)
	partial := ""
	if sc.unlisted > 0 || doc.typesRead() < len(doc.Types) {
		partial = partialText(doc)
	}
	if c.Request.Format == formatStackdriver {
		return textAnswer(text, target, c, start, partial), nil
	}
	return jsonAnswer(doc, target, c, start, partial)
}

// typesRead is how many of the document's reads came back whole.
func (doc *document) typesRead() int {
	n := 0
	for _, t := range doc.Types {
		if t.Error == "" {
			n++
		}
	}
	return n
}

// partialText says what a scrape that succeeded could not read, for
// fetch.HTTPResponse.Partial: how many reads came back, and the document's
// first error.
func partialText(doc *document) string {
	text := fmt.Sprintf("%d of %d read", doc.typesRead(), len(doc.Types))
	if doc.typesRead() == len(doc.Types) {
		text = "not every type listed"
	}
	if len(doc.Errors) > 0 {
		text += ": " + doc.Errors[0]
	}
	return text
}

// scrapeRun is one scrape's settings and what it has found so far.
type scrapeRun struct {
	r        GCPMonitoringConfig
	name     string        // the project, folder or organization the calls name
	shown    string        // the target, its shard with it
	part     fetch.Shard   // what of it the scrape reads
	lookback time.Duration // as a placeholder filled it
	// types is the project whose metric types are listed: the target, or
	// user_project's for a folder or an organization.
	types string
	// reads are the entries' prefixes and types, filled, as the status
	// page names what a target reads.
	reads string
	k     *caller
	doc   *document
	// unlisted counts the entries whose types could not be listed.
	unlisted int
	// only is the one type to read, "" for them all (readonly.go).
	only string
	// static is the static target scraped, the zero value for a probe.
	static staticTarget
}

// staticOf is the static target a request with overrides is of.
func staticOf(c *model.Collector, target string, overrides fetch.RequestOverrides) staticTarget {
	if overrides.StaticTarget == "" {
		return staticTarget{}
	}
	return staticTarget{overrides.StaticTarget, c.Name, target}
}

// record keeps how the scrape went on the status page. A run that read one
// type alone is no scrape of the target, and leaves its row as it was.
func (sc *scrapeRun) record(collector string) {
	if sc.only == "" {
		recordTarget(sc.key(collector), sc.doc, sc.k.charged, sc.static)
	}
}

// failed keeps on the status page a scrape that failed as a whole, with
// its error, so a target whose scrapes fail, as on a 429, shows why rather
// than its last scrape that did not.
func (sc *scrapeRun) failed(collector string, err error) {
	sc.doc.Calls = sc.k.calls.Load()
	sc.doc.Errors = []string{err.Error()}
	sc.record(collector)
}

// key is the scrape's row of the status page's targets table: the
// target, and the prefixes and types it reads.
func (sc *scrapeRun) key(collector string) targetKey {
	return targetKey{collector, sc.shown, sc.reads}
}

// planned is a type to read, with the entry it comes of and, of an entry
// split by project, the monitored projects the read names.
type planned struct {
	d        descriptor
	metric   Metric
	projects []string
	// unlisted says no listing has the type, which the entry names.
	unlisted bool
}

// readingTime is ctx with the time a scrape may spend reading: a tenth of
// what is left of it, two seconds at most, is kept for the answer to be
// made and transformed, so a scrape the deadline cuts short still answers
// what it read.
func readingTime(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-min(time.Until(deadline)/10, 2*time.Second)))
}

// plan is the types to read: each entry's type, or those its prefix
// lists, each once, those of them that are the target's shard's.
func (sc *scrapeRun) plan(ctx context.Context, rendered []Metric) ([]planned, error) {
	found := make([]*listing, len(rendered))
	failures, at := eachAtOnce(ctx, len(rendered), sc.r.Concurrency, func(ctx context.Context, i int) (err error) {
		found[i], err = sc.listEntry(ctx, rendered[i])
		return err
	})
	if at >= 0 {
		return nil, fmt.Errorf("%s: %w", sc.shown, failures[at])
	}
	var plan []planned
	seen := map[string]bool{}
	for i, m := range rendered {
		l := found[i]
		if failures[i] != nil {
			sc.unlisted++
			sc.k.account.unread.Add(1)
			sc.doc.Errors = append(sc.doc.Errors, failures[i].Error())
			continue
		}
		groups := [][]string{nil}
		if m.ShardBy == shardByProject && len(l.types) > 0 {
			scope, err := sc.k.monitored(ctx, sc.name, time.Duration(sc.r.DescriptorTTL))
			switch {
			case err != nil && fatal(err):
				return nil, fmt.Errorf("%s: %w", sc.shown, err)
			case err != nil:
				sc.unlisted++
				sc.k.account.unread.Add(1)
				sc.doc.Errors = append(sc.doc.Errors, err.Error())
				groups = nil
			default:
				if scope.err != "" {
					sc.doc.Errors = append(sc.doc.Errors, fmt.Sprintf("listing the projects %s monitors failed, and the listing of %s is used: %s", sc.name, scope.listed.UTC().Format(time.RFC3339), scope.err))
				}
				groups = projectsOf(sc.part, scope.projects)
			}
		}
		if l.err != "" {
			sc.doc.Errors = append(sc.doc.Errors, fmt.Sprintf("listing %s failed, and the listing of %s is used: %s", m.Prefix+m.Type, l.listed.UTC().Format(time.RFC3339), l.err))
		}
		for _, d := range l.types {
			if seen[d.Type] || sc.only != "" && d.Type != sc.only { // an entry before reads it already
				continue
			}
			// Every shard sees the type taken, whichever of them reads it.
			seen[d.Type] = true
			if m.ShardBy != shardByProject && !sc.part.Has(d.Type) {
				continue
			}
			for _, projects := range groups {
				plan = append(plan, planned{d: d, metric: m, projects: projects, unlisted: d.MetricKind == ""})
			}
		}
	}
	if len(plan) == 0 && len(sc.doc.Errors) > 0 {
		return nil, fmt.Errorf("%s: nothing to read: %s", sc.shown, strings.Join(sc.doc.Errors, "; "))
	}
	if len(plan) == 0 && sc.only != "" {
		return nil, sc.notListed(rendered)
	}
	return plan, nil
}

// listEntry is the types an entry reads. One type is listed as a prefix of
// its own name, with every type whether it has data or not, and taken
// alone from the listing. A type the listing lacks is read all the same,
// without what a descriptor says of it: a scoping project need not list a
// custom type that only a project it monitors, or one under a folder,
// defines. Another shard's type is not listed at all.
func (sc *scrapeRun) listEntry(ctx context.Context, m Metric) (*listing, error) {
	ttl := time.Duration(sc.r.DescriptorTTL)
	if m.Prefix != "" {
		return sc.k.listPrefix(ctx, sc.types, m.Prefix, *sc.r.ActiveOnly, ttl)
	}
	alone := &listing{types: []descriptor{{Type: m.Type}}}
	if m.ShardBy != shardByProject && !sc.part.Has(m.Type) {
		return alone, nil
	}
	l, err := sc.k.listPrefix(ctx, sc.types, m.Type, false, ttl)
	if err != nil {
		return nil, err
	}
	if l = l.only(m.Type); len(l.types) == 0 {
		l.types = alone.types
	}
	return l, nil
}

// readAll reads each type of plan, concurrency of them at once, and keeps
// the newest point of each series. A 429 or the end of reading, ctx's time
// for it, stops the reads still to come, and the scrape answers what it has
// read, the rest among its errors.
func (sc *scrapeRun) readAll(ctx, reading context.Context, plan []planned) (map[string]*series, error) {
	r := sc.r
	var mu sync.Mutex
	kept := map[string]*series{}
	var duplicates, dropped int64
	reads := make([]typeRead, len(plan))
	now := scrapeNow.Get()()
	failures, at := eachAtOnce(reading, len(plan), r.Concurrency, func(ctx context.Context, i int) error {
		p := plan[i]
		began := time.Now()
		req := readRequest{name: sc.name, metricType: p.d.Type, filter: filterOf(p.d.Type, p.metric.Filter, r.Scope, strings.TrimPrefix(sc.name, "projects/"), p.projects), aggregation: p.metric.Aggregation, pageSize: r.PageSize}
		req.start, req.end = windowOf(now, sc.lookback, r.IngestDelay, p.d, p.metric.Aggregation)
		n, incomplete, err := sc.k.read(ctx, req, func(page []timeSeries) {
			// Made before the lock, which the reads at once share.
			made := make([]*series, 0, len(page))
			for i := range page {
				if s, ok := seriesOf(&page[i], &p.d, r.MetadataLabels); ok {
					made = append(made, s)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			dropped += int64(len(page) - len(made))
			for _, s := range made {
				if other := kept[s.key]; other != nil {
					duplicates++
					if !s.EndTime.After(other.EndTime) {
						continue
					}
				}
				kept[s.key] = s
			}
		})
		reads[i] = typeRead{Start: req.start, End: req.end, Series: n, Seconds: time.Since(began).Seconds()}
		switch {
		case err == nil && incomplete != "" && n == 0: // a read that is incomplete and returned nothing failed
			err = errors.New(incomplete)
		case err == nil && p.unlisted && n == 0:
			none := fmt.Sprintf("%s has no metric type %s, and a read of it returned nothing", sc.types, p.d.Type)
			switch {
			case sc.part.Whole():
				err = errors.New(none)
			case p.projects == nil: // the shard may have no other type, and is well
				incomplete = none
			default: // the projects of another shard may have it
			}
		}
		reads[i].Error = incomplete
		return err
	})
	for i, p := range plan {
		d := p.d
		reads[i].Type, reads[i].Kind, reads[i].ValueType, reads[i].Unit = d.Type, d.MetricKind, d.ValueType, d.Unit
		reads[i].SamplePeriod, reads[i].IngestDelay, reads[i].Projects = d.Metadata.SamplePeriod, d.Metadata.IngestDelay, len(p.projects)
		if failures[i] != nil {
			reads[i].Error = failures[i].Error()
		}
		if reads[i].Error != "" {
			sc.k.account.unread.Add(1)
		}
	}
	what := func(i int) string { return "reading " + plan[i].d.Type }
	if err := failedWhole(ctx, failures, at, what, "read"); err != nil {
		return nil, fmt.Errorf("%s: %w", sc.shown, err)
	}
	sc.doc.Errors = append(sc.doc.Errors, failureTexts(failures, what, func(i int) []string {
		if reads[i].Error == "" {
			return nil
		}
		return []string{what(i) + ": " + reads[i].Error}
	})...)
	sc.doc.Types = reads
	sc.doc.Duplicates, sc.doc.Dropped = duplicates, dropped
	return kept, nil
}

// notMade is the failure of a read or a query that was not made, since what
// it is of cut the scrape short.
type notMade struct{ of error }

func (e *notMade) Error() string { return "not read, as the scrape was cut short: " + e.of.Error() }
func (e *notMade) Unwrap() error { return e.of }

// failedWhole is the failure of the whole scrape that its reads' failures
// make, nil when it has something to answer: no token, or one refused, ctx,
// the scrape's own, having ended, or no read that came back. what names the
// i-th read, and kind what a read is called.
func failedWhole(ctx context.Context, failures []error, at int, what func(i int) string, kind string) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case at >= 0 && (withoutToken(failures[at]) || unauthenticated(failures[at])),
		at >= 0 && !slices.Contains(failures, nil):
		return fmt.Errorf("%s: %w", what(at), failures[at])
	case len(failures) > 0 && !slices.Contains(failures, nil):
		return fmt.Errorf("every %s failed, the first with: %w", kind, failures[0])
	}
	return nil
}

// failureTexts are the failures as a document's errors: each read's that
// failed, the notes on each that came back, and in one the reads that were
// not made, which may be hundreds: the first, as it says most.
func failureTexts(failures []error, what func(i int) string, notes func(i int) []string) []string {
	var out []string
	var cut *notMade
	n := 0
	for i, err := range failures {
		var none *notMade
		switch {
		case errors.As(err, &none):
			cut, n = none, n+1
		case err != nil:
			out = append(out, what(i)+": "+err.Error())
		default:
			out = append(out, notes(i)...)
		}
	}
	if n > 0 {
		why := cut.of.Error()
		if isDeadline(cut.of) {
			why = "its time ran out"
		}
		out = slices.Insert(out, 0, fmt.Sprintf("%d of %d not read, as the scrape was cut short: %s", n, len(failures), why))
	}
	return out
}

// eachAtOnce runs do for each of n items, concurrency at once, and returns
// each one's failure. The first failure that is of the whole scrape
// (fatal), at its index, -1 for none, keeps the rest from starting, each
// failing with notMade, and so does ctx's end. The items running then go
// on to their end, their calls made and billed already, but when no call
// can succeed, for want of a token. Each item's requests are recorded in a
// trace of their own (fetch.WithItemTrace), added to the trip's in the
// items' order once all have ended, so each request keeps its own outcome
// and timings.
func eachAtOnce(ctx context.Context, n, concurrency int, do func(ctx context.Context, i int) error) (failures []error, at int) {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	failures, at = make([]error, n), -1
	var mu sync.Mutex
	stopped := make(chan struct{})
	slots := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	var panicked fetch.GoroutinePanics
	merges := make([]func(), n)
	defer func() {
		for _, merge := range merges {
			if merge != nil {
				merge()
			}
		}
	}()
	started := 0
	for ; started < n; started++ {
		i := started
		select {
		case slots <- struct{}{}:
		case <-stopped:
		case <-run.Done():
		}
		// More than one may have been ready.
		select {
		case <-stopped:
		default:
			if run.Err() == nil {
				item, merge := fetch.WithItemTrace(run)
				merges[i] = merge
				wg.Add(1)
				go func() {
					defer func() { <-slots; wg.Done() }()
					defer panicked.Keep()
					err := do(item, i)
					failures[i] = err
					if err == nil || !fatal(err) {
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if at < 0 {
						at = i
						close(stopped)
					}
					if withoutToken(err) || unauthenticated(err) {
						cancel()
					}
				}()
				continue
			}
		}
		break
	}
	wg.Wait()
	panicked.Raise()
	cause := ctx.Err()
	if at >= 0 {
		cause = failures[at]
	}
	for i := started; i < n; i++ {
		failures[i] = &notMade{cause}
	}
	return failures, at
}

// textAnswer is a scrape's answer as Prometheus text. Like the document,
// fetch.AnswerJSON's, it has no status of its own: it is made of many
// calls' answers.
func textAnswer(text []byte, target string, c *model.Collector, start time.Time, partial string) *fetch.HTTPResponse {
	resp := fetch.JSONBody(text, target, c, start)
	resp.Headers = http.Header{"Content-Type": {fetch.PromTextContentType}}
	resp.Partial = partial
	return resp
}

// jsonAnswer is a scrape's answer as its document.
func jsonAnswer(doc any, target string, c *model.Collector, start time.Time, partial string) (*fetch.HTTPResponse, error) {
	resp, err := fetch.AnswerJSON(doc, target, c, start)
	if err != nil {
		return nil, err
	}
	resp.Partial = partial
	return resp, nil
}

// fatal says a failure is of the whole scrape, not of one type: no token,
// the token refused, a 429, or the deadline past.
func fatal(err error) bool {
	return withoutToken(err) || unauthenticated(err) || tooManyRequests(err) || isDeadline(err)
}

func isDeadline(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), context.DeadlineExceeded.Error())
}

// filler fills the placeholders of templated keys from a probe's
// parameters, keeping the first failure, after which it fills no more.
type filler struct {
	params map[string]string
	err    error
}

// fill is text, where names it, with its placeholders filled.
func (f *filler) fill(where, text string) string {
	if f.err != nil || !fetch.HasPathParams(text) {
		return text
	}
	out, err := fetch.TemplateField{Where: where, Text: text, Kind: templateKind}.Render(f.params)
	f.err = err
	return out
}

// user is user_project with its placeholders filled, held to what a
// written one is.
func (f *filler) user(r GCPMonitoringConfig) (string, error) {
	user := f.fill("request.user_project", r.UserProject)
	if f.err == nil && user != "" && !projectPattern.MatchString(strings.TrimPrefix(user, "projects/")) {
		return "", fmt.Errorf("request.user_project is %q once its placeholders are filled, which is no project", user)
	}
	return user, f.err
}

// render fills the placeholders of the request's templated keys.
func render(r GCPMonitoringConfig, params map[string]string) (metrics []Metric, user string, lookback time.Duration, err error) {
	f := &filler{params: params}
	metrics = make([]Metric, len(r.Metrics))
	for i, m := range r.Metrics {
		m.Prefix = f.fill(fmt.Sprintf("request.metrics[%d].prefix", i), m.Prefix)
		m.Type = f.fill(fmt.Sprintf("request.metrics[%d].type", i), m.Type)
		m.Filter = f.fill(fmt.Sprintf("request.metrics[%d].filter", i), m.Filter)
		metrics[i] = m
	}
	text := f.fill("request.lookback", r.Lookback)
	if user, err = f.user(r); err != nil {
		return nil, "", 0, err
	}
	if lookback, err = parseLookback(text); err != nil {
		return nil, "", 0, fmt.Errorf("request.lookback, its placeholders filled, %w", err)
	}
	// A filled value is held to what a written one is, so a parameter
	// cannot make a call name another path of the API.
	for i, m := range metrics {
		if m.Prefix == "" && m.Type == "" {
			return nil, "", 0, fmt.Errorf("request.metrics[%d] is empty once its placeholders are filled; give the parameter a value", i)
		}
		if err := checkMetric(fmt.Sprintf("request.metrics[%d], its placeholders filled,", i), m, lookback); err != nil {
			return nil, "", 0, err
		}
	}
	return metrics, user, lookback, nil
}

// filterOf is the filter of a type's read: its type, the entry's filter,
// and, with scope own, the target project, which a scoping project's read
// would otherwise go beyond, or the monitored projects of a group.
func filterOf(metricType, filter, scope, project string, group []string) string {
	parts := []string{fmt.Sprintf("metric.type = %q", metricType)}
	if filter != "" {
		parts = append(parts, "("+filter+")")
	}
	if scope == scopeOwn {
		parts = append(parts, fmt.Sprintf("project = %q", project))
	}
	if len(group) > 0 {
		projects := make([]string, len(group))
		for i, p := range group {
			projects[i] = fmt.Sprintf("project = %q", p)
		}
		parts = append(parts, "("+strings.Join(projects, " OR ")+")")
	}
	return strings.Join(parts, " AND ")
}

// windowOf is a type's read window: ending its ingest delay before now,
// lookback long, or the type's sample period when that is longer, aligned
// to the alignment period when there is one, so two instances, or two
// scrapes, ask the same window.
func windowOf(now time.Time, lookback time.Duration, ingestDelay string, d descriptor, a *Aggregation) (start, end time.Time) {
	delay := googleDuration(d.Metadata.IngestDelay)
	if ingestDelay != ingestDelayAuto {
		delay, _ = time.ParseDuration(ingestDelay)
	}
	end = now.Add(-delay)
	// A type sampled less often than lookback would often have no point in
	// it: its window is a sample period long.
	start = end.Add(-max(lookback, googleDuration(d.Metadata.SamplePeriod)))
	if a != nil && a.AlignmentPeriod > 0 {
		period := time.Duration(a.AlignmentPeriod)
		end = end.Truncate(period)
		start = start.Truncate(period)
	}
	return start, end
}

// seriesKey is a series' identity: its type and every label, each name
// and value apart, joined by a byte no UTF-8 text holds, so no label value
// can make two series one.
func seriesKey(s *series) string {
	var b strings.Builder
	b.WriteString(s.Type)
	b.WriteByte(0xff)
	b.WriteString(s.ResourceType)
	for _, labels := range []map[string]string{s.MetricLabels, s.ResourceLabels, s.MetadataLabels} {
		b.WriteByte(0xfe)
		for _, k := range model.SortedKeys(labels) {
			b.WriteByte(0xff)
			b.WriteString(k)
			b.WriteByte(0xff)
			b.WriteString(labels[k])
		}
	}
	return b.String()
}

// seriesOf is the series a read returned, as the answer keeps it, and
// false for one it leaves out: of a STRING or MONEY value, or without a
// point.
func seriesOf(ts *timeSeries, d *descriptor, metadata []string) (*series, bool) {
	if ts.Newest.point == nil {
		return nil, false
	}
	kind, valueType := ts.MetricKind, ts.ValueType
	if kind == "" {
		kind = d.MetricKind
	}
	if valueType == "" {
		valueType = d.ValueType
	}
	unit := ts.Unit
	if unit == "" {
		unit = d.Unit
	}
	s := &series{
		Type: ts.Metric.Type, Kind: kind, ValueType: valueType, Unit: unit, ResourceType: ts.Resource.Type,
		ProjectID:    ts.Resource.Labels["project_id"],
		MetricLabels: nonNil(ts.Metric.Labels), ResourceLabels: nonNil(ts.Resource.Labels), MetadataLabels: map[string]string{},
		help: d.Description,
	}
	if s.Type == "" {
		s.Type = d.Type
	}
	for _, label := range metadata {
		group, key, _ := strings.Cut(label, ".")
		switch group {
		case "system":
			if v, ok := ts.Metadata.SystemLabels[key]; ok {
				s.MetadataLabels["system_"+key] = metadataText(v)
			}
		case "user":
			if v, ok := ts.Metadata.UserLabels[key]; ok {
				s.MetadataLabels["user_"+key] = v
			}
		}
	}
	end, value, h, ok := ts.Newest.read()
	if !ok {
		return nil, false
	}
	s.EndTime, s.Value, s.Distribution = end, number(value), h
	s.key = seriesKey(s)
	return s, true
}

// read is a point's end and value, a distribution's being its count and
// its histogram, and false for a point of a STRING or MONEY value, or one
// whose end or value cannot be read.
func (p *point) read() (end time.Time, value float64, h *histogram, ok bool) {
	end, err := time.Parse(time.RFC3339Nano, p.Interval.EndTime)
	if err != nil {
		return end, 0, nil, false
	}
	v := p.Value
	switch {
	case v.DoubleValue != nil:
		return end, float64(*v.DoubleValue), nil, true
	case v.Int64Value != nil:
		n, err := strconv.ParseInt(*v.Int64Value, 10, 64)
		return end, float64(n), nil, err == nil
	case v.BoolValue != nil:
		if *v.BoolValue {
			return end, 1, nil, true
		}
		return end, 0, nil, true
	case v.DistributionValue != nil:
		h, ok := histogramOf(v.DistributionValue)
		if !ok {
			return end, 0, nil, false
		}
		return end, h.Count, h, true
	}
	return end, 0, nil, false // STRING, MONEY
}

// metadataText is a system label's value as text: a string as it is, a
// list of strings joined by commas, anything else as JSON.
func metadataText(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			parts = append(parts, metadataText(item))
		}
		return strings.Join(parts, ",")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// histogramOf is a distribution's buckets as Prometheus counts them.
func histogramOf(d *distribution) (*histogram, bool) {
	count, err := strconv.ParseFloat(orZero(d.Count), 64)
	if err != nil {
		return nil, false
	}
	bounds, ok := boundsOf(d)
	if !ok {
		return nil, false
	}
	h := &histogram{Count: count, Sum: number(count * float64(d.Mean))}
	if len(d.BucketCounts) == 0 && count > 0 {
		// A distribution may come without its histogram: its count and mean
		// alone. Buckets of 0 would put every value past the last bound.
		bounds = nil
	}
	// bucketCounts[0] is the underflow bucket, below the first bound, and
	// the last the overflow; a list shorter than the buckets leaves the
	// rest at 0.
	var running float64
	for i := 0; i <= len(bounds); i++ {
		if i < len(d.BucketCounts) {
			n, err := strconv.ParseFloat(orZero(d.BucketCounts[i]), 64)
			if err != nil {
				return nil, false
			}
			running += n
		}
		le := math.Inf(1)
		if i < len(bounds) {
			le = bounds[i]
		}
		h.Buckets = append(h.Buckets, bucket{LE: le, Count: running})
	}
	h.Buckets[len(h.Buckets)-1].Count = count
	return h, true
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

// maxFiniteBuckets bounds the buckets taken from their number alone, which an
// answer states in a few bytes. Cloud Monitoring's own limit is 200.
const maxFiniteBuckets = 10000

// boundsOf is the upper bounds of a distribution's finite buckets: the
// underflow bucket's, then each finite bucket's. It is false for a number of
// buckets that no distribution has (maxFiniteBuckets).
func boundsOf(d *distribution) ([]float64, bool) {
	o := d.BucketOptions
	switch {
	case o.LinearBuckets != nil:
		b := o.LinearBuckets
		if b.NumFiniteBuckets < 0 || b.NumFiniteBuckets > maxFiniteBuckets {
			return nil, false
		}
		out := make([]float64, 0, b.NumFiniteBuckets+1)
		for i := 0; i <= b.NumFiniteBuckets; i++ {
			out = append(out, b.Offset+b.Width*float64(i))
		}
		return out, true
	case o.ExponentialBuckets != nil:
		b := o.ExponentialBuckets
		if b.NumFiniteBuckets < 0 || b.NumFiniteBuckets > maxFiniteBuckets {
			return nil, false
		}
		out := make([]float64, 0, b.NumFiniteBuckets+1)
		for i := 0; i <= b.NumFiniteBuckets; i++ {
			out = append(out, b.Scale*math.Pow(b.GrowthFactor, float64(i)))
		}
		return out, true
	case o.ExplicitBuckets != nil:
		return slices.Clone(o.ExplicitBuckets.Bounds), true
	}
	return nil, true
}
