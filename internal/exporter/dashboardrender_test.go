package exporter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The Grafana dashboards of dashboards/ are written by the generator of
// this file and dashboardspec_test.go from a description of their rows and
// panels: TestTheDashboardsAreCurrent writes them with -update-dashboards
// (make dashboards) and otherwise fails when one differs from what it
// writes. Each row is a self-metric group, which its title names as
// web.self_metrics.groups does, so a row of a group that is off can be
// collapsed or removed; TestEachDashboardRowHoldsItsGroupsFamilies holds a
// row to its group's families.

// dashboard is a Grafana dashboard as the generator describes it.
type dashboard struct {
	file, uid, title, description string
	tags                          []string
	vars                          []dashVar
	rows                          []dashRow
}

// dashVar is a query variable of a dashboard: multi-valued, with All, read
// from the label of the series query names. All is the values listed, so
// that what the list leaves out, another program's go_ series or another
// type's collector, stays out of the panels; all is what it is instead where
// the list leaves nothing out.
type dashVar struct {
	name, label, query, all string
}

// dashRow is a row of panels, collapsed when the group is off by default or
// is there only while what it describes is in use. empty is what its panels
// without an empty of their own say.
type dashRow struct {
	title     string
	empty     string
	collapsed bool
	panels    []dashPanel
}

// dashPanel is a panel: a time series by default, a stat or a table of an
// instant query otherwise. width is in Grafana's 24 columns, 12 when 0.
// units are the units of the queries, by index, whose unit is not the
// panel's: Grafana draws those on an axis of their own, at the right. A
// time series' axis starts at 0 unless belowZero, and ends at max when it is
// set. columns are a table's, in order. empty is what the panel says in place
// of Grafana's "No data" when no query of it answers a series: why that is.
type dashPanel struct {
	title, empty, description, unit, kind string
	width                                 int
	units                                 map[int]string
	belowZero                             bool
	max                                   float64
	columns                               []string
	targets                               []dashTarget
}

// dashTarget is a query of a panel and how its series are named.
type dashTarget struct {
	expr, legend string
}

// The JSON of the dashboard model, in the order Grafana writes its keys.

type gDashboard struct {
	Annotations  gAnnotations `json:"annotations"`
	Description  string       `json:"description"`
	Editable     bool         `json:"editable"`
	GraphTooltip int          `json:"graphTooltip"`
	ID           *int         `json:"id"`
	Links        []gLink      `json:"links"`
	Panels       []gPanel     `json:"panels"`
	Refresh      string       `json:"refresh"`
	Schema       int          `json:"schemaVersion"`
	Tags         []string     `json:"tags"`
	Templating   gTemplating  `json:"templating"`
	Time         gTime        `json:"time"`
	Timepicker   struct{}     `json:"timepicker"`
	Timezone     string       `json:"timezone"`
	Title        string       `json:"title"`
	UID          string       `json:"uid"`
	Version      int          `json:"version"`
}

type gAnnotations struct {
	List []gAnnotation `json:"list"`
}

type gAnnotation struct {
	BuiltIn    int         `json:"builtIn"`
	Datasource gDatasource `json:"datasource"`
	Enable     bool        `json:"enable"`
	Hide       bool        `json:"hide"`
	IconColor  string      `json:"iconColor"`
	Name       string      `json:"name"`
	Type       string      `json:"type"`
}

type gLink struct {
	AsDropdown  bool     `json:"asDropdown"`
	Icon        string   `json:"icon,omitempty"`
	IncludeVars bool     `json:"includeVars"`
	KeepTime    bool     `json:"keepTime"`
	Tags        []string `json:"tags"`
	Title       string   `json:"title"`
	Type        string   `json:"type"`
	URL         string   `json:"url,omitempty"`
}

type gDatasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type gGridPos struct {
	H int `json:"h"`
	W int `json:"w"`
	X int `json:"x"`
	Y int `json:"y"`
}

type gPanel struct {
	Collapsed   *bool          `json:"collapsed,omitempty"`
	Datasource  *gDatasource   `json:"datasource,omitempty"`
	Description string         `json:"description,omitempty"`
	FieldConfig *gFieldConfig  `json:"fieldConfig,omitempty"`
	GridPos     gGridPos       `json:"gridPos"`
	ID          int            `json:"id"`
	Options     map[string]any `json:"options,omitempty"`
	Panels      *[]gPanel      `json:"panels,omitempty"`
	Targets     []gTarget      `json:"targets,omitempty"`
	Title       string         `json:"title"`
	Transforms  []gTransform   `json:"transformations,omitempty"`
	Type        string         `json:"type"`
}

type gFieldConfig struct {
	Defaults  gDefaults   `json:"defaults"`
	Overrides []gOverride `json:"overrides"`
}

type gDefaults struct {
	Custom     *gCustom     `json:"custom,omitempty"`
	Max        *float64     `json:"max,omitempty"`
	Min        *float64     `json:"min,omitempty"`
	NoValue    string       `json:"noValue,omitempty"`
	Thresholds *gThresholds `json:"thresholds,omitempty"`
	Unit       string       `json:"unit"`
}

type gCustom struct {
	AxisSoftMax float64 `json:"axisSoftMax"`
}

type gThresholds struct {
	Mode  string           `json:"mode"`
	Steps []gThresholdStep `json:"steps"`
}

type gThresholdStep struct {
	Color string   `json:"color"`
	Value *float64 `json:"value"`
}

type gOverride struct {
	Matcher    gOption   `json:"matcher"`
	Properties []gOption `json:"properties"`
}

type gOption struct {
	ID      string `json:"id"`
	Options any    `json:"options,omitempty"`
	Value   any    `json:"value,omitempty"`
}

type gTarget struct {
	Datasource   gDatasource `json:"datasource"`
	Expr         string      `json:"expr"`
	Format       string      `json:"format,omitempty"`
	Instant      bool        `json:"instant,omitempty"`
	LegendFormat string      `json:"legendFormat"`
	Range        bool        `json:"range"`
	RefID        string      `json:"refId"`
}

type gTransform struct {
	ID      string         `json:"id"`
	Options map[string]any `json:"options"`
}

type gTemplating struct {
	List []gVariable `json:"list"`
}

type gVariable struct {
	AllValue   string       `json:"allValue,omitempty"`
	Current    struct{}     `json:"current"`
	Datasource *gDatasource `json:"datasource,omitempty"`
	Definition string       `json:"definition,omitempty"`
	Hide       int          `json:"hide"`
	IncludeAll bool         `json:"includeAll"`
	Label      string       `json:"label"`
	Multi      bool         `json:"multi"`
	Name       string       `json:"name"`
	Query      any          `json:"query"`
	Refresh    int          `json:"refresh"`
	Regex      string       `json:"regex"`
	Sort       int          `json:"sort,omitempty"`
	Type       string       `json:"type"`
}

type gQuery struct {
	Query string `json:"query"`
	RefID string `json:"refId"`
}

type gTime struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// dashSource is every panel's and query's data source: the dashboard's
// datasource variable, so the dashboard is imported as it is, for any
// Prometheus.
var dashSource = gDatasource{Type: "prometheus", UID: "${datasource}"}

// dashTag is the tag of every dashboard, by which they link to one another
// with a second one, exporter, of those whose variables are the exporters'.
const dashTag = "prometheus-universal-exporter"

// links are the links at the top of the dashboard of the tags given. The
// exporter's dashboards and the request types' take one another's variables.
// The allocator's are of other jobs and instances, which would leave a
// dashboard of the exporter's without data and the other way round, so
// between the two only the data source goes along, as from an example's, of
// what a collector reads.
func links(tags []string) []gLink {
	if slices.Contains(tags, "allocator") || slices.Contains(tags, "example") {
		return []gLink{{Icon: "dashboard", KeepTime: true, Tags: []string{}, Title: "Universal exporter", Type: "link", URL: "/d/pue-exporter?var-datasource=${datasource}"}}
	}
	return []gLink{
		{AsDropdown: true, IncludeVars: true, KeepTime: true, Tags: []string{dashTag, "exporter"}, Title: "Universal exporter", Type: "dashboards"},
		{Icon: "dashboard", KeepTime: true, Tags: []string{}, Title: "Target allocator", Type: "link", URL: "/d/pue-allocator?var-datasource=${datasource}"},
	}
}

// render is d as the JSON of its file.
func (d dashboard) render() []byte {
	out := gDashboard{
		Annotations:  gAnnotations{List: []gAnnotation{{BuiltIn: 1, Datasource: gDatasource{Type: "grafana", UID: "-- Grafana --"}, Enable: true, Hide: true, IconColor: "rgba(0, 211, 255, 1)", Name: "Annotations & Alerts", Type: "dashboard"}}},
		Description:  d.description,
		Editable:     true,
		GraphTooltip: 1,
		Links:        links(d.tags),
		Refresh:      "1m",
		Schema:       39,
		Tags:         d.tags,
		Time:         gTime{From: "now-6h", To: "now"},
		Title:        d.title,
		UID:          d.uid,
		Version:      1,
	}
	out.Templating.List = append(out.Templating.List, gVariable{Label: "Data source", Name: "datasource", Query: "prometheus", Refresh: 1, Type: "datasource"})
	for _, v := range d.vars {
		ds := dashSource
		out.Templating.List = append(out.Templating.List, gVariable{AllValue: v.all, Datasource: &ds, Definition: v.query, IncludeAll: true, Label: v.label, Multi: true, Name: v.name, Query: gQuery{Query: v.query, RefID: v.name}, Refresh: 2, Sort: 1, Type: "query"})
	}
	id, y := 1, 0
	for _, r := range d.rows {
		collapsed := r.collapsed
		row := gPanel{Collapsed: &collapsed, GridPos: gGridPos{H: 1, W: 24, Y: y}, ID: id, Title: r.title, Type: "row"}
		id, y = id+1, y+1
		var children []gPanel
		x := 0
		for i, p := range r.panels {
			p.empty = cmpOr(p.empty, r.empty)
			w := p.width
			if w == 0 {
				w = 12
			}
			if x+w > 24 {
				x, y = 0, y+8
			}
			// A last panel with a line to itself fills it.
			if x == 0 && i == len(r.panels)-1 {
				w = 24
			}
			children = append(children, p.render(id, gGridPos{H: 8, W: w, X: x, Y: y}))
			id, x = id+1, x+w
		}
		if x > 0 {
			y += 8
		}
		if collapsed {
			row.Panels = &children
			out.Panels = append(out.Panels, row)
			continue
		}
		empty := []gPanel{}
		row.Panels = &empty
		out.Panels = append(out.Panels, row)
		out.Panels = append(out.Panels, children...)
	}
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(out); err != nil {
		panic(err)
	}
	return b.Bytes()
}

// softMax is how far a time series' axis goes at least, by its panel's unit.
// Without it Grafana draws series that are all 0, as those of errors mostly
// are, on an axis that ends at 100. Higher values stretch it as before.
var softMax = map[string]float64{"": 1, "ops": 0.01, "mps": 0.01}

// render is p at pos, with the id given.
func (p dashPanel) render(id int, pos gGridPos) gPanel {
	ds := dashSource
	out := gPanel{Datasource: &ds, Description: p.description, FieldConfig: &gFieldConfig{Defaults: gDefaults{NoValue: p.empty, Unit: cmpOr(p.unit, "short")}, Overrides: []gOverride{}}, GridPos: pos, ID: id, Title: p.title, Type: cmpOr(p.kind, "timeseries")}
	instant := out.Type != "timeseries"
	for i, t := range p.targets {
		target := gTarget{Datasource: dashSource, Expr: t.expr, LegendFormat: cmpOr(t.legend, "__auto"), Range: !instant, RefID: string(rune('A' + i))}
		if instant {
			target.Instant = true
		}
		if out.Type == "table" {
			target.Format = "table"
		}
		out.Targets = append(out.Targets, target)
	}
	zero := 0.0
	switch out.Type {
	case "timeseries":
		if !p.belowZero {
			out.FieldConfig.Defaults.Min = &zero
		}
		if p.max != 0 {
			out.FieldConfig.Defaults.Max = &p.max
		} else if soft := softMax[p.unit]; soft != 0 {
			out.FieldConfig.Defaults.Custom = &gCustom{AxisSoftMax: soft}
		}
		for i := range p.targets {
			if unit := p.units[i]; unit != "" {
				out.FieldConfig.Overrides = append(out.FieldConfig.Overrides, gOverride{
					Matcher:    gOption{ID: "byFrameRefID", Options: out.Targets[i].RefID},
					Properties: []gOption{{ID: "unit", Value: unit}, {ID: "custom.axisPlacement", Value: "right"}},
				})
			}
		}
		out.Options = map[string]any{
			"legend":  map[string]any{"calcs": []string{}, "displayMode": "list", "placement": "bottom", "showLegend": true},
			"tooltip": map[string]any{"mode": "multi", "sort": "desc"},
		}
	case "stat":
		// One colour: without steps of its own a stat turns red at 80, which
		// says nothing of a count of collectors.
		out.FieldConfig.Defaults.Thresholds = &gThresholds{Mode: "absolute", Steps: []gThresholdStep{{Color: "green"}}}
		out.Options = map[string]any{
			"colorMode": "value", "graphMode": "none", "justifyMode": "auto", "orientation": "auto", "textMode": "auto",
			"reduceOptions": map[string]any{"calcs": []string{"lastNotNull"}, "fields": "", "values": false},
		}
	case "table":
		out.Options = map[string]any{"cellHeight": "sm", "showHeader": true}
		// The values are all 1: the labels are what the table shows. Without
		// merge a table shows one query's rows alone.
		hidden := map[string]bool{"Time": true, "Value": true}
		if len(p.targets) > 1 {
			out.Transforms = append(out.Transforms, gTransform{ID: "merge", Options: map[string]any{}})
			for _, t := range out.Targets {
				hidden["Value #"+t.RefID] = true
			}
			// A row of one query has no cell of another's labels, which
			// would say what the empty panel says.
			out.FieldConfig.Overrides = append(out.FieldConfig.Overrides, gOverride{
				Matcher:    gOption{ID: "byRegexp", Options: "/.*/"},
				Properties: []gOption{{ID: "noValue", Value: "-"}},
			})
		}
		order := map[string]int{}
		for i, column := range p.columns {
			order[column] = i
		}
		out.Transforms = append(out.Transforms, gTransform{ID: "organize", Options: map[string]any{"excludeByName": hidden, "indexByName": order}})
	}
	return out
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// The queries' selectors. Every series is held to the dashboard's job and
// instance; a collector's to its collector too, and to its per-collector
// series, those without the http_method the per_request group adds, which
// would otherwise count each probe twice.

const (
	instanceMatchers  = `job=~"$job",instance=~"$instance"`
	collectorMatchers = instanceMatchers + `,collector=~"$collector",http_method=""`
)

// sel is name held to the dashboard's job and instance, and extra.
func sel(name string, extra ...string) string {
	return name + "{" + strings.Join(append([]string{instanceMatchers}, extra...), ",") + "}"
}

// csel is the per-collector series of name, held to the dashboard's
// collector too, and extra.
func csel(name string, extra ...string) string {
	return name + "{" + strings.Join(append([]string{collectorMatchers}, extra...), ",") + "}"
}

// rate is the per-second rate of the series s selects.
func rate(s string) string { return "rate(" + s + "[$__rate_interval])" }

// sumBy is the sum of expr by the labels given.
func sumBy(labels, expr string) string { return fmt.Sprintf("sum by (%s) (%s)", labels, expr) }

// maxBy is the max of expr by the labels given, or without any.
func maxBy(labels, expr string) string {
	if labels == "" {
		return "max(" + expr + ")"
	}
	return fmt.Sprintf("max by (%s) (%s)", labels, expr)
}

// since is the seconds since the latest of the Unix times series has by the
// labels given. A time of 0 is of what has not happened yet and has no
// series, rather than half a century.
func since(labels, series string) string {
	return "time() - (" + maxBy(labels, series) + " > 0)"
}

// legendOf names a series by the labels given, as Grafana writes them.
func legendOf(labels string) string {
	var parts []string
	for l := range strings.SplitSeq(labels, ",") {
		parts = append(parts, "{{"+strings.TrimSpace(l)+"}}")
	}
	return strings.Join(parts, " ")
}

// counterPanel is a panel of the per-second rate of a counter, summed by
// the labels given.
func counterPanel(title, help, unit, labels, series string) dashPanel {
	return dashPanel{title: title, description: help, unit: cmpOr(unit, "ops"), targets: []dashTarget{{sumBy(labels, rate(series)), legendOf(labels)}}}
}

// emptyWhen is p saying empty when it has no data.
func (p dashPanel) emptyWhen(empty string) dashPanel {
	p.empty = empty
	return p
}

// gaugePanel is a panel of a gauge, summed by the labels given.
func gaugePanel(title, help, unit, labels, series string) dashPanel {
	return dashPanel{title: title, description: help, unit: unit, targets: []dashTarget{{sumBy(labels, series), legendOf(labels)}}}
}

// quantilePanel is a panel of the 50th and 95th percentiles of a histogram
// by the labels given. Those of a histogram that observed nothing in the
// time are NaN, which no line shows but the legend lists: >= 0 leaves them
// out.
func quantilePanel(title, help, labels, bucket string) dashPanel {
	var targets []dashTarget
	for _, q := range []struct{ q, name string }{{"0.5", "p50"}, {"0.95", "p95"}} {
		targets = append(targets, dashTarget{fmt.Sprintf("histogram_quantile(%s, %s) >= 0", q.q, sumBy(labels+", le", rate(bucket))), legendOf(labels) + " " + q.name})
	}
	return dashPanel{title: title, description: help, unit: "s", targets: targets}
}
