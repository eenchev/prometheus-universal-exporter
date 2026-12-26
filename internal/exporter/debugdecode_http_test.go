//go:build !select_request_types || request_type_http

package exporter

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// /debug/decode, which Pick values posts a body to that the page does not
// read itself (debugdecode.go).

func decodeRequest(t *testing.T, asked map[string]string) *http.Request {
	t.Helper()
	body, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, debugDecodePath, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Debug-Run", "decode")
	return r
}

func TestADecodeAnswersWhatTheCollectorsDecoderReads(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	for _, test := range []struct{ name, collector, contentType, body, want string }{
		{"yaml", "decoder: {type: yaml}\ntransform: {type: jq}", "", "a: 1\nb: [x]\n", `{"decoder":"yaml","document":{"a":1,"b":["x"]}}`},
		{"by its content type", "transform: {type: jq}", "application/x-ndjson", "{\"a\":1}\n{\"a\":2}\n", `{"decoder":"ndjson","document":[{"a":1},{"a":2}]}`},
		{"csv in the header's order", "transform: {type: csv}", "", "z,a\n1,2\n", `{"decoder":"csv","table":{"columns":["z","a"],"rows":[["1","2"]]}}`},
		{"csv with no header", "response: {csv: {header: false, delimiter: \";\"}}\ntransform: {type: csv}", "", "z;1\n", `{"decoder":"csv","table":{"columns":["1","2"],"rows":[["z","1"]]}}`},
		{"xml by the collector's prefixes", "response: {namespaces: {n: \"urn:a\"}}\ndecoder: {type: xml}\ntransform: {type: xpath}", "", `<x:up xmlns:x="urn:a" id="1">2<!-- no value --></x:up>`, `{"decoder":"xml","markup":[["n:up",[["id","1"]],["2"]]]}`},
		{"a script is no value of a page", "decoder: {type: html}\ntransform: {type: css}", "", "<p>1</p><script>2</script>", `{"decoder":"html","markup":[["html",[],[["head",[],[]],["body",[],[["p",[],["1"]],["script",[],[]]]]]]]}`},
		{"rules that are not finished", "decoder: {type: yaml}\ntransform: {type: jq}\nmetrics:\n  - name:", "", "a: 1", `{"decoder":"yaml","document":{"a":1}}`},
	} {
		recorder := serve(server, decodeRequest(t, map[string]string{"collector": test.collector, "body": test.body, "content_type": test.contentType}))
		if got := strings.TrimSpace(recorder.Body.String()); recorder.Code != http.StatusOK || compactJSON(t, got) != test.want {
			t.Errorf("%s: %d %s\nwant %s", test.name, recorder.Code, got, test.want)
		}
	}
}

func compactJSON(t *testing.T, text string) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, []byte(text)); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return out.String()
}

func TestADecodeIsRefused(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	yaml := map[string]string{"collector": "decoder: {type: yaml}", "body": "a: 1"}
	for _, test := range []struct {
		name  string
		asked map[string]string
		edit  func(*http.Request)
		code  int
		want  string
	}{
		{"another method", yaml, func(r *http.Request) { r.Method = http.MethodGet }, http.StatusMethodNotAllowed, "use POST"},
		{"no header of the page", yaml, func(r *http.Request) { r.Header.Del("X-Debug-Run") }, http.StatusForbidden, "X-Debug-Run"},
		{"another site", yaml, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden, "another site"},
		{"a form", yaml, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType, "application/json"},
		{"a field it does not know", map[string]string{"target": "http://127.0.0.1"}, nil, http.StatusBadRequest, "target"},
		{"a body too long", map[string]string{"body": strings.Repeat("a", debugMaxBodyBytes+1)}, nil, http.StatusRequestEntityTooLarge, "at most"},
		{"a body the decoder does not read", map[string]string{"collector": "decoder: {type: xml}", "body": "no"}, nil, http.StatusUnprocessableEntity, "XML"},
		{"bytes", map[string]string{"collector": "decoder: {type: protobuf}", "body": "a"}, nil, http.StatusUnprocessableEntity, "cannot be pasted"},
		{"metrics already", map[string]string{"collector": "transform: {type: prometheus}", "body": "up 1\n"}, nil, http.StatusUnprocessableEntity, "Run gives them all"},
		{"a collector that is not YAML", map[string]string{"collector": "a: [", "body": "a"}, nil, http.StatusUnprocessableEntity, "the collector's YAML"},
	} {
		r := decodeRequest(t, test.asked)
		if test.edit != nil {
			test.edit(r)
		}
		recorder := serve(server, r)
		if recorder.Code != test.code || !strings.Contains(recorder.Body.String(), test.want) {
			t.Errorf("%s: %d %q, want %d with %q", test.name, recorder.Code, recorder.Body.String(), test.code, test.want)
		}
	}
}
