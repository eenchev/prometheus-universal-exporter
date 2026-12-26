package gcpmonitoring

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A scrape reads many metric types, or queries, and when one series is
// missing the question is of one of them: which target reads it, and how its
// read alone goes. Both are answered here: Reads, from the configuration
// alone, for the Target Allocator, whose shards each read some of the types;
// and a debug run of one type (fetch.RequestOverrides.ReadOnly), billed for
// that one instead of the whole scope.

// readItem is what a collector's scrape reads several of.
func readItem(c *model.Collector) (label, hint string) {
	if len(gcpRequest(c).PromQL) > 0 {
		return "Query", "a query's name, or promql[0]"
	}
	return "Metric type", "compute.googleapis.com/instance/cpu/utilization"
}

// readPart is what splits a type over the shards: the monitored projects of
// an entry with shard_by project.
func readPart(c *model.Collector) (label, hint string) {
	for _, m := range gcpRequest(c).Metrics {
		if m.ShardBy == shardByProject {
			return "Project number", "123456789012"
		}
	}
	return "", ""
}

// errNoMetricType says what is wrong with a metric type asked for, nil for
// one that may be a type.
func errNoMetricType(item string) error {
	switch {
	case strings.HasPrefix(item, "stackdriver_"):
		return fmt.Errorf("%q is a series' name in stackdriver_exporter's form; give the metric type as Cloud Monitoring writes it, such as compute.googleapis.com/instance/cpu/utilization", item)
	case !isMetricType(item) || !strings.Contains(item, "/") || strings.HasSuffix(item, "/"):
		return fmt.Errorf("%q is no metric type, such as compute.googleapis.com/instance/cpu/utilization", item)
	}
	return nil
}

// reads says the metric type may be one of the entry's: its type, or one
// under its prefix, which only the prefix's listing settles.
func (m Metric) reads(metricType string) bool {
	return m.Type == metricType || m.Prefix != "" && strings.HasPrefix(metricType, m.Prefix)
}

// text names the entry, the i-th of request.metrics.
func (m Metric) text(i int) string {
	if m.Type != "" {
		return fmt.Sprintf("metrics[%d], type %s", i, m.Type)
	}
	return fmt.Sprintf("metrics[%d], prefix %s", i, m.Prefix)
}

// reads is the type's RequestType.Reads: whether a scrape of target reads a
// metric type, or a query by its name, its place or its text, by the entries
// and the shard alone. part is a monitored project's number.
func reads(c *model.Collector, target string, params map[string]string, item, part string) fetch.ReadAnswer {
	failed := func(err error) fetch.ReadAnswer { return fetch.ReadAnswer{Err: err.Error()} }
	name, s, err := parseTarget(target)
	if err != nil {
		return failed(fmt.Errorf("the target %w", err))
	}
	r := gcpRequest(c)
	if len(r.PromQL) > 0 {
		queries, _, err := renderPromQL(r, params)
		if err != nil {
			return failed(err)
		}
		for _, q := range queriesOf(item, queries) {
			if s.hasQuery(q.index) {
				return fetch.ReadAnswer{Reads: true, By: queryText(q)}
			}
		}
		return fetch.ReadAnswer{}
	}
	if errNoMetricType(item) != nil {
		return fetch.ReadAnswer{} // the name of something else, such as a series
	}
	entries, _, _, err := render(r, params)
	if err != nil {
		return failed(err)
	}
	for i, m := range entries {
		if !m.reads(item) {
			continue
		}
		answer := fetch.ReadAnswer{Reads: true, By: m.text(i)}
		switch {
		case m.ShardBy != shardByProject:
			// Only the first entry with the type reads it, and every shard
			// sees the entries alike, so the type is one shard's.
			answer.Reads = s.has(item)
		case s.whole():
		case part == "":
			answer.Note = "a part of the monitored projects"
		case strings.Trim(part, "0123456789") != "":
			answer.Note = "a part of the monitored projects, which are told apart by number, not by ID"
		default:
			answer.Reads = s.has(part)
		}
		if !answer.Reads {
			return fetch.ReadAnswer{}
		}
		if r.Scope == scopeOwn && part != "" && name != "projects/"+part {
			answer.Note = "the series of " + name + " alone"
		}
		if m.Type == "" {
			listed := "only while the prefix's listing has it"
			if *r.ActiveOnly {
				listed += ", which with active_only needs data in about the last 25 hours"
			}
			answer.Note = strings.TrimPrefix(answer.Note+"; "+listed, "; ")
		}
		return answer
	}
	return fetch.ReadAnswer{}
}

// readsNamed is the type's RequestType.ReadsNamed: whether a scrape of
// target reads what gives series named name, in the names request.format
// gives them. A name of stackdriver_exporter's ends in its metric type,
// normalized (familyName), so an entry by type is told by its end. Of one by
// prefix the name holds the prefix, but not which type under it, as
// normalizing loses that, and so not which shard has it.
func readsNamed(c *model.Collector, target string, params map[string]string, name, part string) (fetch.ReadAnswer, bool) {
	failed := func(err error) (fetch.ReadAnswer, bool) { return fetch.ReadAnswer{Err: err.Error()}, true }
	r := gcpRequest(c)
	if c.Request.Format != formatStackdriver && c.Request.Format != formatPrometheus {
		return fetch.ReadAnswer{}, false
	}
	_, s, err := parseTarget(target)
	if err != nil {
		return failed(fmt.Errorf("the target %w", err))
	}
	if len(r.PromQL) > 0 {
		queries, _, err := renderPromQL(r, params)
		if err != nil {
			return failed(err)
		}
		// A query's series keep the names it selects, or that a function
		// gives them, so a query without the name may still give it.
		word := regexp.MustCompile(`(^|[^a-zA-Z0-9_:])` + regexp.QuoteMeta(name) + `($|[^a-zA-Z0-9_:])`)
		named := false
		for i, q := range queries {
			if !word.MatchString(q.Query) {
				continue
			}
			if named = true; s.hasQuery(i) {
				return fetch.ReadAnswer{Reads: true, By: queryText(askedQuery{q, i})}, true
			}
		}
		return fetch.ReadAnswer{}, named
	}
	family, ours := strings.CutPrefix(name, "stackdriver_")
	if !ours {
		return fetch.ReadAnswer{}, true
	}
	families := []string{family}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if base, cut := strings.CutSuffix(family, suffix); cut {
			families = append(families, base)
		}
	}
	entries, _, _, err := render(r, params)
	if err != nil {
		return failed(err)
	}
	for i, m := range entries {
		for _, family := range families {
			switch {
			case m.Type != "" && strings.HasSuffix(family, "_"+normalize(m.Type)):
				return reads(c, target, params, m.Type, part), true
			case m.Prefix != "" && strings.Contains(family, "_"+normalize(m.Prefix)):
				answer := fetch.ReadAnswer{Reads: true, By: m.text(i), Note: "while the prefix's listing has it"}
				if !s.whole() {
					answer.Unsure = true
					answer.Note = "one of the shards; give the metric type to find which"
				}
				return answer, true
			}
		}
	}
	return fetch.ReadAnswer{}, true
}

// onlyEntries are the entries that may read only, for a run that reads that
// type alone. It fails for a type no entry reads, or that only other shards
// read.
func onlyEntries(only, name string, part shard, entries []Metric) ([]Metric, error) {
	if err := errNoMetricType(only); err != nil {
		return nil, err
	}
	var own []Metric
	for _, m := range entries {
		if !m.reads(only) {
			continue
		}
		if m.ShardBy != shardByProject && !part.has(only) {
			if len(own) > 0 { // an entry above reads this shard's part of it
				continue
			}
			return nil, fmt.Errorf("metric type %s is another shard's: run %s", only, part.of(name, only))
		}
		own = append(own, m)
		if m.Type != "" { // read here, whatever comes after
			break
		}
	}
	if len(own) > 0 {
		return own, nil
	}
	return nil, fmt.Errorf("no entry of request.metrics reads metric type %s", only)
}

// of is the target of the shard, of as many as s, that has key.
func (s shard) of(name, key string) string {
	for i := range s.count {
		if (shard{i, s.count}).has(key) {
			return fmt.Sprintf("%s/shards/%dof%d", name, i+1, s.count)
		}
	}
	return name
}

// notListed is why a run of one type found nothing to read: the listings of
// its prefixes lack it, or no monitored project is the shard's.
func (sc *scrapeRun) notListed(entries []Metric) error {
	var prefixes []string
	for _, m := range entries {
		if m.Prefix != "" && m.ShardBy != shardByProject {
			prefixes = append(prefixes, m.Prefix)
		}
	}
	if len(prefixes) == 0 {
		return fmt.Errorf("%s: metric type %s is not read: its prefix's listing lacks it, or no monitored project is this shard's", sc.shown, sc.only)
	}
	why := ""
	if *sc.r.ActiveOnly {
		why = "; with active_only, on unless set false, a type without data in about the last 25 hours is not listed"
	}
	return fmt.Errorf("%s: metric type %s is not among the types %s lists under %s%s", sc.shown, sc.only, sc.types, strings.Join(prefixes, ", "), why)
}

// queriesOf are the queries item names: by name, by place, as promql[0], or
// by their text.
func queriesOf(item string, queries []PromQL) []askedQuery {
	var out []askedQuery
	for i, q := range queries {
		if item == q.Name || item == fmt.Sprintf("promql[%d]", i) || strings.TrimSpace(item) == strings.TrimSpace(q.Query) {
			out = append(out, askedQuery{q, i})
		}
	}
	return out
}

// queryText names a query of request.promql.
func queryText(q askedQuery) string {
	if q.Name == "" {
		return fmt.Sprintf("promql[%d]", q.index)
	}
	return fmt.Sprintf("promql[%d], %s", q.index, q.Name)
}

// hasQuery says the query at place i of promql is the shard's.
func (s shard) hasQuery(i int) bool { return s.whole() || i%s.count == s.index }

// onlyQuery is the shard's queries that only names, each with its label, for
// a run that asks them alone.
func onlyQuery(only, name string, part shard, queries []PromQL) (asked []askedQuery, labels []string, err error) {
	named := queriesOf(only, queries)
	if len(named) == 0 {
		return nil, nil, errors.New("no entry of request.promql is named " + only + "; give a query's name, or its place, as promql[0]")
	}
	for _, q := range named {
		if part.hasQuery(q.index) {
			asked = append(asked, q)
			labels = append(labels, queryLabel(q.index, q.PromQL))
		}
	}
	if len(asked) == 0 {
		return nil, nil, fmt.Errorf("the query %s is another shard's: run %s/shards/%dof%d", only, name, named[0].index%part.count+1, part.count)
	}
	return asked, labels, nil
}
