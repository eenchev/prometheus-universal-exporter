//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// tenantYAML is a collector whose request needs param_tenant and whose
// label needs param_site.
const tenantYAML = `name: tenant
request: {type: http, path: "/t/{{param_tenant}}"}
transform: {type: jq, labels: {site: "{{param_site}}"}}
metrics: [{name: up, expression: .up}]
`

// A run on a pasted response makes no request, so what only the request
// takes from the probe may be left out, and is taken when given; a label's
// value is needed, and a parameter nothing names is refused.
func TestAPastedRunNeedsNoParameterOfItsRequest(t *testing.T) {
	cfg, err := config.Load(testutil.WriteFile(t, "config.yaml", "collectors:\n  - "+strings.ReplaceAll(strings.TrimSpace(tenantYAML), "\n", "\n    ")+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	server := debugPageServer(t, cfg)
	run := func(params map[string]any) map[string]any {
		out := pastedTo("tenant", `{"up": 1}`)
		out["params"] = params
		return out
	}
	for _, params := range []map[string]any{{"param_site": "sofia"}, {"param_site": "sofia", "param_tenant": "acme"}} {
		if answer := postRun(t, server, run(params), http.StatusOK); !strings.Contains(answer.Series, `up{site="sofia"} 1`) {
			t.Errorf("%v gave %q: %s", params, answer.Series, answer.Verdict)
		}
	}
	if answer := postRun(t, server, run(nil), http.StatusBadRequest); !strings.Contains(answer.Error, "transform.labels.site needs param_site") {
		t.Errorf("without the label's: %q", answer.Error)
	}
	if answer := postRun(t, server, run(map[string]any{"param_site": "sofia", "param_tenat": "x"}), http.StatusBadRequest); !strings.Contains(answer.Error, `probe parameters param_tenat are not used by collector "tenant"`) {
		t.Errorf("a misspelt one: %q", answer.Error)
	}
	page := getPage(t, server, "/collectors?collector=tenant")
	requireContains(t, page, `<div data-mode="fetch paste">`, `request.params = parameters();`)
}

// A playground run on what the collector it was copied from fetches needs
// that one's parameters for its request, and its own for its labels and
// expressions: an edit may add one or take one out.
func TestAnEditedCopyTakesParametersOfItsOwn(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/t/acme" {
			w.WriteHeader(http.StatusNotFound)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"up": 1}`))
	}))
	defer target.Close()
	cfg, err := config.Load(testutil.WriteFile(t, "config.yaml", "collectors:\n  - "+strings.ReplaceAll(strings.TrimSpace(tenantYAML), "\n", "\n    ")+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	server := debugPageServer(t, cfg)
	server.SetDebug(DebugFull)
	run := func(collector string, params map[string]any) map[string]any {
		return map[string]any{"collector": collector, "request_from": "tenant", "target": target.URL, "params": params}
	}
	added := strings.Replace(tenantYAML, `site: "{{param_site}}"`, `zone: "{{param_zone}}"`, 1)
	if answer := postRun(t, server, run(added, map[string]any{"param_tenant": "acme", "param_zone": "eu"}), http.StatusOK); !strings.Contains(answer.Series, `up{zone="eu"} 1`) {
		t.Errorf("a parameter added: %q: %s", answer.Series, answer.Verdict)
	}
	removed := strings.Replace(tenantYAML, `, labels: {site: "{{param_site}}"}`, "", 1)
	if answer := postRun(t, server, run(removed, map[string]any{"param_tenant": "acme", "param_site": "sofia"}), http.StatusOK); !strings.Contains(answer.Series, "up 1") {
		t.Errorf("a parameter taken out: %q: %s", answer.Series, answer.Verdict)
	}
	for want, params := range map[string]map[string]any{
		"needs param_tenant":              {"param_zone": "eu"},
		"needs param_zone":                {"param_tenant": "acme"},
		"parameters param_x are not used": {"param_tenant": "acme", "param_zone": "eu", "param_x": "1"},
	} {
		if answer := postRun(t, server, run(added, params), http.StatusBadRequest); !strings.Contains(answer.Error, want) {
			t.Errorf("%v: %q, want it to say %q", params, answer.Error, want)
		}
	}
}

// An answer pasted for a step the chain does not have, or for a collector
// without a chain, is refused, naming the steps there are.
func TestAPastedAnswerOfNoStepIsRefused(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	chain := `name: chain
request:
  type: http
  path: /a
  then:
    - {name: second, path: /b}
transform: {type: jq}
metrics: [{name: up, expression: .up}]
`
	run := pasted(chain, `{"id": 7}`)
	run["steps"] = map[string]string{"second": `{"up": 1}`}
	if answer := postRun(t, server, run, http.StatusOK); !answer.OK {
		t.Fatalf("the chain's run: %s\n%s", answer.Verdict, answer.Report)
	}
	run["steps"] = map[string]string{"secnd": `{"up": 1}`}
	if answer := postRun(t, server, run, http.StatusBadRequest); !strings.Contains(answer.Error, `"secnd", which is no step of collector "chain"; its steps are second`) {
		t.Errorf("a misspelt step: %q", answer.Error)
	}
	run = pasted(roomsYAML("rooms"), debugExampleBody)
	run["steps"] = map[string]string{"second": `{}`}
	if answer := postRun(t, server, run, http.StatusBadRequest); !strings.Contains(answer.Error, "steps are the answers pasted for a chain's steps") {
		t.Errorf("steps of no chain: %q", answer.Error)
	}
}
