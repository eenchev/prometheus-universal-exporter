package gcpmonitoring

import (
	"fmt"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

const (
	cpuType  = "compute.googleapis.com/instance/cpu/utilization"
	diskType = "compute.googleapis.com/instance/disk/read_ops_count"
)

// Of the shards of a target, the one that reads a type says so, and it is
// the one whose scrape reads it.
func TestReadsNamesTheShardThatReadsAType(t *testing.T) {
	freshState(t)
	c := gcpCollector(t, computeAPI(t), nil)
	for _, metricType := range []string{cpuType, diskType} {
		var readers []string
		for i := range 5 {
			target := fmt.Sprintf("prod-a/shards/%dof5", i+1)
			answer := fetch.TargetReads(c, target, nil, metricType, "")
			read := false
			for _, r := range scrapeDoc(t, c, target, nil).Types {
				read = read || r.Type == metricType
			}
			if answer.Reads != read || answer.Err != "" {
				t.Errorf("%s of %s: said %+v, and the scrape read it: %v", metricType, target, answer, read)
			}
			if answer.Reads {
				readers = append(readers, target)
			}
		}
		if len(readers) != 1 {
			t.Errorf("%s is read by %v, want one shard", metricType, readers)
		}
	}
}

// What the configuration says of an item is said of entries, parameters,
// projects and queries alike.
func TestReads(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	metrics := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Scope = scopeScope
		r.Metrics = []Metric{{Type: cpuType}, {Prefix: "{{param_prefix:compute.googleapis.com/instance/disk/}}", ShardBy: shardByProject}}
	})
	queries := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics, r.PromQL = nil, []PromQL{{Query: "vector(1)", Name: "one"}, {Query: "vector(2)", Name: "two"}}
	})
	shardOf := func(project string) string {
		for i := range 4 {
			if (fetch.Shard{Index: i, Count: 4}).Has(project) {
				return fmt.Sprintf("prod-a/shards/%dof4", i+1)
			}
		}
		return ""
	}
	for name, test := range map[string]struct {
		c                  *model.Collector
		target, item, part string
		params             map[string]string
		reads              bool
		by, note, err      string
	}{
		"a type":                      {c: metrics, target: "prod-a", item: cpuType, reads: true, by: "metrics[0], type " + cpuType},
		"a prefix":                    {c: metrics, target: "prod-a", item: diskType, reads: true, by: "metrics[1], prefix compute.googleapis.com/instance/disk/", note: "only while the prefix's listing has it, which with active_only"},
		"a prefix a parameter fills":  {c: metrics, target: "prod-a", item: diskType, params: map[string]string{"param_prefix": "pubsub.googleapis.com/"}},
		"a type no entry has":         {c: metrics, target: "prod-a", item: "pubsub.googleapis.com/topic/a"},
		"every shard, by project":     {c: metrics, target: "prod-a/shards/2of4", item: diskType, reads: true, note: "a part of the monitored projects"},
		"the project's shard":         {c: metrics, target: shardOf("123"), item: diskType, part: "123", reads: true, note: "only while"},
		"a project's ID":              {c: metrics, target: "prod-a/shards/2of4", item: diskType, part: "prod-b", reads: true, note: "by number, not by ID"},
		"a series' name":              {c: metrics, target: "prod-a", item: "stackdriver_gce_instance_compute_googleapis_com_x"},
		"no metric type":              {c: metrics, target: "prod-a", item: "cpu"},
		"no target":                   {c: metrics, target: "folders/x", item: cpuType, err: "the target"},
		"a query":                     {c: queries, target: "prod-a", item: "two", reads: true, by: "promql[1], two"},
		"a query's shard":             {c: queries, target: "prod-a/shards/2of2", item: "promql[1]", reads: true, by: "promql[1], two"},
		"a query's text":              {c: queries, target: "prod-a/shards/1of2", item: " vector(1) ", reads: true, by: "promql[0], one"},
		"another shard's query":       {c: queries, target: "prod-a/shards/1of2", item: "two"},
		"a query the collector lacks": {c: queries, target: "prod-a", item: "three"},
	} {
		got := fetch.TargetReads(test.c, test.target, test.params, test.item, test.part)
		if got.Reads != test.reads || !strings.Contains(got.By, test.by) || !strings.Contains(got.Note, test.note) || test.note == "" && got.Note != "" || (got.Err == "") != (test.err == "") || !strings.Contains(got.Err, test.err) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	for i := range 4 {
		target := fmt.Sprintf("prod-a/shards/%dof4", i+1)
		if got := fetch.TargetReads(metrics, target, nil, diskType, "123").Reads; got != (target == shardOf("123")) {
			t.Errorf("%s reads project 123: %v", target, got)
		}
	}
}

// The series of an answer in stackdriver_exporter's names, or of a query's,
// are told of the shard that read them by their name alone, where it can be.
func TestReadsNamed(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	of := func(format string, edit func(*GCPMonitoringConfig)) *model.Collector {
		return gcpCollector(t, api, func(c *model.Collector, r *GCPMonitoringConfig) {
			c.Request.Format = format
			edit(r)
		})
	}
	types := of(formatStackdriver, func(r *GCPMonitoringConfig) { r.Metrics = []Metric{{Type: cpuType}, {Type: diskType}} })
	prefix := of(formatStackdriver, func(r *GCPMonitoringConfig) { r.Metrics = []Metric{{Prefix: "compute.googleapis.com/instance/"}} })
	document := of(formatDocument, func(r *GCPMonitoringConfig) { r.Metrics = []Metric{{Type: cpuType}} })
	queries := of(formatPrometheus, func(r *GCPMonitoringConfig) {
		r.Metrics, r.PromQL = nil, []PromQL{{Query: `sum by (zone) (cpu_use{zone="a"})`}, {Query: "disk_use"}}
	})
	name := func(metricType string) string {
		return familyName(&series{ResourceType: "gce_instance", Type: metricType})
	}

	for _, metricType := range []string{cpuType, diskType} {
		for i := range 3 {
			target := fmt.Sprintf("prod-a/shards/%dof3", i+1)
			want := fetch.TargetReads(types, target, nil, metricType, "")
			for _, suffix := range []string{"", "_bucket"} {
				if got, ok := fetch.TargetReadsNamed(types, target, nil, name(metricType)+suffix, ""); !ok || got != want {
					t.Errorf("%s%s of %s: %+v, %v; want %+v", name(metricType), suffix, target, got, ok, want)
				}
			}
		}
	}
	for what, test := range map[string]struct {
		c             *model.Collector
		target, named string
		known, reads  bool
		unsure        bool
		by, err       string
	}{
		"a type not read":        {c: types, target: "prod-a", named: name("pubsub.googleapis.com/topic/a"), known: true},
		"another's name":         {c: types, target: "prod-a", named: "node_load1", known: true},
		"under a prefix":         {c: prefix, target: "prod-a", named: name(cpuType), known: true, reads: true, by: "metrics[0], prefix"},
		"under a prefix, shards": {c: prefix, target: "prod-a/shards/1of2", named: name(cpuType), known: true, reads: true, unsure: true, by: "metrics[0], prefix"},
		"not under the prefix":   {c: prefix, target: "prod-a", named: name("pubsub.googleapis.com/topic/a"), known: true},
		"a document":             {c: document, target: "prod-a", named: name(cpuType)},
		"no target":              {c: types, target: "folders/x", named: name(cpuType), known: true, err: "the target"},
		"a query's":              {c: queries, target: "prod-a/shards/1of2", named: "cpu_use", known: true, reads: true, by: "promql[0]"},
		"another shard's query":  {c: queries, target: "prod-a/shards/1of2", named: "disk_use", known: true},
		"in no query":            {c: queries, target: "prod-a", named: "cpu"},
	} {
		got, ok := fetch.TargetReadsNamed(test.c, test.target, nil, test.named, "")
		if ok != test.known || got.Reads != test.reads || got.Unsure != test.unsure || !strings.HasPrefix(got.By, test.by) || (got.Err == "") != (test.err == "") || !strings.Contains(got.Err, test.err) {
			t.Errorf("%s: %+v, %v", what, got, ok)
		}
	}
}

// A run of one type reads and lists that type alone, and leaves the target's
// row of the status page as its scrape left it.
func TestARunOfOneTypeReadsItAlone(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Prefix: "compute.googleapis.com/instance/cpu/"}, {Prefix: "compute.googleapis.com/instance/disk/"}}
	})
	run := func(target, only string) (*fetch.HTTPResponse, error) {
		return fetch.FetchCollector(t.Context(), target, c, fetch.RequestOverrides{ReadOnly: only}, nil)
	}
	before := collectorCount("gcp", "http_exporter_gcpmonitoring_calls_total")
	resp, err := run("prod-a", cpuType)
	if err != nil {
		t.Fatal(err)
	}
	if body := string(resp.Body); !strings.Contains(body, `"type":"`+cpuType) || strings.Contains(body, diskType) {
		t.Errorf("the run read %s", body)
	}
	if calls := collectorCount("gcp", "http_exporter_gcpmonitoring_calls_total") - before; calls != 2 {
		t.Errorf("the run made %v calls, want a listing and a read", calls)
	}
	if rows := targetsTable(map[string]bool{"gcp": true}, now).Rows; len(rows) != 0 {
		t.Errorf("the run is shown as the target's last scrape: %+v", rows)
	}
	other := "prod-a/shards/1of2"
	if (fetch.Shard{Index: 0, Count: 2}).Has(cpuType) {
		other = "prod-a/shards/2of2"
	}
	for name, test := range map[string]struct{ target, only, want string }{
		"another shard's":       {other, cpuType, "is another shard's: run " + shardWith(fetch.Shard{Count: 2}, "projects/prod-a", cpuType)},
		"no entry's":            {"prod-a", "pubsub.googleapis.com/topic/a", "no entry of request.metrics reads"},
		"one the listing lacks": {"prod-a", "compute.googleapis.com/instance/cpu/typo", "is not among the types"},
		"no type":               {"prod-a", "cpu", "is no metric type"},
	} {
		if _, err := run(test.target, test.only); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}

// A run of a type that an entry reads by project is each shard's, though a
// later entry that has it too is another shard's.
func TestARunOfOneTypeKeepsTheEntryByProject(t *testing.T) {
	entries := []Metric{{Prefix: "compute.googleapis.com/instance/cpu/", ShardBy: shardByProject}, {Type: cpuType}}
	for i := range 2 {
		own, err := onlyEntries(cpuType, "projects/prod-a", fetch.Shard{Index: i, Count: 2}, entries)
		if err != nil || len(own) == 0 || own[0].ShardBy != shardByProject {
			t.Errorf("shard %d reads %+v, %v", i+1, own, err)
		}
	}
}

// A run of one query asks it alone.
func TestARunOfOneQueryAsksItAlone(t *testing.T) {
	freshState(t)
	c := promCollector(t, promAPI(t), nil, PromQL{Query: cpuQuery, Name: "cpu"}, PromQL{Query: upQuery})
	run := func(target, only string) (string, error) {
		resp, err := fetch.FetchCollector(t.Context(), target, c, fetch.RequestOverrides{ReadOnly: only}, nil)
		if err != nil {
			return "", err
		}
		return string(resp.Body), nil
	}
	if body, err := run("scope-eu/shards/2of2", "promql[1]"); err != nil || !strings.Contains(body, `"calls":1`) || strings.Contains(body, "zone") {
		t.Errorf("the run asked %s, %v", body, err)
	}
	for name, test := range map[string]struct{ target, only, want string }{
		"another shard's": {"scope-eu/shards/2of2", "cpu", "is another shard's: run projects/scope-eu/shards/1of2"},
		"none":            {"scope-eu", "three", "no entry of request.promql is named three"},
	} {
		if _, err := run(test.target, test.only); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	if rows := targetsTable(map[string]bool{"gcp": true}, now).Rows; len(rows) != 0 {
		t.Errorf("a run is shown as the target's last scrape: %+v", rows)
	}
}
