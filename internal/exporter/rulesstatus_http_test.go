//go:build discovery_rules && (!select_request_types || request_type_http)

package exporter

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
)

// rulesServer is an exporter whose static target file has a dns_sd observer
// and a rule of it.
func rulesServer(t *testing.T) *Server {
	t.Helper()
	return staticServerFromFiles(t, t.TempDir(), `collectors:
  - name: text
    request: {type: http}
    transform: {type: regex}
    metrics: [{name: demo_value, expression: 'value=(\d+)'}]
`, `interval: 1m
observers:
  - name: nodes
    dns_sd: {names: [_metrics._tcp.nodes.test], server: "127.0.0.1:1"}
discovered_targets:
  - name: node
    observers: [nodes]
    match: {type: dns}
    collector: text
    target_template: "http://{{endpoint.address}}"
`)
}

// The status page lists the static target file's observers and rules, in
// its JSON too, and ?rule=&endpoint=&format=json explains a rule's match as
// JSON.
func TestTheStatusPageListsAndExplainsTheRules(t *testing.T) {
	server := rulesServer(t)
	page := statusJSON(t, server, "/static-targets/status")
	if s := page.DiscoverySources; len(s) != 1 || s[0].Name != "nodes" || s[0].Kind != "observer" || s[0].Result != "pending" || !slices.Equal(s[0].ReadBy, []discovery.RuleRef{{Name: "node", File: "static"}}) ||
		len(page.Rules) != 1 || page.Rules[0].Name != "node" || !slices.Equal(page.Rules[0].Observers, []string{"nodes"}) {
		t.Fatalf("sources %+v, rules %+v", page.DiscoverySources, page.Rules)
	}
	requireContains(t, getPage(t, server, "/static-targets/status"), `<section class="card" id="rules">
<h2>Discovery rules</h2>`,
		`<tr id="observer-nodes">`, `endpoints, read by <a href="#rule-node">node</a>`, `<tr id="rule-node">`, `<a href="#observer-nodes">nodes</a>`,
		`<form class="explain" method="get" action="#explanation">`, `<option>node</option>`, "next ask due now")
	response := getPath(server, http.MethodGet, "/static-targets/status?rule=node&endpoint=a.test:1&format=json")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "none of the rule's observers has an endpoint") || response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("%d %s", response.Code, response.Body)
	}
	for query, code := range map[string]int{"rule=nope&endpoint=x&format=json": http.StatusNotFound, "rule=node&format=json": http.StatusBadRequest} {
		if got := getPath(server, http.MethodGet, "/static-targets/status?"+query).Code; got != code {
			t.Errorf("%s: %d, want %d", query, got, code)
		}
	}
}

// The status page explains a rule's match in place, under its form, which
// keeps the rule and the endpoint asked, in the fragment a refresh swaps in
// too, and says when the file has no such rule; the Collectors page no longer
// offers it.
func TestTheStatusPageExplainsARuleInPlace(t *testing.T) {
	server := rulesServer(t)
	for _, path := range []string{"/static-targets/status?rule=node&endpoint=a.test:1", "/static-targets/status?rule=node&endpoint=a.test:1&format=fragment"} {
		requireContains(t, getPage(t, server, path), `<div class="explanation" id="explanation">`,
			"What the rule <strong>node</strong> makes of the endpoint <code>a.test:1</code>",
			"none of the rule&#39;s observers has an endpoint of the key", `<option selected>node</option>`, `value="a.test:1"`,
			`(<a href="?rule=node&amp;endpoint=a.test%3a1&amp;format=json">as JSON</a>)`)
	}
	// The form sends the page's other parameters again, its auto-refresh
	// kept.
	requireContains(t, getPage(t, server, "/static-targets/status?refresh=30s&rule=node&endpoint=a.test:1"), `<input type="hidden" name="refresh" value="30s">`)
	requireContains(t, getPage(t, server, "/static-targets/status?rule=nope&endpoint=a.test:1"),
		`<p class="banner error" id="explanation">The static target file has no discovery rule <strong>nope</strong>.</p>`)
	server.SetDebug(DebugFull)
	if strings.Contains(getPage(t, server, "/collectors?playground=1"), "rules-panel") {
		t.Error("the Collectors page still offers the rules")
	}
}

// The landing page's Discovered targets tile sums up a file's rules, and
// links them on the status page.
func TestTheLandingPageSumsUpTheRules(t *testing.T) {
	requireContains(t, getPage(t, rulesServer(t), "/"),
		`<a class="tile link" id="discovery" href="static-targets/status#rules" title="Each discovery source and rule"><span class="label">Discovered targets</span><span class="value">0</span><span class="sub">1 not answered yet</span></a>`)
}
