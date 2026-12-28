//go:build !select_request_types || request_type_http

package exporter

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The rules that the Collectors page's playground writes for a value picked
// in an answer (pages/pick-lib.js), made under Node as the page makes them
// and run as the page runs them.

// pickedRule is what the page makes of a value picked: the collector's YAML
// with the rule in it, the rule's lines and the series the page shows of it.
type pickedRule struct {
	YAML    string        `json:"yaml"`
	Rule    string        `json:"rule"`
	Samples []debugSample `json:"samples"`
	Missing int           `json:"missing"`
	Unread  int           `json:"unread"`
	Same    bool          `json:"same"`
}

// pickIn picks the value at path of the answer body for the collector yaml.
// choose is script that may change every, the levels that make a series an
// entry, and labels, whose chosen ones are written.
func pickIn(t *testing.T, yaml, body, path, choose string) pickedRule {
	t.Helper()
	quoted, err := json.Marshal([]string{yaml, body})
	if err != nil {
		t.Fatal(err)
	}
	out := runDebugLib(t, pageParts["pickLib"]+`
const [yaml, body] = `+string(quoted)+`, root = JSON.parse(body), path = `+path+`;
const reads = pickReads(pickAt(root, path)), levels = pickLevels(root, path);
let all = false;
const wants = [], drops = [];
`+choose+`
const every = levels.filter((level) => all || level.every);
const labels = pickLabels(root, path, every, reads === "text").filter((label) => (label.chosen || wants.includes(label.name)) && !drops.includes(label.name));
const rule = pickRule(root, path, { every, labels, name: pickName(path, every, reads, false), type: "gauge", description: "Picked: it's a test" });
process.stdout.write(JSON.stringify({ yaml: pickInsert(yaml, rule.lines).yaml, rule: rule.lines.join("\n"), samples: rule.samples.map((sample) => ({ name: pickName(path, every, reads, false), labels: sample.labels, value: sample.value })), missing: rule.missing, unread: rule.unread, same: rule.same }));`)
	var picked pickedRule
	if err := json.Unmarshal([]byte(out), &picked); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if picked.YAML == "" {
		return picked
	}
	// The rule written is known again for what it reads, whatever is around it.
	quoted, err = json.Marshal([]string{picked.YAML, body, picked.Rule})
	if err != nil {
		t.Fatal(err)
	}
	if out := runDebugLib(t, pageParts["pickLib"]+`
const [yaml, body, rule] = `+string(quoted)+`, path = `+path+`, levels = pickLevels(JSON.parse(body), path);
let all = false;
const wants = [], drops = [];
`+choose+`
const pattern = pickPattern(path, levels.filter((level) => all || level.every)), read = pickRead(yaml, pickTree(JSON.parse(body)));
process.stdout.write(JSON.stringify([read[read.length - 1].path, pickSame(read, rule.split("\n"))]) === JSON.stringify([pattern, true]) ? "" : JSON.stringify(read));`); out != "" {
		t.Errorf("the rule at %s is read back as %s of\n%s", path, out, picked.YAML)
	}
	return picked
}

// seriesTexts is samples as sorted texts, without the metric's type.
func seriesTexts(samples []debugSample) []string {
	var out []string
	for _, s := range samples {
		labels, _ := json.Marshal(s.Labels)
		if len(s.Labels) == 0 {
			labels = nil
		}
		// 1.791018e+09, as the exporter writes it, is 1791018000.
		value, err := strconv.ParseFloat(s.Value, 64)
		if err != nil {
			value = math.NaN()
		}
		out = append(out, fmt.Sprintf("%s%s %s", s.Name, labels, strconv.FormatFloat(value, 'f', -1, 64)))
	}
	slices.Sort(out)
	return out
}

const pickStart = "name: picked\nrequest:\n  type: http\ntransform:\n  type: jq\n"

// Whatever is picked, the rule loads, the run gives the series that the page
// showed of it before, and each is the one expected.
func TestAPickedValueIsTheSeriesThePageShows(t *testing.T) {
	const regions = `{"site": "sofia", "regions": [{"name": "eu", "rooms": [{"id": 1, "celsius": 21.5}, {"id": 2, "celsius": 17}]}, {"name": "us", "rooms": [{"id": 1, "celsius": 30}]}]}`
	for _, tc := range []struct {
		name, body, path, choose string
		want                     []string
		rule                     []string
	}{
		{name: "a plain value", body: `{"queue": {"depth": 7}}`, path: `["queue", "depth"]`,
			want: []string{`queue_depth 7`}, rule: []string{"expression: .queue.depth"}},
		{name: "the document itself", body: `42`, path: `[]`, want: []string{`value 42`}, rule: []string{"expression: ."}},
		{name: "every item of a list", body: `{"rooms": [{"name": "kitchen", "celsius": 21.5}, {"name": "attic", "celsius": 17}]}`, path: `["rooms", 1, "celsius"]`,
			want: []string{`room_celsius{"room":"attic"} 17`, `room_celsius{"room":"kitchen"} 21.5`}, rule: []string{"items: .rooms[]", "expression: .celsius", "- name: room\n      expression: .name"}},
		{name: "one item of a list", body: `{"rooms": [{"celsius": 21.5}, {"celsius": 17}]}`, path: `["rooms", 1, "celsius"]`, choose: `for (const level of levels) level.every = false;`,
			want: []string{`rooms_celsius 17`}, rule: []string{"expression: .rooms[1].celsius"}},
		{name: "a list at the top", body: `[{"id": "a", "up": true}, {"id": "b", "up": false}]`, path: `[0, "up"]`,
			want: []string{`up{"id":"a"} 1`, `up{"id":"b"} 0`}, rule: []string{"items: .[]"}},
		{name: "a list of numbers", body: `{"load": [0.5]}`, path: `["load", 0]`, want: []string{`load 0.5`}, rule: []string{"items: .load[]", "expression: ."}},
		{name: "a list in a list", body: regions, path: `["regions", 0, "rooms", 0, "celsius"]`, choose: `wants.push("site");`,
			want: []string{
				`region_room_celsius{"region":"eu","room_id":"1","site":"sofia"} 21.5`, `region_room_celsius{"region":"eu","room_id":"2","site":"sofia"} 17`, `region_room_celsius{"region":"us","room_id":"1","site":"sofia"} 30`,
			}, rule: []string{`items: '.regions[] as $parent | $parent.rooms[] | {item: ., parent: $parent}'`, "expression: .parent.name"}},
		{name: "one of a list in every one of another", body: regions, path: `["regions", 0, "rooms", 0, "celsius"]`, choose: `levels[1].every = false;`,
			want: []string{`region_rooms_celsius{"region":"eu"} 21.5`, `region_rooms_celsius{"region":"us"} 30`}, rule: []string{"expression: .rooms[0].celsius"}},
		{name: "one key of an object", body: `{"servers": {"web-1": {"cpu": 0.5}, "web-2": {"cpu": 0.7}}}`, path: `["servers", "web-1", "cpu"]`, choose: `for (const level of levels) level.every = false;`,
			want: []string{`servers_web_1_cpu 0.5`}, rule: []string{`expression: '.servers["web-1"].cpu'`}},
		{name: "every key of an object", body: `{"servers": {"web-1": {"cpu": 0.5}, "web-2": {"cpu": 0.7}}}`, path: `["servers", "web-1", "cpu"]`, choose: `all = true;`,
			want: []string{`server_cpu{"server":"web-1"} 0.5`, `server_cpu{"server":"web-2"} 0.7`}, rule: []string{"items: .servers | to_entries[]", "expression: .value.cpu", "expression: .key"}},
		{name: "every key of an object of numbers", body: `{"by_status": {"ok": 5, "failed": 1}}`, path: `["by_status", "ok"]`, choose: `all = true;`,
			want: []string{`by_status{"status":"failed"} 1`, `by_status{"status":"ok"} 5`}},
		{name: "an object of codes", body: `{"requests": {"total": 12, "by_code": {"200": 9, "404": 3}}}`, path: `["requests", "by_code", "404"]`,
			want: []string{`requests_by_code{"code":"200"} 9`, `requests_by_code{"code":"404"} 3`}, rule: []string{"items: .requests.by_code | to_entries[]", "expression: .value"}},
		{name: "an object of one code", body: `{"responses": {"200": 9}}`, path: `["responses", "200"]`, want: []string{`response{"code":"200"} 9`}},
		{name: "an object of ids", body: `{"nodes": {"12": "ok", "31": "down"}}`, path: `["nodes", "12"]`, want: []string{`node_info{"node":"12","value":"ok"} 1`, `node_info{"node":"31","value":"down"} 1`}},
		{name: "keys alike but for a number", body: `{"servers": {"web-1": {"cpu": 0.5}, "web-2": {"cpu": 0.7}}}`, path: `["servers", "web-1", "cpu"]`,
			want: []string{`server_cpu{"server":"web-1"} 0.5`, `server_cpu{"server":"web-2"} 0.7`}},
		{name: "keys that are dates", body: `{"sales": {"2026-10-03": 5, "2026-10-04": 6}}`, path: `["sales", "2026-10-03"]`, want: []string{`sales_2026_10_03 5`}},
		{name: "an object at the top, with a list in each entry", body: `{"eu": {"disks": [{"name": "sda", "used": 1}]}, "us": {"disks": [{"name": "sda", "used": 2}]}}`, path: `["eu", "disks", 0, "used"]`, choose: `all = true;`,
			want: []string{`disk_used{"disk":"sda","key":"eu"} 1`, `disk_used{"disk":"sda","key":"us"} 2`}, rule: []string{"to_entries[] as $parent | $parent.value.disks[]"}},
		{name: "keys jq has to quote", body: `{"it's a \"key\"": {"CPU usage %": 3}}`, path: `["it's a \"key\"", "CPU usage %"]`, want: []string{`it_s_a_key_cpu_usage 3`}},
		{name: "a text", body: `{"services": [{"name": "api", "status": "ok"}, {"name": "db", "status": "down"}, {"name": "ui"}]}`, path: `["services", 0, "status"]`,
			want: []string{`service_status_info{"service":"api","status":"ok"} 1`, `service_status_info{"service":"db","status":"down"} 1`}, rule: []string{"required: false"}},
		{name: "a name YAML reads as no text", body: `{"null": 3}`, path: `["null"]`, want: []string{`null 3`}, rule: []string{"- name: 'null'"}},
		{name: "a number written as text", body: `{"price": "12.50"}`, path: `["price"]`, want: []string{`price 12.5`}},
		{name: "a time", body: `{"backup": {"finishedAt": "2026-10-03T09:00:00Z"}}`, path: `["backup", "finishedAt"]`,
			want: []string{`backup_finished_at_timestamp_seconds 1791018000`}, rule: []string{"time_format: rfc3339"}},
		{name: "a date", body: `{"expires": "2026-10-03"}`, path: `["expires"]`, want: []string{`expires_timestamp_seconds 1790985600`}, rule: []string{`time_format: "2006-01-02"`}},
		{name: "what only looks like a date", body: `{"expires": "0000-00-00"}`, path: `["expires"]`, want: []string{`expires_info{"expires":"0000-00-00"} 1`}},
		{name: "a day there is not", body: `{"expires": "2026-02-30"}`, path: `["expires"]`, want: []string{`expires_info{"expires":"2026-02-30"} 1`}},
		{name: "an hour there is not", body: `{"at": "2026-10-03T24:00:00Z"}`, path: `["at"]`, want: []string{`at_info{"at":"2026-10-03T24:00:00Z"} 1`}},
		{name: "a number past a float's range", body: `{"size": "1e400"}`, path: `["size"]`, want: []string{`size_info{"size":"1e400"} 1`}},
		{name: "a key with a line break", body: `{"CPU\nload": 3}`, path: `["CPU\nload"]`, want: []string{`cpu_load 3`}},
		{name: "a value some items lack", body: `{"rooms": [{"name": "a", "celsius": 1}, {"name": "b", "celsius": null}, {"name": "c"}]}`, path: `["rooms", 0, "celsius"]`,
			want: []string{`room_celsius{"room":"a"} 1`}, rule: []string{"required: false"}},
		{name: "a list some items lack", body: `{"regions": [{"name": "eu", "rooms": [{"id": 1, "celsius": 3}]}, {"name": "us"}, {"name": "ap", "rooms": null}]}`, path: `["regions", 0, "rooms", 0, "celsius"]`,
			want: []string{`region_room_celsius{"region":"eu","room_id":"1"} 3`}, rule: []string{"$parent.rooms[]?"}},
		{name: "a name one object down", body: `{"items": [{"metadata": {"name": "a", "namespace": "x"}, "spec": {"replicas": 1}}, {"metadata": {"name": "b", "namespace": "x"}, "spec": {"replicas": 2}}]}`, path: `["items", 0, "spec", "replicas"]`, choose: `wants.push("namespace");`,
			want: []string{`item_spec_replicas{"item":"a","namespace":"x"} 1`, `item_spec_replicas{"item":"b","namespace":"x"} 2`}, rule: []string{"expression: .metadata.name"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			picked := pickIn(t, pickStart, tc.body, tc.path, tc.choose)
			if got := seriesTexts(picked.Samples); !slices.Equal(got, tc.want) {
				t.Errorf("the page shows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			for _, part := range tc.rule {
				if !strings.Contains(picked.Rule, part) {
					t.Errorf("the rule lacks %q:\n%s", part, picked.Rule)
				}
			}
			requirePickedRuns(t, picked, tc.body)
		})
	}
}

// requirePickedRuns runs the collector picked for on body and requires the
// series that the page showed.
func requirePickedRuns(t *testing.T, picked pickedRule, body string) {
	t.Helper()
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	answer := postRun(t, server, pasted(picked.YAML, body), http.StatusOK)
	if !answer.OK {
		t.Fatalf("%s %s\n%s", answer.Error, answer.Report, picked.YAML)
	}
	if got, want := seriesTexts(pageSamples(t, answer.Series)), seriesTexts(picked.Samples); !slices.Equal(got, want) {
		t.Errorf("the run gives\n%s\nand the page showed\n%s\nof\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), picked.YAML)
	}
}

// A rule goes after the collector's others, wherever they are and however
// they are indented, and what else is written stays.
func TestAPickedRuleGoesAfterTheOthers(t *testing.T) {
	const body, rule = `{"up": 1}`, "- name: up\n  description: 'Picked: it''s a test'\n  type: gauge\n  expression: .up\n"
	indented := func(by string) string {
		return by + strings.ReplaceAll(strings.TrimSuffix(rule, "\n"), "\n", "\n"+by) + "\n"
	}
	const other = "name: other\n"
	for name, tc := range map[string]struct{ yaml, want string }{
		"no metrics":                {pickStart, pickStart + "metrics:\n" + indented("  ")},
		"an empty key":              {pickStart + "metrics:", pickStart + "metrics:\n" + indented("  ")},
		"an empty list":             {pickStart + "metrics: []  # none yet\n", pickStart + "metrics:  # none yet\n" + indented("  ")},
		"rules before another key":  {"metrics:\n  - " + other + "    expression: .up\n\n# the target\n" + pickStart, "metrics:\n  - " + other + "    expression: .up\n" + indented("  ") + "\n# the target\n" + pickStart},
		"dashes at the key's level": {pickStart + "metrics:\n- " + other + "  expression: |\n    .up\n", pickStart + "metrics:\n- " + other + "  expression: |\n    .up\n" + rule},
		"a collector under a dash":  {"- name: picked\n  request:\n    type: http\n  metrics:\n    - " + other, "- name: picked\n  request:\n    type: http\n  metrics:\n    - " + other + indented("    ")},
	} {
		if got := pickIn(t, tc.yaml, body, `["up"]`, ""); got.YAML != tc.want {
			t.Errorf("%s: got\n%s\nwant\n%s", name, got.YAML, tc.want)
		}
	}
	if got := pickIn(t, pickStart+"metrics: [{name: a, expression: .a}]\n", body, `["up"]`, ""); got.YAML != "" {
		t.Errorf("rules in flow style were added to:\n%s", got.YAML)
	}
	if got := pickIn(t, "# mine\n{name: a, request: {type: http}}\n", body, `["up"]`, ""); got.YAML != "" {
		t.Errorf("a collector in flow style was added to:\n%s", got.YAML)
	}
}

// Entries that share their labels, and values that are read otherwise than
// the one picked, are said before the metric is added.
func TestAPickSaysWhatItsSeriesLack(t *testing.T) {
	const body = `{"rooms": [{"floor": "1", "v": 1}, {"floor": "1", "v": "n/a"}, {"floor": "1", "v": 2}]}`
	if got := pickIn(t, pickStart, body, `["rooms", 0, "v"]`, ""); !got.Same || got.Unread != 1 || got.Missing != 0 {
		t.Errorf("got %+v", got)
	}
	// A list or an object beside texts is no text.
	if got := pickIn(t, pickStart, `{"tags": ["a", {"name": "b"}, ["c"], "d"]}`, `["tags", 0]`, ""); got.Unread != 2 || len(got.Samples) != 2 {
		t.Errorf("got %+v", got)
	}
}

// pickScript runs script, an expression, after the page's functions and
// requires the JSON want.
func pickScript(t *testing.T, script, want string) {
	t.Helper()
	if got := runDebugLib(t, pageParts["pickLib"]+"\nprocess.stdout.write(JSON.stringify("+script+"));"); got != want {
		t.Errorf("%s\ngot  %s\nwant %s", script, got, want)
	}
}

// What a collector's own rules read is known, however they are written, so
// that the page can mark it; what is more than a path is left alone.
func TestThePageKnowsWhatARuleReads(t *testing.T) {
	const yaml = `name: x
metrics:
- name: "a"
  expression: .queue["the depth"] / 1024  # KiB
- expression: '.value.cpu'
  name: b
  items: |
    .servers | to_entries[]
  labels:
  - {name: server, expression: .key}
- name: c
  expression: "[.rooms[].celsius] | add"
- name: d
  expression: 1
  labels:
    - name: state
      expression: .state
- name: e
  items: .a[] | select(.up)
  expression: .n
- name: f
  expression: .rooms[1].celsius // 0
`
	quoted, _ := json.Marshal(yaml)
	pickScript(t, "pickRead("+string(quoted)+", pickTree()).map((rule) => [rule.name, rule.path])",
		`[["a",["queue","the depth"]],["b",["servers",null,"cpu"]],["c",null],["d",["state"]],["e",null],["f",["rooms",1,"celsius"]]]`)
}

// Several values added at once have a name each and labels that tell their
// series apart, and a name another metric has is not taken.
func TestSeveralPicksHaveNamesOfTheirOwn(t *testing.T) {
	pickScript(t, `(() => {
  const root = pickTree({ a: { x: { y: { cpu: 1 } } }, b: { x: { y: { cpu: 2 } } }, by_total: { requests_total: { "200": 1 } }, disks: [{ host: "a", device: "sda", used: 1 }, { host: "a", device: "sdb", used: 2 }, { host: "b", device: "sda", used: 3 }] });
  const first = pickDefault(root, ["a", "x", "y", "cpu"], []), second = pickDefault(root, ["b", "x", "y", "cpu"], [], [first.name]);
  const again = pickDefault(root, ["a", "x", "y", "cpu"], pickRead("metrics:\n  - name: x_y_cpu\n    expression: .a.x.y.cpu\n", root));
  const code = pickDefault(root, ["by_total", "requests_total", "200"], []), disk = pickDefault(root, ["disks", 0, "used"], []);
  return [first.name, second.name, again.name, code.type, disk.labels.filter((label) => label.chosen).map((label) => label.name)];
})()`, `["x_y_cpu","b_x_y_cpu","x_y_cpu","counter",["host","device"]]`)
}

// Entries with nothing to tell them apart by, as a list of numbers, are not
// offered as series alike: the one picked is offered alone.
func TestAnEntryNothingTellsApartIsOfferedAlone(t *testing.T) {
	pickScript(t, `(() => {
  const root = pickTree({ site: "sofia", load: [0.5, 0.6], disks: [{ used: 1 }, { used: 2 }], hosts: [{ name: "a", up: 1 }, { name: "b", up: 0 }] });
  return [["load", 1], ["disks", 0, "used"], ["hosts", 0, "up"]].map((path) => { const first = pickDefault(root, path, []); return root.shown(path, first.levels.filter((level) => level.every)); });
})()`, `[".load[1]",".disks[0].used",".hosts[].up"]`)
}

// The last step writes the collector's name and path into the YAML, leaving
// the rest of it, and copies it as a file of collectors, which loads.
func TestTheNameAndPathAreWrittenIntoTheYAML(t *testing.T) {
	const set = `((yaml) => pickSet(pickSet(yaml, "", "name", "shop"), "request", "path", "/status"))`
	for yaml, want := range map[string]string{
		"# mine\nname: a # old\nrequest:\n  type: http\n  timeout: 5s\n": "# mine\nname: shop\nrequest:\n  type: http\n  path: /status\n  timeout: 5s\n",
		"request:\n    path: '/a'\n    type: http\nname: a\n":            "request:\n    path: /status\n    type: http\nname: shop\n",
		"- name: a\n  request:\n    type: http\n":                        "- name: shop\n  request:\n    type: http\n    path: /status\n",
		"name: a\nrequest: {type: http}\n":                               "name: shop\nrequest: {type: http}\n",
	} {
		from, _ := json.Marshal(yaml)
		to, _ := json.Marshal(want)
		pickScript(t, set+"("+string(from)+")", string(to))
	}
	pickScript(t, `[pickGet("name: a\nrequest:\n  type: http\n", "request", "path"), pickGet("name: a\nrequest: {}\n", "request", "path"), pickSet("name: a\nrequest:\n  path: /b\n  type: http\n", "request", "path", "")]`,
		`["",null,"name: a\nrequest:\n  type: http\n"]`)

	yaml, _ := json.Marshal("---\n# mine\n" + debugExample + "...\n")
	file := runDebugLib(t, pageParts["pickLib"]+"\nprocess.stdout.write(pickFile("+string(yaml)+"));")
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil || len(cfg.Collectors) != 1 || cfg.Collectors[0].Name != "example" {
		t.Errorf("%v\n%s", err, file)
	}
}

// Pick values is there with debugging on, hidden for a configured collector,
// and nothing of it with debugging off.
func TestPickValuesIsThePlaygroundsAlone(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	const views = `<div class="modes" id="body-views" role="radiogroup" aria-label="Show the body as"`
	requireContains(t, getPage(t, server, "/collectors?playground=1"), views+">", `id="pick-form"`, `id="pick-list-form"`, `id="pick-finish"`, `id="pick-answer"`)
	requireContains(t, getPage(t, server, "/collectors?collector=rooms"), views+" hidden>")
	server.SetDebug(DebugOff)
	page := getPage(t, server, "/collectors?collector=rooms")
	for _, tool := range []string{"pick-form", "pickRule", ".pick-tree"} {
		if strings.Contains(page, tool) {
			t.Errorf("the page has %q with debugging off", tool)
		}
	}
}
