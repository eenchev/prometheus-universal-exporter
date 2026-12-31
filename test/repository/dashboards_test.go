package repository

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The Grafana dashboards of dashboards/ are generated (make dashboards,
// internal/exporter/dashboardspec_test.go). These tests read the files as
// Grafana would import them, whatever wrote them: their model, their
// queries, and that every self-metric the docs list has a panel, so a
// family added to the docs without a panel fails as a key added without
// its docs does.

// grafanaDashboard is what the tests read of a dashboard's file.
type grafanaDashboard struct {
	Title      string         `json:"title"`
	UID        string         `json:"uid"`
	Schema     int            `json:"schemaVersion"`
	Editable   bool           `json:"editable"`
	Panels     []grafanaPanel `json:"panels"`
	Templating struct {
		List []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Query any    `json:"query"`
			// AllValue is what All stands for, instead of the values listed.
			AllValue string `json:"allValue"`
			Multi    bool   `json:"multi"`
			All      bool   `json:"includeAll"`
		} `json:"list"`
	} `json:"templating"`
}

type grafanaPanel struct {
	ID         int            `json:"id"`
	Type       string         `json:"type"`
	Title      string         `json:"title"`
	Text       string         `json:"description"`
	Collapsed  bool           `json:"collapsed"`
	Panels     []grafanaPanel `json:"panels"`
	Datasource *struct {
		Type string `json:"type"`
		UID  string `json:"uid"`
	} `json:"datasource"`
	GridPos struct {
		H, W, X, Y int
	} `json:"gridPos"`
	FieldConfig struct {
		Defaults struct {
			NoValue    string `json:"noValue"`
			Thresholds struct {
				Steps []struct{} `json:"steps"`
			} `json:"thresholds"`
		} `json:"defaults"`
	} `json:"fieldConfig"`
	Transformations []struct {
		ID string `json:"id"`
	} `json:"transformations"`
	Targets []struct {
		RefID      string `json:"refId"`
		Expr       string `json:"expr"`
		Datasource struct {
			UID string `json:"uid"`
		} `json:"datasource"`
	} `json:"targets"`
}

// dashboardFiles are the dashboards' files, read.
func dashboardFiles(t *testing.T) map[string]grafanaDashboard {
	t.Helper()
	paths, err := filepath.Glob("dashboards/*.json")
	if err != nil {
		t.Fatal(err)
	}
	types, err := filepath.Glob("dashboards/types/*.json")
	if err != nil {
		t.Fatal(err)
	}
	examples, err := filepath.Glob("dashboards/examples/*.json")
	if err != nil {
		t.Fatal(err)
	}
	paths = append(append(paths, types...), examples...)
	if len(paths) < 3 {
		t.Fatalf("found %d dashboards, want the exporter's, the allocator's and the request types'", len(paths))
	}
	out := map[string]grafanaDashboard{}
	for _, path := range paths {
		var d grafanaDashboard
		if err := json.Unmarshal([]byte(read(t, path)), &d); err != nil {
			t.Fatalf("%s is no JSON: %v", path, err)
		}
		out[path] = d
	}
	return out
}

var (
	// dashboardVariable is a variable a query names, as $name or ${name}.
	dashboardVariable = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?`)
	// dashboardSelector is a metric's selector in a query: its name and
	// its matchers.
	dashboardSelector = regexp.MustCompile(`\b((?:http_exporter|pue_allocator|go|process)_[a-z0-9_]+)(\{[^}]*\})?`)
	// exampleSelector is dashboardSelector for the dashboards of examples,
	// whose series are what the example's collector reads.
	exampleSelector = regexp.MustCompile(`\b(kafka_[a-z0-9_]+)(\{[^}]*\})?`)
	// dashboardFunction is a function a query calls, or an aggregation.
	dashboardFunction = regexp.MustCompile(`\b([a-z_]+)\s*\(`)
)

// promqlFunctions are the functions and aggregations the dashboards' queries
// may use, all of PromQL's that they need.
var promqlFunctions = []string{"rate", "sum", "max", "count", "topk", "histogram_quantile", "time", "by"}

// Each dashboard is one Grafana imports as it is: a uid of its own of at most
// 40 characters, a title, a model of this schema, a Prometheus data source
// variable that every panel and query uses, the job and instance variables
// so it shows one or many instances, and its panels on Grafana's grid of 24
// columns, each with a query, under rows that hold them, collapsed or not.
func TestTheDashboardsAreGrafanasModel(t *testing.T) {
	uids := map[string]string{}
	for path, d := range dashboardFiles(t) {
		if d.UID == "" || len(d.UID) > 40 || d.Title == "" || d.Schema != 39 || !d.Editable {
			t.Errorf("%s: uid %q, title %q, schemaVersion %d, editable %t", path, d.UID, d.Title, d.Schema, d.Editable)
		}
		if other, ok := uids[d.UID]; ok {
			t.Errorf("%s and %s have the uid %s", path, other, d.UID)
		}
		uids[d.UID] = path
		vars := map[string]bool{"__rate_interval": true}
		for i, v := range d.Templating.List {
			vars[v.Name] = true
			switch {
			case i == 0 && (v.Name != "datasource" || v.Type != "datasource" || v.Query != "prometheus"):
				t.Errorf("%s: the first variable is %s, want the Prometheus data source", path, v.Name)
			case i > 0 && (v.Type != "query" || !v.Multi || !v.All):
				t.Errorf("%s: the variable %s is not a query of many values with All", path, v.Name)
			// An All of .+ takes in what the list leaves out: every other
			// program's go_ and process_ series, and on a request type's
			// dashboard the collectors of the other types.
			case v.AllValue != "" && !isExample(path) && (path != "dashboards/exporter.json" || v.Name != "collector"):
				t.Errorf("%s: All of the variable %s is %q, not the values it lists", path, v.Name, v.AllValue)
			}
		}
		if !vars["job"] || !vars["instance"] && !isExample(path) {
			t.Errorf("%s has no job or instance variable", path)
		}
		ids := map[int]bool{}
		var rows int
		var check func(p grafanaPanel, inRow bool)
		check = func(p grafanaPanel, inRow bool) {
			if ids[p.ID] {
				t.Errorf("%s: two panels have the id %d", path, p.ID)
			}
			ids[p.ID] = true
			if p.GridPos.W < 1 || p.GridPos.X < 0 || p.GridPos.X+p.GridPos.W > 24 || p.GridPos.H < 1 {
				t.Errorf("%s: the panel %q is off the grid: %+v", path, p.Title, p.GridPos)
			}
			if p.Type == "row" {
				rows++
				if inRow || (!p.Collapsed && len(p.Panels) > 0) || (p.Collapsed && len(p.Panels) == 0) {
					t.Errorf("%s: the row %q holds %d panels collapsed %t", path, p.Title, len(p.Panels), p.Collapsed)
				}
				for _, child := range p.Panels {
					check(child, true)
				}
				return
			}
			if !slices.Contains([]string{"timeseries", "stat", "table"}, p.Type) || p.Title == "" {
				t.Errorf("%s: the panel %q is a %q", path, p.Title, p.Type)
			}
			if p.Datasource == nil || p.Datasource.Type != "prometheus" || p.Datasource.UID != "${datasource}" || len(p.Targets) == 0 {
				t.Errorf("%s: the panel %q does not query the data source variable", path, p.Title)
			}
			if strings.TrimSpace(p.Text) == "" {
				t.Errorf("%s: the panel %q has no description", path, p.Title)
			}
			// An empty panel says why it is empty, not "No data".
			if strings.TrimSpace(p.FieldConfig.Defaults.NoValue) == "" {
				t.Errorf("%s: the panel %q does not say what it means that it has no data", path, p.Title)
			}
			// Grafana turns a stat without steps of its own red at 80.
			if p.Type == "stat" && len(p.FieldConfig.Defaults.Thresholds.Steps) != 1 {
				t.Errorf("%s: the stat %q has %d threshold steps, want one colour", path, p.Title, len(p.FieldConfig.Defaults.Thresholds.Steps))
			}
			// A table shows the rows of one query unless they are merged.
			if p.Type == "table" && len(p.Targets) > 1 && (len(p.Transformations) == 0 || p.Transformations[0].ID != "merge") {
				t.Errorf("%s: the table %q does not merge its queries", path, p.Title)
			}
			refs := map[string]bool{}
			for _, target := range p.Targets {
				if refs[target.RefID] || target.RefID == "" || target.Datasource.UID != "${datasource}" {
					t.Errorf("%s: the panel %q has a query of the refId %q, of the data source %q", path, p.Title, target.RefID, target.Datasource.UID)
				}
				refs[target.RefID] = true
				checkDashboardQuery(t, path+": "+p.Title, target.Expr, vars)
			}
		}
		for i, p := range d.Panels {
			if i == 0 && p.Type != "row" {
				t.Errorf("%s: the first panel, %q, is under no row", path, p.Title)
			}
			check(p, false)
		}
		if rows == 0 {
			t.Errorf("%s has no rows", path)
		}
	}
}

// checkDashboardQuery holds a query to what Prometheus parses and what the
// dashboards need of it: its brackets and quotes paired, functions of
// promqlFunctions, ranges of $__rate_interval, variables the dashboard has,
// and each metric held to the job and instance variables, a collector's
// series to one side of the per-request split too, so that a probe is not
// counted twice under the per_request group.
func checkDashboardQuery(t *testing.T, where, expr string, vars map[string]bool) {
	t.Helper()
	if expr == "" {
		t.Errorf("%s: an empty query", where)
		return
	}
	var stack []rune
	quoted := false
	for _, r := range expr {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '(' || r == '[' || r == '{':
			stack = append(stack, r)
		case r == ')' || r == ']' || r == '}':
			open := map[rune]rune{')': '(', ']': '[', '}': '{'}[r]
			if len(stack) == 0 || stack[len(stack)-1] != open {
				t.Errorf("%s: %q closes a bracket it did not open", where, expr)
				return
			}
			stack = stack[:len(stack)-1]
		}
	}
	if quoted || len(stack) > 0 {
		t.Errorf("%s: %q leaves a quote or a bracket open", where, expr)
	}
	for _, m := range dashboardFunction.FindAllStringSubmatch(expr, -1) {
		if !slices.Contains(promqlFunctions, m[1]) {
			t.Errorf("%s: %q calls %s, which the dashboards do not use", where, expr, m[1])
		}
	}
	for _, m := range dashboardVariable.FindAllStringSubmatch(expr, -1) {
		if !vars[m[1]] {
			t.Errorf("%s: %q names $%s, which the dashboard has no variable of", where, expr, m[1])
		}
	}
	if strings.Count(expr, "[") != strings.Count(expr, "[$__rate_interval]") {
		t.Errorf("%s: %q takes a range other than $__rate_interval", where, expr)
	}
	// A time of 0 is of what has not happened yet, not of 1970.
	if strings.Contains(expr, "time() - ") && !strings.Contains(expr, " > 0)") {
		t.Errorf("%s: %q counts the seconds since a time of 0", where, expr)
	}
	if strings.HasPrefix(where, "dashboards/examples/") {
		checkExampleQuery(t, where, expr)
		return
	}
	selectors := dashboardSelector.FindAllStringSubmatch(expr, -1)
	if len(selectors) == 0 {
		t.Errorf("%s: %q queries no metric", where, expr)
	}
	for _, s := range selectors {
		if !strings.Contains(s[2], `job=~"$job"`) || !strings.Contains(s[2], `instance=~"$instance"`) {
			t.Errorf("%s: %s is not held to the job and instance variables", where, s[0])
		}
		if strings.Contains(s[2], `collector=~"$collector"`) && !strings.Contains(s[2], `http_method=""`) && !strings.Contains(s[2], `http_method!=""`) {
			t.Errorf("%s: %s takes the per-collector and the per-request series together", where, s[0])
		}
	}
}

// isExample says path is the dashboard of an example's series.
func isExample(path string) bool { return strings.HasPrefix(path, "dashboards/examples/") }

// checkExampleQuery holds a query of an example's dashboard to the job and
// cluster variables, and each metric in it to one series for each thing it is
// of: the max over the exporters that serve it, without which a shard that
// moves from one exporter to another would count twice while both serve it.
func checkExampleQuery(t *testing.T, where, expr string) {
	t.Helper()
	selectors := exampleSelector.FindAllStringSubmatchIndex(expr, -1)
	if len(selectors) == 0 {
		t.Errorf("%s: %q queries no metric", where, expr)
	}
	once := regexp.MustCompile(`max by \(cluster[a-z, ]*\) \((rate\()?$`)
	for _, s := range selectors {
		if text := expr[s[0]:s[1]]; !strings.Contains(text, `job=~"$job",cluster=~"$cluster"`) {
			t.Errorf("%s: %s is not held to the job and cluster variables", where, text)
		}
		if !once.MatchString(expr[:s[0]]) {
			t.Errorf("%s: %q does not take the max of %s over the exporters", where, expr, expr[s[2]:s[3]])
		}
	}
}

// The Kafka dashboard's metrics are the example's.
func TestTheKafkaDashboardReadsTheExample(t *testing.T) {
	config := read(t, "examples/kafka/config.yaml")
	for _, m := range exampleSelector.FindAllStringSubmatch(read(t, "dashboards/examples/kafka.json"), -1) {
		if m[2] != "" && !strings.Contains(config, "- name: "+m[1]+"\n") {
			t.Errorf("dashboards/examples/kafka.json queries %s, which examples/kafka does not write", m[1])
		}
	}
}

// The allocator's instances are listed by a family every instance publishes:
// the members and the allocation are the leader's alone, so a list of theirs
// would leave out the followers.
func TestTheAllocatorsDashboardListsTheFollowers(t *testing.T) {
	for _, v := range dashboardFiles(t)["dashboards/allocator.json"].Templating.List[1:] {
		query, _ := v.Query.(map[string]any)
		if text, _ := query["query"].(string); !strings.Contains(text, "pue_allocator_reloads_total") {
			t.Errorf("the variable %s lists %q, want a family of the followers too", v.Name, text)
		}
	}
}

// notSelfMetrics are the names the self-metrics docs give that are no family
// of the self-metrics: a prefix, a family as OpenMetrics or
// prometheus-adapter names it, and the series of a probe's and a static
// target's own answers.
var notSelfMetrics = []string{
	"http_exporter_", "http_exporter_sshfile_", "http_exporter_scrapes", "http_exporter_scrapes_created",
	"http_exporter_busy", "http_exporter_target_up", "http_exporter_target_scrape_duration_seconds",
	"http_exporter_probe_elapsed_seconds",
}

// documentedFamilies are the families the docs name: the exporter's, of
// docs/SELF-METRICS.md, and the allocator's, of every page, the series of a
// histogram as its family, but for the __meta_ labels of the allocator's
// service discovery.
func documentedFamilies(t *testing.T) []string {
	t.Helper()
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`(^|[^_a-z])(http_exporter_[a-z0-9_]*)`).FindAllStringSubmatch(read(t, "docs/SELF-METRICS.md"), -1) {
		names[m[2]] = true
	}
	pages, err := filepath.Glob("docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, page := range pages {
		for _, m := range regexp.MustCompile(`(^|[^_a-z])(pue_allocator_[a-z0-9_]*)`).FindAllStringSubmatch(read(t, page), -1) {
			names[m[2]] = true
		}
	}
	var out []string
	for name := range names {
		base := name
		for _, suffix := range []string{"_bucket", "_sum", "_count", "_created"} {
			if b, ok := strings.CutSuffix(name, suffix); ok && names[b] {
				base = b
			}
		}
		if base == name && !slices.Contains(notSelfMetrics, name) && name != "pue_allocator_" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Every family the docs list has a panel, as a request key has its docs:
// the exporter's on its dashboard or its request type's, the allocator's
// on the allocator's. A family that no doc names has none, a panel of a
// family since renamed or removed. Every request type's dashboard is of a
// request type with docs.
func TestTheDashboardsShowEveryDocumentedFamily(t *testing.T) {
	files := dashboardFiles(t)
	queried := map[string]string{}
	for path, d := range files {
		var walk func(panels []grafanaPanel)
		walk = func(panels []grafanaPanel) {
			for _, p := range panels {
				walk(p.Panels)
				for _, target := range p.Targets {
					for _, s := range dashboardSelector.FindAllStringSubmatch(target.Expr, -1) {
						name := s[1]
						for _, suffix := range []string{"_bucket", "_sum", "_count"} {
							name = strings.TrimSuffix(name, suffix)
						}
						queried[name] = path
					}
				}
			}
		}
		walk(d.Panels)
		if typ, ok := strings.CutPrefix(path, "dashboards/types/"); ok {
			// The http type's docs are the requests' pages.
			page := "docs/" + strings.ToUpper(strings.TrimSuffix(typ, ".json")) + ".md"
			if typ == "http.json" {
				page = "docs/REQUESTS.md"
			}
			if !fileExists(page) {
				t.Errorf("%s is the dashboard of a request type %s does not document", path, page)
			}
		}
	}
	documented := documentedFamilies(t)
	for _, name := range documented {
		path, ok := queried[name]
		switch {
		case !ok:
			t.Errorf("%s, which the docs list, has no panel on a dashboard; add one in internal/exporter/dashboardspec_test.go and run make dashboards", name)
		case strings.HasPrefix(name, "pue_allocator_") && path != "dashboards/allocator.json":
			t.Errorf("%s has its panel on %s, not the allocator's dashboard", name, path)
		}
	}
	for name, path := range queried {
		if !slices.Contains(documented, name) && !strings.HasPrefix(name, "go_") && !strings.HasPrefix(name, "process_") {
			t.Errorf("%s queries %s, which no doc lists", path, name)
		}
	}
}
