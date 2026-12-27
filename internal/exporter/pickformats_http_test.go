//go:build !select_request_types || request_type_http

package exporter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The rules that Pick values writes for the answers that are not JSON
// (pages/pick-formats.js), made under Node of what the exporter decoded and
// run as the page runs them.

// pickSourceScript makes the source that the page would of the decoded
// answer, and the paths of the values it offers.
const pickSourceScript = `
const sourceOf = (decoded, transform) => decoded.table ? pickTable(decoded.table.columns, decoded.table.rows) : decoded.markup ? pickMarkup(decoded.markup, decoded.decoder === "html", transform) : decoded.text !== undefined ? pickText(decoded.text) : pickTree(decoded.document);
const pathsOf = (source) => {
  if (source.kind === "table") return source.rows.flatMap((row, i) => row.map((cell, j) => [i, j])).filter((path) => pickReads(source.at(path)) !== "");
  if (source.kind === "markup") return source.root.all.flatMap((element) => ["", ...element.attributes.map(([name]) => name)].filter((name) => source.offers(element, name)).map((name) => [element.id, name]));
  if (source.kind === "text") return source.words.flatMap((words, line) => words.map((word, i) => i).filter((i) => source.offers(line, i)).map((i) => [line, words[i].start + words[i].before.length]));
  const paths = [], walk = (value, path) => {
    if (value !== null && typeof value === "object") for (const [key, inner] of Object.entries(value)) walk(inner, [...path, Array.isArray(value) ? Number(key) : key]);
    else if (pickReads(value) !== "") paths.push(path);
  };
  walk(source.root, []);
  return paths;
};
`

// eachPick is what the page makes of each value of an answer: as it offers
// it first (chosen 0), and with each choice of its levels.
type eachPick struct {
	pickedRule
	Path   string `json:"path"`
	Shown  string `json:"shown"`
	Known  bool   `json:"known"`
	Marked bool   `json:"marked"`
	Chosen int    `json:"chosen"`
}

func eachPickOf(t *testing.T, body, contentType string) (string, []eachPick) {
	t.Helper()
	const written = "name: picked\nrequest:\n  type: http\n"
	quoted, _ := json.Marshal([]string{written, body})
	yaml := runDebugLib(t, pageParts["pickLib"]+"\nconst [yaml, body] = "+string(quoted)+";\nprocess.stdout.write(pickAsFormat(yaml, "+contentType+"));")
	decoded, err := decodeToPick(debugDecodeRequest{Collector: yaml, Body: body})
	if err != nil {
		t.Fatalf("%v\n%s", err, yaml)
	}
	data, err := json.Marshal([]any{yaml, decoded})
	if err != nil {
		t.Fatal(err)
	}
	out := runDebugLib(t, pageParts["pickLib"]+pickSourceScript+`
const [yaml, decoded] = `+string(data)+`, source = sourceOf(decoded, /transform:\n *type: (\w+)/.exec(yaml)[1]);
const out = [];
for (const path of pathsOf(source)) for (let chosen = 0; chosen < 2 ** source.levels(path).length; chosen++) {
  const first = pickDefault(source, path, []);
  first.levels.forEach((level, i) => { if (chosen >> i & 1) level.every = !level.every; });
  const every = first.levels.filter((level) => level.every), labels = pickTellApart(source, path, every, source.labels(path, every, first.reads === "text"));
  const name = source.name(path, every, first.reads, false), rule = source.rule(path, { every, labels: chosen ? labels : labels.filter((label) => label.chosen), name, type: "gauge", description: "Read" });
  const all = pickInsert(yaml, rule.lines).yaml, [read] = pickRead(all, source);
  out.push({ yaml: all, rule: rule.lines.join("\n"), samples: rule.samples.map((sample) => ({ name, labels: sample.labels, value: sample.value })), missing: rule.missing, unread: rule.unread, same: rule.same, path: JSON.stringify(path) + " " + source.at(path), shown: source.shown(path, every), chosen,
    known: read.path !== null, marked: read.path !== null && source.fits(read.path, path) && source.fits(source.pattern(path, every), path) });
}
process.stdout.write(JSON.stringify(out));`)
	var picks []eachPick
	if err := json.Unmarshal([]byte(out), &picks); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return yaml, picks
}

// requirePickedOf runs the rule of each value of body, and requires what the
// page showed of it. It returns the first series of each as first offered.
func requirePickedOf(t *testing.T, body, format string) []string {
	t.Helper()
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	yaml, picks := eachPickOf(t, body, format)
	if len(picks) == 0 {
		t.Fatalf("no value to pick, with\n%s", yaml)
	}
	var shown []string
	for _, pick := range picks {
		if !pick.Known || !pick.Marked {
			t.Errorf("%s: the page does not know what its rule reads (%v, %v):\n%s", pick.Path, pick.Known, pick.Marked, pick.Rule)
		}
		if pick.Chosen == 0 {
			texts := seriesTexts(pick.Samples)
			if len(texts) == 0 {
				t.Fatalf("%s: what is offered first has no series:\n%s", pick.Path, pick.Rule)
			}
			shown = append(shown, texts[0]+fmt.Sprintf(" of %d", len(texts)))
		}
		if pick.Same {
			if pick.Chosen == 0 {
				t.Errorf("%s: what is offered first has two series alike:\n%s", pick.Path, pick.Rule)
			}
			continue
		}
		answer := postRun(t, server, pasted(pick.YAML, body), http.StatusOK)
		if !answer.OK {
			t.Fatalf("%s: %s %s\n%s", pick.Path, answer.Error, answer.Verdict, pick.YAML)
		}
		if got, want := seriesTexts(pageSamples(t, answer.Series)), seriesTexts(pick.Samples); !slices.Equal(got, want) {
			t.Errorf("%s: the run gives\n%s\nand the page showed\n%s\nof\n%s", pick.Path, strings.Join(got, "\n"), strings.Join(want, "\n"), pick.Rule)
		}
	}
	if t.Failed() || testing.Verbose() {
		t.Logf("%s\n%s", yaml, strings.Join(shown, "\n"))
	}
	return shown
}

func TestAPickOfEachFormatIsTheSeriesThePageShows(t *testing.T) {
	for name, tc := range pickedAnswers {
		t.Run(name, func(t *testing.T) {
			shown := requirePickedOf(t, tc.body, tc.format)
			for _, want := range tc.want {
				if !slices.Contains(shown, want) {
					t.Errorf("nothing picked is first offered as %s but as\n%s", want, strings.Join(shown, "\n"))
				}
			}
		})
	}
}

// Each format but JSON has the playground's example written in it, which a
// choice of the format shows, with the same temperature to pick.
func TestTheExampleOfEachFormatCanBePicked(t *testing.T) {
	var examples map[string]string
	if err := json.Unmarshal([]byte(runDebugLib(t, pageParts["pickLib"]+`process.stdout.write(JSON.stringify(Object.fromEntries(Object.keys(pickFormats).filter((name) => name !== "json").map((name) => [name, pickExamples[name]]))));`)), &examples); err != nil {
		t.Fatal(err)
	}
	for format, body := range examples {
		t.Run(format, func(t *testing.T) {
			if format == "prometheus" {
				if answer := postRun(t, debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}}), pasted("name: x\nrequest: {type: http}\ndecoder: {type: prometheus}\ntransform: {type: prometheus}\n", body), http.StatusOK); !strings.Contains(answer.Series, body) {
					t.Errorf("%s\nwant\n%s", answer.Series, body)
				}
				return
			}
			want := `celsius{"room":"attic"} 17 of 2`
			if format == "ini" {
				want = "attic_celsius 17 of 1" // its sections have names of their own
			}
			if shown := requirePickedOf(t, body, `{ format: "`+format+`" }`); !slices.ContainsFunc(shown, func(one string) bool { return strings.HasSuffix(one, want) }) {
				t.Errorf("no temperature by room is offered first:\n%s", strings.Join(shown, "\n"))
			}
		})
	}
}

// pickedAnswers are answers of each format, the format as the page's
// pickDetect or a choice gives it, and some of what their values are first
// offered as: the first series, and how many there are.
var pickedAnswers = map[string]struct {
	body, format string
	want         []string
}{
	"yaml":                 {body: "rooms:\n  - name: kitchen\n    celsius: 21.5\n  - name: attic\n    celsius: 17\n", format: `pickDetect(body)`, want: []string{`room_celsius{"room":"attic"} 17 of 2`}},
	"ndjson":               {body: "{\"host\": \"a\", \"up\": true}\n{\"host\": \"b\", \"up\": false}\n", format: `pickDetect(body)`, want: []string{`up{"host":"a"} 1 of 2`}},
	"csv":                  {body: "sku,warehouse,In stock,updated,state\nA-1,sofia,12,2026-10-03,ok\nA-1,berlin,,2026-10-04,\"low, soon\"\nB-2,sofia,n/a,2026-10-03,ok\n", format: `pickDetect(body)`},
	"csv without a header": {body: "sofia;12\nberlin;7.5\n", format: `pickDetect(body)`},
	"xml": {body: `<?xml version="1.0"?>
<payments at="2026-10-03T09:00:00Z"><gateway name="stripe" region="eu"><latency unit="ms">120</latency><status>up</status><total>7</total></gateway>
<gateway name="it's &quot;x&quot;" region="us"><latency unit="ms">340</latency><status>degraded</status></gateway><queue>5</queue></payments>`, format: `pickDetect(body)`},
	"csv with line breaks and blanks": {body: "\"Room\nname\",\"Temp\n(C)\"\nkitchen,21.5\n attic ,17\n", format: `pickDetect(body)`, want: []string{`temp_c{"room_name":" attic "} 17 of 2`}},
	"xml with odd names and blanks":   {body: "<a><température é='2'>1</température><c·d>3</c·d><i><name>p\u00a0q</name><v>1</v></i><i><name>\n r  s\n</name><v>2\u00a0</v></i></a>", format: `pickDetect(body)`},
	"html with odd names and blanks":  {body: pickedOddHTML, format: `pickDetect(body)`, want: []string{"users 42 of 1"}},
	"html with odd names, css":        {body: pickedOddHTML, format: `{ format: "html-css" }`},
	"text with no-break spaces":       {body: "Temp:\u00a021.5\u00a0°C\nLoad 5\u00a0% busy\nPrix: 1\u202f234 kB\nx\u2003y 5\n C:\\\\S [ \\t] 5\u00a0q\n", format: `{ format: "text" }`, want: []string{"temp 21.5 of 1"}},
	"xml with namespaces":             {body: `<m:multistatus xmlns:m="DAV:" xmlns="urn:x"><m:response><m:href>/a</m:href><size>5</size></m:response><m:response><m:href>/b</m:href><size>7</size></m:response></m:multistatus>`, format: `pickDetect(body)`},
	"html":                            {body: pickedHTML, format: `pickDetect(body)`},
	"html, css":                       {body: pickedHTML, format: `{ format: "html-css" }`},
	"text":                            {body: pickedTextBody, format: `{ format: "text" }`},
	"a log":                           {body: "09:00:01 level=info path=/cart status=200 took=13ms\n09:00:02 level=warn path=/pay status=500 took=1200ms\n09:00:05 level=info path=/x status=200 took=9.5ms\n", format: `{ format: "text" }`},
	"a table in text":                 {body: "Filesystem     1K-blocks      Used Use% Mounted\n/dev/sda1      102400  51200  50% /\n/dev/sdb1       20480   1024   5% /data\n", format: `{ format: "text" }`},
	"ini":                             {body: "[main]\nworkers = 5\n[cache]\nsize = 12\n", format: `pickDetect(body)`},
	"an object some entries lack":     {body: `[{"n":"a","v":{"x1":1,"x2":3}},{"n":"b"},{"n":"c","v":{"x1":2,"x2":5}},{"n":"d","v":7}]`, format: `{ format: "json" }`},
	"a list of odd entries":           {body: `[{"v":1},null,{"v":"n/a"},5,{"v":""},{"v":true},{"v":[1]},{"v":{"w":{"x":3}}},"v",[9,{"v":4}],{"v":[[2,6],{"x":5}]},["up",["on"]],"éa",["🙂"],""]`, format: `{ format: "json" }`},
	"a list after its page":           {body: `[{"page":1,"pages":1},[{"country":"BG","value":5},{"country":"DE","value":7}]]`, format: `{ format: "json" }`, want: []string{`value{"country":"BG"} 5 of 2`}},
	"a label that is a list in one":   {body: `[{"n":"a","v":1},{"n":["x"],"v":2},{"n":{"y":3},"v":4}]`, format: `{ format: "json" }`, want: []string{`v{"n":"a"} 1 of 1`}},
	"yaml with infinity":              {body: "limits:\n  - {name: a, max: .inf, used: 5}\n  - {name: b, max: 7, used: .nan}\n  - {name: c, max: -.inf, used: 6}\n", format: `{ format: "yaml" }`, want: []string{`limit_max{"limit":"a"} +Inf of 3`, `limit_used{"limit":"a"} 5 of 3`}},
	"toml with infinity":              {body: "n = 5\nmost = inf\n[a]\nleast = -inf\nl = [nan]\n", format: `{ format: "toml" }`, want: []string{"n 5 of 1"}},
	"csv with NaN":                    {body: "n,v\na,NaN\nb,2\nc,-inf\nd,infinity\n", format: `pickDetect(body)`, want: []string{`v{"n":"a"} NaN of 4`}},
	"text with NaN":                   {body: "load: NaN\nused: +Inf\n", format: `{ format: "text" }`, want: []string{"load NaN of 1"}},
	"logfmt":                          {body: "host=a load=0.5\nhost=b load=0.7\n", format: `pickDetect(body)`},
}

const pickedHTML = `<!doctype html><html><head><title>Status</title><style>p{}</style></head><body><div id="app"><h1>Rooms</h1>
<table id="rooms"><thead><tr><th>Room</th><th>Temp &deg;C</th><th>State</th></tr></thead><tbody>
<tr><td>Kitchen</td><td>21.5</td><td><span class="badge ok">fine</span></td></tr><tr class="odd"><td>Attic</td><td> 17 </td><td><span class="badge bad">cold  now</span></td></tr></tbody></table>
<dl><dt>Users</dt><dd>42</dd><dt>Queue depth</dt><dd>7</dd></dl>
<div class="card"><span class="name">web-1</span><b class="load">0.5</b></div><div class="card"><span class="name">web-2</span><b class="load">0.7</b></div>
<table><tr><th>Uptime</th><td>99</td></tr><tr><th>Errors</th><td>3</td></tr></table>
<ul class="disks"><li data-name="sda">10</li><li data-name="sdb">20</li></ul>
<p>Total: <strong>1234</strong> <time datetime="2026-10-03T09:00:00Z">today</time></p><div><div>5</div><div>6</div></div></div><script>var x = 5;</script></body></html>`

// pickedOddHTML has values of attributes and texts with blanks in them, line
// breaks around texts, no-break spaces, and names that no expression writes.
const pickedOddHTML = `<div><p title="CPU load">5</p><p title="a]b > c">6</p><p id="1a">7</p></div>
<dl><dt>
 Users
</dt><dd>42</dd><dt>Queue&nbsp;depth </dt><dd>7</dd></dl>
<table><tr><td>CPU&nbsp;load</td><td>5</td></tr><tr><td>Memory</td><td>6</td></tr></table>
<o:p>8</o:p><ul><li data-a:b="q">10</li><li data-a:b="w">20</li></ul>`

const pickedTextBody = `Active connections: 291
server accepts handled requests
 16630948 16630948 31070465
Reading: 6 Writing: 179 Waiting: 106
status: ok
kitchen 21.5 C
attic 17 C
load average: 0.52, 0.58, 0.59
7
used 85% of $1200 (a+b)
`

// The rows of a sql collector, pasted as JSON, are a table to its csv rules,
// and a tree to its jq rules.
func TestAPickedColumnOfSQLRowsIsTheSeriesThePageShows(t *testing.T) {
	const body = `[{"queue": "mail", "waiting": 7, "paused": false, "oldest": "2026-10-03T09:00:00Z"}, {"queue": "sms", "waiting": null, "paused": true}]`
	quoted, _ := json.Marshal(body)
	pickScript(t, `[pickRows(`+string(quoted)+`), pickRows("[]"), pickRows("5")].map((table) => table && [table.columns, table.rows])`,
		`[[["queue","waiting","paused","oldest"],[["mail","7","0","2026-10-03T09:00:00Z"],["sms","","1",""]]],null,null]`)
	pickScript(t, `(() => { const table = pickRows(`+string(quoted)+`), first = pickDefault(table, [0, 1], []); return table.rule([0, 1], { every: [], labels: first.labels.filter((label) => label.chosen), name: first.name, type: first.type, description: "" }).lines; })()`,
		`["- name: waiting","  type: gauge","  expression: waiting","  required: false","  labels:","    - name: queue","      expression: queue"]`)
}

// What a pasted answer looks to be: the page writes it into a collector that
// has no rules yet.
func TestThePageKnowsAPastedFormat(t *testing.T) {
	for body, want := range map[string]string{
		`{"a": 1}`:                               "json",
		"{\"a\": 1}\n{\"a\": 2}\n":               "ndjson",
		"<?xml version=\"1.0\"?><a/>":            "xml",
		"<rss><a>1</a></rss>":                    "xml",
		"<!DOCTYPE html>\n<html></html>":         "html",
		"<table><tr><td>1</td></tr></table>":     "html",
		"# TYPE up gauge\nup 1\n":                "prometheus",
		"up{job=\"a\"} 1\nup{job=\"b\"} 0\n":     "prometheus",
		"a,b\nx,1\n":                             "csv",
		"x;1;2\ny;3;4\n":                         "csv",
		"level=info took=5\nlevel=warn took=7\n": "logfmt",
		"[main]\nsize = 5\n":                     "ini",
		"[main]\nname = \"x\"\nsize = 5\n":       "toml",
		"rooms:\n  - name: a\n    n: 5\n":        "yaml",
		"Users: 5\nQueue: 7\n":                   "yaml",
		"event: x\ndata: {\"a\": 1}\n":           "sse",
		"Active connections: 291\nserver accepts handled requests\n 1 1 3\n": "text",
		"\"a\nb\",c\nx,1\n":        "csv",
		"Hello, world\nBye, all\n": "text",
		"42":                       "text",
	} {
		quoted, _ := json.Marshal(body)
		pickScript(t, "pickDetect("+string(quoted)+").format", `"`+want+`"`)
	}
}

// A format chosen replaces what the one before it needed, and leaves the rest
// of the collector.
func TestAFormatIsWrittenIntoTheCollector(t *testing.T) {
	const yaml = "# mine\nname: a\nrequest:\n  type: http\ntransform:\n  pre_script: x\n  type: jq\nmetrics:\n"
	quoted, _ := json.Marshal(yaml)
	const csv = "# mine\nname: a\nrequest:\n  type: http\ndecoder:\n  type: csv\n  csv:\n    delimiter: \";\"\n    header: false\ntransform:\n  pre_script: x\n  type: csv\nmetrics:\n"
	want, _ := json.Marshal([]string{csv, strings.Replace(yaml, "transform:", "decoder:\n  type: json\ntransform:", 1)})
	pickScript(t, `(() => { const csv = pickAsFormat(`+string(quoted)+`, { format: "csv", delimiter: ";", header: false }); return [csv, pickAsFormat(csv, { format: "json" })]; })()`, string(want))
	// Blocks written on one line, or with a comment before their type, and
	// settings that only the format before took.
	flow, _ := json.Marshal("name: a\ndecoder: {type: csv, csv: {delimiter: \";\"}, charset: latin1} # one line\ntransform:\n  # mine\n  type: xpath\n  namespaces:\n    a: urn:a\nmetrics:\n")
	asJSON, _ := json.Marshal("name: a\ndecoder:\n  type: json\n  charset: latin1\ntransform:\n  # mine\n  type: jq\nmetrics:\n")
	pickScript(t, `pickAsFormat(`+string(flow)+`, { format: "json" })`, string(asJSON))
	pickScript(t, `[["jq", ""], ["yq", "yaml"], ["xpath", "html"], ["css", ""], ["regex", ""], ["python", ""], ["jq", "protobuf"]].map(([transform, decoder]) => pickFormatOf(transform, decoder))`, `["json","yaml","html","html-css","text","",""]`)
}
