package gcpmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A collector with promql in place of metrics asks PromQL instant queries
// of the target project, through Cloud Monitoring's Prometheus API
// (projects.location.prometheus.api.v1.query), each a call billed as a read
// of the series it returns. A query reads every project the project's
// metrics scope monitors: what it reads, and how its series are named and
// combined, is the query's, so a scoping project is read with one call per
// query, whatever the metric types and projects behind it.
//
//	request:
//	  type: gcpmonitoring
//	  promql:
//	    - query: sum by (project_id, zone) (compute_googleapis_com:instance_cpu_utilization)
//	      name: gcp_instance_cpu_utilization
//
// The answer is the queries' series, each a name, its labels and its value:
// a JSON document (document), or Prometheus text (prometheus).

var (
	// promNamePattern is a metric name a promql entry may give its series.
	promNamePattern = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	// promNameSchema is what the schema takes of an entry's name: a metric
	// name, or "", the name left out.
	promNameSchema = `^$|` + promNamePattern.String()
	// promLabelPattern is a label name the text answer can carry.
	promLabelPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// validatePromQL checks a promql collector's request and fills in its
// defaults. The keys of a read of metric types are refused beside it, as
// a query says itself what they would.
func validatePromQL(c *model.Collector, at string, r GCPMonitoringConfig) error {
	for key, written := range map[string]bool{
		"metrics":         len(r.Metrics) > 0,
		"scope":           r.Scope != "",
		"active_only":     r.ActiveOnly != nil,
		"metadata_labels": len(r.MetadataLabels) > 0,
		"lookback":        r.Lookback != "",
		"ingest_delay":    r.IngestDelay != "",
		"descriptor_ttl":  r.DescriptorTTL != 0,
		"page_size":       r.PageSize != 0,
		"timestamps":      r.Timestamps,
	} {
		if written {
			return fmt.Errorf("%s.%s is for a read of metric types, but the collector asks PromQL queries in promql, which say themselves what they read; leave %s out, or write metrics in place of promql", at, key, key)
		}
	}
	if r.Concurrency == 0 {
		r.Concurrency = defaultConcurrency
	}
	switch {
	case len(r.PromQL) > maxQueries:
		return fmt.Errorf("%s.promql has %d entries, more than %d", at, len(r.PromQL), maxQueries)
	case !slices.Contains(promqlFormats, c.Request.Format):
		return fmt.Errorf("%s.format is %q; want document or prometheus, the series under their own names, for promql", at, c.Request.Format)
	case c.Request.Format == formatPrometheus && c.Decoder.Type != "" && c.Decoder.Type != "auto" && c.Decoder.Type != "prometheus":
		return fmt.Errorf("collector %q decodes with %s, but request.format prometheus answers Prometheus text; leave decoder.type out, or set prometheus", c.Name, c.Decoder.Type)
	case r.Concurrency < 1 || r.Concurrency > maxConcurrency:
		return fmt.Errorf("%s.concurrency is %d; want 1 to %d", at, r.Concurrency, maxConcurrency)
	}
	if err := checkUserProject(at, r.UserProject); err != nil {
		return err
	}
	for i, q := range r.PromQL {
		if err := checkQuery(fmt.Sprintf("%s.promql[%d]", at, i), q); err != nil {
			return err
		}
	}
	c.Request.Own = r
	return fetch.HTTP.ValidateRequest(c)
}

// checkQuery checks an entry of request.promql, where at names it.
func checkQuery(at string, q PromQL) error {
	switch {
	case strings.TrimSpace(q.Query) == "":
		return fmt.Errorf("%s.query is required: a PromQL query, such as sum by (zone) (compute_googleapis_com:instance_cpu_utilization)", at)
	case strings.ContainsFunc(q.Query, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\t' }):
		return fmt.Errorf("%s.query has a control character", at)
	case q.Name != "" && !promNamePattern.MatchString(q.Name):
		return fmt.Errorf("%s.name %q is no metric name: letters, digits, _ and :, not first a digit", at, q.Name)
	}
	return nil
}

// promDocument is what a promql scrape found, as the transforms read it.
type promDocument struct {
	// Target is the project the queries ran on.
	Target  string       `json:"target"`
	Series  []promSeries `json:"series"`
	Queries []queryRead  `json:"queries"`
	Errors  []string     `json:"errors"`
	Calls   int64        `json:"calls"`
	// SeriesReturned are the series the queries answered, as billed.
	SeriesReturned  int64   `json:"series_returned"`
	Duplicates      int64   `json:"duplicates"`
	Dropped         int64   `json:"dropped"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// promSeries is a series a query answered: its name, its labels, its value
// and when the query evaluated it.
type promSeries struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Value  number            `json:"value"`
	Time   time.Time         `json:"time"`
	// Query is the index of the entry that answered it.
	Query int    `json:"query"`
	key   string // promSeriesKey
}

// queryRead is how one query went.
type queryRead struct {
	Query string `json:"query"`
	Name  string `json:"name,omitempty"`
	// ResultType is the Prometheus API's: vector or scalar.
	ResultType string   `json:"result_type"`
	Series     int      `json:"series"`
	Seconds    float64  `json:"seconds"`
	Warnings   []string `json:"warnings,omitempty"`
	Error      string   `json:"error,omitempty"`
	// dropped are the series of its answer left out (promSeriesOf).
	dropped int
}

// promAnswer is the Prometheus API's answer to an instant query.
type promAnswer struct {
	Status string `json:"status"`
	Data   struct {
		ResultType string          `json:"resultType"`
		Result     json.RawMessage `json:"result"`
	} `json:"data"`
	Warnings []string `json:"warnings"`
}

// promSample is a sample of an instant vector: its labels, and its time
// and value, [<unix seconds>, "<value>"].
type promSample struct {
	Metric map[string]string `json:"metric"`
	Value  []any             `json:"value"`
}

// promqlPath is the path of an instant query of project.
func promqlPath(project string) string {
	return "v1/" + project + "/location/global/prometheus/api/v1/query"
}

// fetchPromQL performs one scrape of a promql collector: each query, a few
// at once, and the answer of the series they returned.
func fetchPromQL(ctx context.Context, target, name, shown string, part shard, c *model.Collector, overrides fetch.RequestOverrides, r GCPMonitoringConfig) (*fetch.HTTPResponse, error) {
	start := time.Now()
	queries, user, err := renderPromQL(r, overrides.Params)
	if err != nil {
		return nil, err
	}
	tokens, err := fetch.SharedGCPTokens(r.CredentialsFile, fetch.GCPMonitoringReadScope)
	if err != nil {
		return nil, err
	}
	k := &caller{c: c, overrides: overrides, endpoint: r.APIURL, tokens: tokens, user: strings.TrimPrefix(user, "projects/"), charged: name, account: accountOf(c.Name)}
	if k.user != "" {
		k.charged = "projects/" + k.user
	}
	// A shard asks every count-th query, each under its own place in promql.
	var asked []askedQuery
	var labels []string
	for i, q := range queries {
		if part.hasQuery(i) {
			asked = append(asked, askedQuery{q, i})
			labels = append(labels, queryLabel(i, q))
		}
	}
	if overrides.ReadOnly != "" {
		if asked, labels, err = onlyQuery(overrides.ReadOnly, name, part, queries); err != nil {
			return nil, fmt.Errorf("%s: %w", shown, err)
		}
	}
	key := targetKey{c.Name, shown, strings.Join(labels, ", ")}
	record := func(doc *document) {
		if overrides.ReadOnly == "" {
			recordTarget(key, doc, k.charged, staticOf(c, target, overrides))
		}
	}
	doc := &promDocument{Target: shown, Series: []promSeries{}, Queries: make([]queryRead, len(asked)), Errors: []string{}}
	kept, err := askAll(ctx, k, name, asked, labels, r.Concurrency, doc)
	doc.Calls = k.calls.Load()
	if err != nil {
		doc.Errors = []string{err.Error()}
		record(doc.asDocument(labels))
		return nil, err
	}
	doc.Series = kept
	for _, q := range doc.Queries {
		doc.SeriesReturned += int64(q.Series)
	}
	k.account.duplicates.Add(doc.Duplicates)
	k.account.dropped.Add(doc.Dropped)
	doc.DurationSeconds = time.Since(start).Seconds()
	read := doc.asDocument(labels)
	record(read)
	partial := ""
	if read.typesRead() < len(read.Types) {
		partial = partialText(read)
	}
	if c.Request.Format == formatPrometheus {
		return textAnswer(promExposition(doc.Series), target, c, start, partial), nil
	}
	return jsonAnswer(doc, target, c, start, partial)
}

// queryLabel is how the status page names a query: its name, or its
// place in promql.
func queryLabel(i int, q PromQL) string {
	if q.Name != "" {
		return q.Name
	}
	return fmt.Sprintf("promql[%d]", i)
}

// asDocument is the scrape as the status page keeps a read of metric
// types: each query a type read.
func (doc *promDocument) asDocument(labels []string) *document {
	d := &document{Target: doc.Target, Errors: doc.Errors, Calls: doc.Calls, SeriesReturned: doc.SeriesReturned, Duplicates: doc.Duplicates, Dropped: doc.Dropped}
	for i, q := range doc.Queries {
		d.Types = append(d.Types, typeRead{Type: labels[i], Series: q.Series, Seconds: q.Seconds, Error: q.Error})
	}
	return d
}

// askedQuery is a query a scrape asks, and its place in promql.
type askedQuery struct {
	PromQL
	index int
}

// askAll asks each query, which labels name, concurrency of them at once,
// and returns the series they answered, those of the first query first,
// each series once. A query that fails is an error of the document, and the
// scrape fails when every query does; a 429 or the end of the time for
// reading stops the queries still to come, as readAll's reads.
func askAll(ctx context.Context, k *caller, name string, queries []askedQuery, labels []string, concurrency int, doc *promDocument) ([]promSeries, error) {
	reading, done := readingTime(ctx)
	defer done()
	answered := make([][]promSeries, len(queries))
	failures, at := eachAtOnce(reading, len(queries), concurrency, func(ctx context.Context, i int) error {
		began := time.Now()
		series, read, err := k.ask(ctx, name, queries[i].index, queries[i].PromQL)
		read.Seconds = time.Since(began).Seconds()
		answered[i], doc.Queries[i] = series, read
		return err
	})
	for i, err := range failures {
		if err != nil {
			doc.Queries[i].Query, doc.Queries[i].Name, doc.Queries[i].Error = queries[i].Query, queries[i].Name, err.Error()
			k.account.unread.Add(1)
		}
	}
	what := func(i int) string { return "asking " + labels[i] }
	if err := failedWhole(ctx, failures, at, what, "query"); err != nil {
		return nil, fmt.Errorf("%s: %w", doc.Target, err)
	}
	doc.Errors = append(doc.Errors, failureTexts(failures, what, func(i int) []string {
		var out []string
		for _, w := range doc.Queries[i].Warnings {
			out = append(out, fmt.Sprintf("%s, Cloud Monitoring warns: %s", what(i), w))
		}
		return out
	})...)
	seen := map[string]bool{}
	var kept []promSeries
	for _, series := range answered {
		for _, s := range series {
			if seen[s.key] {
				doc.Duplicates++
				continue
			}
			seen[s.key] = true
			kept = append(kept, s)
		}
	}
	for _, q := range doc.Queries {
		doc.Dropped += int64(q.dropped)
	}
	if kept == nil {
		kept = []promSeries{}
	}
	return kept, nil
}

// ask asks one query, the index-th, of project name, and returns its
// series. The query's timeout is what is left of the scrape's, so Cloud
// Monitoring gives up when the scrape would.
func (k *caller) ask(ctx context.Context, name string, index int, q PromQL) ([]promSeries, queryRead, error) {
	read := queryRead{Query: q.Query, Name: q.Name}
	query := url.Values{"query": {q.Query}}
	if deadline, ok := ctx.Deadline(); ok {
		if left := time.Until(deadline); left > 0 {
			query.Set("timeout", strconv.FormatFloat(left.Seconds(), 'f', 3, 64))
		}
	}
	var answer promAnswer
	if err := k.get(ctx, promqlPath(name), query, &answer); err != nil {
		return nil, read, err
	}
	read.ResultType, read.Warnings = answer.Data.ResultType, answer.Warnings
	var samples []promSample
	switch answer.Data.ResultType {
	case "vector":
		if err := json.Unmarshal(answer.Data.Result, &samples); err != nil {
			return nil, read, fmt.Errorf("the answer is no instant vector: %w", err)
		}
	case "scalar":
		var value []any
		if err := json.Unmarshal(answer.Data.Result, &value); err != nil {
			return nil, read, fmt.Errorf("the answer is no scalar: %w", err)
		}
		samples = []promSample{{Value: value}}
	default:
		return nil, read, fmt.Errorf("the query answers a %s; a query must answer an instant vector or a scalar, as a range selector such as [5m] inside a function does", orNone(answer.Data.ResultType))
	}
	read.Series = len(samples)
	k.account.returned(k.charged, int64(len(samples)))
	var out []promSeries
	for _, sample := range samples {
		if q.Name == "" && sample.Metric["__name__"] == "" {
			return nil, read, errNoName
		}
		s, ok := promSeriesOf(sample, q, index)
		if !ok {
			read.dropped++
			continue
		}
		out = append(out, *s)
	}
	return out, read, nil
}

func orNone(resultType string) string {
	if resultType == "" {
		return "result of no type"
	}
	return resultType
}

// errNoName fails a query whose entry gives no name for a series that
// has none.
var errNoName = errors.New("the query answers a series without a name, as an aggregation, a function or a scalar leaves one; give the entry a name")

// promSeriesOf is a sample as the answer keeps it, under the entry's name
// or its own, and false for one the answer cannot carry: a name or a label
// name the text cannot write, or a value or time that cannot be read.
func promSeriesOf(sample promSample, q PromQL, index int) (*promSeries, bool) {
	name := q.Name
	if name == "" {
		name = sample.Metric["__name__"]
	}
	if !promNamePattern.MatchString(name) || len(sample.Value) != 2 {
		return nil, false
	}
	stamp, ok := sample.Value[0].(float64)
	text, isText := sample.Value[1].(string)
	if !ok || !isText {
		return nil, false
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, false
	}
	s := &promSeries{Name: name, Labels: map[string]string{}, Value: number(value), Query: index}
	// Prometheus evaluates at whole milliseconds, which a float of seconds
	// holds only nearly: .123 is .12299990654.
	s.Time = time.UnixMilli(int64(math.Round(stamp * 1000))).UTC()
	for label, v := range sample.Metric {
		if strings.HasPrefix(label, "__") {
			continue
		}
		if !promLabelPattern.MatchString(label) {
			return nil, false
		}
		s.Labels[label] = v
	}
	s.key = promSeriesKey(s)
	return s, true
}

// promSeriesKey is a series' identity: its name and every label, each
// name and value apart, joined by a byte no UTF-8 text holds.
func promSeriesKey(s *promSeries) string {
	var b strings.Builder
	b.WriteString(s.Name)
	for _, k := range model.SortedKeys(s.Labels) {
		b.WriteByte(0xff)
		b.WriteString(k)
		b.WriteByte(0xff)
		b.WriteString(s.Labels[k])
	}
	return b.String()
}

// renderPromQL fills the placeholders of the queries and user_project.
func renderPromQL(r GCPMonitoringConfig, params map[string]string) ([]PromQL, string, error) {
	f := &filler{params: params}
	queries := make([]PromQL, len(r.PromQL))
	for i, q := range r.PromQL {
		q.Query = f.fill(fmt.Sprintf("request.promql[%d].query", i), q.Query)
		queries[i] = q
	}
	user, err := f.user(r)
	if err != nil {
		return nil, "", err
	}
	return queries, user, nil
}

// promExposition writes the series as Prometheus text, each name's series
// together, in the order the names first come, untyped: PromQL's answer
// says no series' type.
func promExposition(all []promSeries) []byte {
	var names []string
	byName := map[string][]promSeries{}
	for _, s := range all {
		if byName[s.Name] == nil {
			names = append(names, s.Name)
		}
		byName[s.Name] = append(byName[s.Name], s)
	}
	var b fetch.PromText
	for _, name := range names {
		for _, s := range byName[name] {
			labels := make([]fetch.Label, 0, len(s.Labels))
			for _, k := range model.SortedKeys(s.Labels) {
				labels = append(labels, fetch.Label{Name: k, Value: s.Labels[k]})
			}
			b.Sample(name, labels, float64(s.Value), 0)
		}
	}
	return b.Bytes()
}
