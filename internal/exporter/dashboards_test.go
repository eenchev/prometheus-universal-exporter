package exporter

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

var updateDashboards = flag.Bool("update-dashboards", false, "write dashboards/ from the generator (make dashboards)")

// dashboardsDir is the repository's dashboards/, from this package.
const dashboardsDir = "../../dashboards"

// The files of dashboards/ are what the generator writes: the exporter's,
// the allocator's, the Kafka example's, and those of the request types the build has, each
// type's checked in a build with it (make test-opt-in-types has every
// one). make dashboards writes them anew. A type's file whose type no
// build registers is one left behind.
func TestTheDashboardsAreCurrent(t *testing.T) {
	all := append([]dashboard{exporterDashboard(), allocatorDashboard(), kafkaDashboard()}, typeDashboards()...)
	for _, d := range all {
		path := filepath.Join(dashboardsDir, filepath.FromSlash(d.file))
		want := d.render()
		if *updateDashboards {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v; run make dashboards", d.file, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is not what the generator writes (dashboardspec_test.go); run make dashboards", d.file)
		}
	}
	files, err := filepath.Glob(filepath.Join(dashboardsDir, "types", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		if !slices.Contains(fetch.KnownRequestTypes, name) {
			t.Errorf("dashboards/types/%s.json is of no request type", name)
		}
	}
}

var (
	// dashboardFamily is a self-metric family's name in a query: an
	// exporter's family or a runtime one, what a selector names before
	// its braces.
	dashboardFamily = regexp.MustCompile(`\b((?:http_exporter|go|process)_[a-z0-9_]+)\{([^}]*)\}`)
	// rowGroup is the group a row's title ends with.
	rowGroup = regexp.MustCompile(`· groups\.([a-z0-9_.]+)$`)
)

// Each row of the exporter's dashboards shows the families of one group,
// which its title names as web.self_metrics.groups does, so the row of a
// group that is off is the one to collapse or remove: a family in a row of
// another group would be missing from a row that looks whole. A selector of
// the per-request series, http_method!="", is the per_request group's. A
// family of a request type the build does not have is checked in a build
// that has it.
func TestEachDashboardRowHoldsItsGroupsFamilies(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(dashboardsDir, "types", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, filepath.Join(dashboardsDir, "exporter.json"))
	for _, file := range files {
		var d struct {
			Panels []dashboardPanel `json:"panels"`
		}
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &d); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		groups := map[model.SelfMetricGroup]bool{}
		for _, row := range rowsOf(d.Panels) {
			m := rowGroup.FindStringSubmatch(row.title)
			if m == nil {
				t.Errorf("%s: the row %q names no group", file, row.title)
				continue
			}
			group := model.SelfMetricGroup(m[1])
			groups[group] = true
			// A row of a group off by default, or of an integration there
			// only while it is used, is collapsed.
			if collapse := !(model.SelfMetricsConfig{}).On(group) || strings.HasPrefix(m[1], "integrations."); row.collapsed != collapse {
				t.Errorf("%s: the row %q is collapsed %t, want %t", file, row.title, row.collapsed, collapse)
			}
			for _, panel := range row.panels {
				for _, target := range panel.Targets {
					for _, s := range dashboardFamily.FindAllStringSubmatch(target.Expr, -1) {
						family := histogramFamily(s[1])
						want, known := familyGroup(family)
						if strings.Contains(s[2], `http_method!=""`) {
							want, known = model.SelfMetricsPerRequest, true
						}
						if !known {
							if familyOfAnotherBuild(family) {
								continue
							}
							t.Errorf("%s: the panel %q queries %s, which is no self-metric family", file, panel.Title, family)
							continue
						}
						if string(want) != m[1] {
							t.Errorf("%s: the panel %q of the row of groups.%s queries %s, of groups.%s", file, panel.Title, m[1], family, want)
						}
					}
				}
			}
		}
		if filepath.Base(file) != "exporter.json" {
			continue
		}
		for _, group := range everyGroupButTypes {
			if !groups[group] {
				t.Errorf("%s has no row of groups.%s", file, group)
			}
		}
	}
}

// everyGroupButTypes are the self-metric groups the exporter's dashboard
// has a row of each: every one but the request types', which have a
// dashboard each.
var everyGroupButTypes = []model.SelfMetricGroup{
	model.SelfMetricsCore, model.SelfMetricsErrors, model.SelfMetricsCapacity, model.SelfMetricsFeatures,
	model.SelfMetricsRuntime, model.SelfMetricsDetails, model.SelfMetricsPython, model.SelfMetricsHistograms,
	model.SelfMetricsAnswers, model.SelfMetricsPerRequest, model.SelfMetricsOTLP, model.SelfMetricsAllocator,
	model.SelfMetricsDiscovery, model.SelfMetricsSecretStores, model.SelfMetricsDebug,
}

// dashboardPanel is a panel of a dashboard's file, a row's with the panels
// it holds collapsed.
type dashboardPanel struct {
	Type      string           `json:"type"`
	Title     string           `json:"title"`
	Collapsed bool             `json:"collapsed"`
	Panels    []dashboardPanel `json:"panels"`
	Targets   []struct {
		Expr string `json:"expr"`
	} `json:"targets"`
}

// dashboardRow is a row of a dashboard's file and its panels, those it
// holds collapsed or those after it.
type dashboardRow struct {
	title     string
	collapsed bool
	panels    []dashboardPanel
}

// rowsOf are the rows of a dashboard's panels.
func rowsOf(panels []dashboardPanel) []dashboardRow {
	var rows []dashboardRow
	for _, p := range panels {
		if p.Type == "row" {
			rows = append(rows, dashboardRow{title: p.Title, collapsed: p.Collapsed, panels: p.Panels})
			continue
		}
		if len(rows) > 0 {
			rows[len(rows)-1].panels = append(rows[len(rows)-1].panels, p)
		}
	}
	return rows
}

// histogramFamily is the family of a histogram's series, name without its
// _bucket, _sum or _count.
func histogramFamily(name string) string {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(name, suffix); ok {
			if _, known := familyGroup(base); known {
				return base
			}
		}
	}
	return name
}

// familyOfAnotherBuild says family is a request type's own that the build
// leaves out.
func familyOfAnotherBuild(family string) bool {
	rest, ok := strings.CutPrefix(family, "http_exporter_")
	if !ok {
		return false
	}
	for i := range len(rest) {
		if rest[i] == '_' && slices.Contains(fetch.KnownRequestTypes, rest[:i]) && fetch.RequestTypes[rest[:i]] == nil {
			return true
		}
	}
	return false
}
