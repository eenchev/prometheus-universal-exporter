package transform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The hand-over to a worker, with real workers: the inputs below are the
// responses its tests give a script, as their decoders read them.

// handoverInput is a response as its decoder read it.
type handoverInput struct {
	name     string
	decoded  *decode.Decoded
	response *fetch.HTTPResponse
}

// handoverDecoded is body as the named decoder reads it.
func handoverDecoded(t *testing.T, kind, contentType, body string) handoverInput {
	t.Helper()
	c := &model.Collector{Name: "handover", Request: model.RequestConfig{Type: fetch.RequestTypeHTTP}, Decoder: model.DecoderConfig{Type: kind}, Transform: model.TransformConfig{Type: "python"}}
	r := &fetch.HTTPResponse{StatusCode: 200, Target: "http://user:secret@target.example:8080/api?q=1", Body: []byte(body), Headers: http.Header{"Content-Type": {contentType}, "X-Mode": {"a", "b"}}}
	d, err := decode.Decode(r, c)
	if err != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	return handoverInput{name: kind, decoded: d, response: r}
}

// handoverInputs is a response of each decoder, each holding what the
// hand-over could get wrong: numbers of every form, keys out of order and
// written twice, text that is not UTF-8, and what JSON has no form for.
func handoverInputs(t *testing.T) []handoverInput {
	t.Helper()
	inputs := []handoverInput{
		handoverDecoded(t, "json", "application/json", `{"zeta": 1, "alpha": {"b": [1, 2.0, 2.5, 1e21, 1e-7, -0.0, 1e400, 123456789012345678901234567890, `+strings.Repeat("7", 5000)+`], "a": null, "B": true},
			"twice": 1, "twice": {"kept": "the later"}, "text": "quote \" backslash \\ <tag> & line\nbreak", "bytes": "caf`+"\xe9 \xff"+`", "empty": [{}, [], ""], "id": 1500000000000000001, "ratio": 0.30000000000000004}`),
		handoverDecoded(t, "json", "application/json", `[{"id": "a", "value": 1}, {"id": "b", "value": 2.5}]`),
		handoverDecoded(t, "yaml", "application/yaml", "when: 2024-06-01\nnan: .nan\ninf: .inf\nminus: -.inf\nlist: [1, 2.0, three, ~, true]\nnested:\n  z: 1\n  a: {k: v}\nbig: 123456789012345678901234567890\n"),
		handoverDecoded(t, "xml", "application/xml", `<?xml version="1.0"?><items><item id="a">1 &amp; 2</item><item id="b">3</item></items>`),
		handoverDecoded(t, "html", "text/html", "<!DOCTYPE html><html><body><table><tr><td>caf\xc3\xa9</td><td>1</td></tr></table></body></html>"),
		handoverDecoded(t, "csv", "text/csv", "id,region,value\na,eu,1\nb,us,\n\"c,d\",\"line\nbreak\",2.5\n"),
		handoverDecoded(t, "prometheus", "text/plain; version=0.0.4", "# HELP up Whether it is up.\n# TYPE up gauge\nup{job=\"a\"} 1 1700000000000\nup{job=\"b\"} NaN\n# TYPE lat histogram\nlat_bucket{le=\"0.5\"} 2\nlat_bucket{le=\"+Inf\"} 3\nlat_sum 1.5\nlat_count 3\n# TYPE q summary\nq{quantile=\"0.5\"} 0.25\nq_sum 2\nq_count 4\nplain 7\n"),
		handoverDecoded(t, "text", "text/plain", "Worker a CPU: 12%\nWorker b CPU: 34%\n\x00 and \xff\n"),
		handoverDecoded(t, "graphite", fetch.GraphiteContentType, fmt.Sprintf("servers.web01.cpu 0.5 %d\nservers.web02.cpu 0.25 %d\n", time.Now().Unix(), time.Now().Unix())),
	}
	headerless := &model.Collector{Name: "handover", Decoder: model.DecoderConfig{Type: "csv"}}
	no := false
	headerless.Decoder.CSV.Header = &no
	r := &fetch.HTTPResponse{NoStatus: true, Body: []byte("a,1\nb,2\n")}
	d, err := decode.Decode(r, headerless)
	if err != nil {
		t.Fatal(err)
	}
	return append(inputs, handoverInput{name: "csv without a header, from a file", decoded: d, response: r})
}

// A script that says what it was given: every value of data by its path,
// its type and its repr, in the order a script meets them, and the response,
// the target and the collector.
const handoverWalk = `
def walk(v, path):
    if isinstance(v, dict):
        for k in v:
            walk(v[k], path + "." + repr(k))
    elif isinstance(v, (list, tuple)):
        for i, x in enumerate(v):
            walk(x, path + "[%d]" % i)
    else:
        metric("leaf", value=len(metrics), labels={"path": path, "type": type(v).__name__, "repr": repr(v)[:300]})
walk(data, "data")
metric("response", value=len(response.text), labels={
    "status": repr(response.status_code), "headers": repr(list((response.headers or {}).items())),
    "one_string": str(response.text is response.body), "data_is_body": str(data is response.body),
    "target": target, "collector": collector, "content_type": repr(response.header("content-type")), "mode": repr(response.header("X-MODE", "none"))})
`

// A worker writes an answer that is plain — the metrics metric(...) made,
// the data a pre-script left, of lists, dicts, text and finite numbers —
// without walking it through wire, and an answer that is not, one with a
// NaN, through wire as before. The script counts the calls of wire by
// putting a counter in its place, in the worker's own module, and says in
// its next run how many the answer before took: walking every answer, the
// worker made 37,000 calls for five thousand metrics, which cost more than
// the script.
func TestPythonWorkerWalksOnlyAnswersThatNeedIt(t *testing.T) {
	requirePython(t)
	c := workerCollector("walks", `
import __main__
if not hasattr(__main__, "wire_calls"):
    __main__.wire_calls = 0
    walk = __main__.wire
    def counting(v):
        __main__.wire_calls += 1
        return walk(v)
    __main__.wire = counting
metric("wire_calls", value=__main__.wire_calls)
__main__.wire_calls = 0
for i in range(100):
    metric("m", value=float(data) if i == 99 else i, labels={"i": i, "mod": str(i % 7)})
`)
	calls := func(value string) float64 {
		t.Helper()
		r := &fetch.HTTPResponse{StatusCode: 200, Body: []byte(value), Headers: http.Header{}}
		set, err := executePython(context.Background(), "python3", c.Transform.Script, &decode.Decoded{Kind: "text", Data: value, Raw: r.Body}, r, c)
		if err != nil || len(set.Metrics) != 101 {
			t.Fatalf("%v, %v", set, err)
		}
		return workerMetricValue(t, set, "wire_calls")
	}
	calls("1")
	if after := calls("nan"); after != 0 {
		t.Fatalf("a plain answer of 101 metrics, and the line that says its request was taken, took %v calls of wire, want none", after)
	}
	if after := calls("1"); after < 800 {
		t.Fatalf("an answer with a NaN took %v calls of wire, want one for each of its values, some 800", after)
	}
	if after := calls("1"); after != 0 {
		t.Fatalf("the plain answer after it took %v calls of wire, want none", after)
	}
	if PythonWorkers().Snapshot(c.Name).Starts != 1 {
		t.Fatal("the runs were not one worker's")
	}
}

// metric(...) asks label_text for the text of a label that is not a string,
// and takes one that is as it is, which is what label_text returns for it:
// the script counts the calls by putting a counter in its place. Asking for
// every label made a third of what a call of metric(...) costs. The label
// given as the empty string is one of those taken as it is, and is left off
// the series where the answer is read (scriptemptylabel_test.go).
func TestPythonMetricTakesAStringLabelAsItIs(t *testing.T) {
	requirePython(t)
	c := workerCollector("labels", `
import __main__
asked = []
text = __main__.label_text
def counting(name, v):
    asked.append(name)
    return text(name, v)
__main__.label_text = counting
try:
    class Text(str): pass
    metric("m", value=1, labels={"a": "x", "b": 5, "c": None, "d": True, "e": Text("sub"), "f": "", 7: "seven", "g": 0.5})
finally:
    __main__.label_text = text
metric("asked", value=len(asked), labels={"names": ",".join(sorted(map(str, asked)))})
`)
	set, err := runWorkerScript(t, c)
	if err != nil || len(set.Metrics) != 2 {
		t.Fatalf("%v, %v", set, err)
	}
	want := map[string]string{"a": "x", "b": "5", "d": "true", "e": "sub", "7": "seven", "g": "0.5"}
	if got := set.Metrics[0].Labels; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("labels %v, want %v", got, want)
	}
	if asked := set.Metrics[1]; asked.Value != 5 || asked.Labels["names"] != "b,c,d,e,g" {
		t.Fatalf("label_text was asked for %v labels, %q, want the 5 that are no plain string: b,c,d,e,g", asked.Value, asked.Labels["names"])
	}
}

// limits.max_output_bytes takes an answer exactly as long as the limit and
// ends the run of one a byte longer with the output limit's error: the
// answer's length is measured as the worker writes it.
func TestAPythonAnswerOfTheOutputLimitIsTakenAndOneByteMoreIsNot(t *testing.T) {
	requirePython(t)
	pool := newPythonPool()
	t.Cleanup(pool.shutdown)
	input := handoverInputs(t)[1]
	c := &model.Collector{Name: "handover"}
	for _, script := range []string{
		`for i in range(40): metric("m", value=i, labels={"i": i})`,
		`print("x" * 6000); metrics.extend({"name": "m", "value": float("nan"), "junk": (i, [i])} for i in range(30))`,
	} {
		request, err := pythonRequest("metrics", script, input.decoded, input.response, c)
		if err != nil {
			t.Fatal(err)
		}
		whole, _, err := pool.run(context.Background(), pythonSpec{Path: "python3", Collector: c.Name, MaxOutput: 1 << 24, Scripts: "whole"}, request, time.Minute)
		if err != nil || len(whole) < 1000 {
			t.Fatalf("an answer of %d bytes: %v", len(whole), err)
		}
		for _, limit := range []int{len(whole), len(whole) - 1} {
			spec := pythonSpec{Path: "python3", Collector: c.Name, MaxOutput: limit, Scripts: fmt.Sprintf("limit %d of %d", limit, len(whole))}
			line, _, err := pool.run(context.Background(), spec, request, time.Minute)
			if errors.Is(err, errPythonOutputTooLarge) != (limit < len(whole)) {
				t.Fatalf("an answer of %d bytes under a limit of %d: %v (%.100s)", len(whole), limit, err, line)
			}
		}
	}
}
