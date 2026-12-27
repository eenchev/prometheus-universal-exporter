//go:build discovery_rules && (!select_request_types || request_type_http)

package allocator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/kubetest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

const ruleStatic = `interval: 30s
observers:
  - name: cmdb
    file_sd:
      files: [nodes.yaml]
discovered_targets:
  - name: node
    observers: [cmdb]
    match:
      labels.role: node
    collector: demo
    target_template: "http://{{endpoint.address}}/metrics"
    labels:
      rack: "{{endpoint.labels.__meta_rack:-none}}"
    shard_key: endpoint
    weight_template: "{{endpoint.labels.weight:-}}"
`

const ruleProbes = `probe_jobs:
  - name: websites
    observers: [cmdb]
    match:
      labels.role: web
    collector: demo
    target_template: "https://{{endpoint.host}}/health"
    labels:
      team: "{{endpoint.labels.team}}"
`

const ruleNodes = `- targets: [a.example:9100, b.example:9100]
  labels: {role: node, __meta_rack: r7, weight: "2"}
- targets: [c.example:9100]
  labels: {role: node}
- targets: [shop.example:443, docs.example:443]
  labels: {role: web, team: web}
- targets: [x.example:443]
  labels: {role: web}
`

// A rule of the static target file makes a static target of each endpoint
// it matches, named <rule>_<key>, filled from the endpoint, and allocated by
// its shard key and weight; a probe job rule makes the job's targets. The
// replicas' shares hold plain static targets, which the exporter reads as
// written ones.
func TestRulesMakeStaticAndProbeTargets(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, ruleProbes)
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	a, _ := settledAllocator(t, mustLoad(t, p), "r1", "r2")
	a.refreshDiscovery(context.Background())
	got := allTargets(t, a, "r1", "r2")
	want := map[string]string{
		discovery.Name("node", "a.example:9100"): "http://a.example:9100/metrics",
		discovery.Name("node", "b.example:9100"): "http://b.example:9100/metrics",
		discovery.Name("node", "c.example:9100"): "http://c.example:9100/metrics",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for name, target := range want {
		if got[name].Target != target {
			t.Errorf("%s is %q, want %q", name, got[name].Target, target)
		}
	}
	if rack := got[discovery.Name("node", "a.example:9100")].Labels["rack"]; rack != "r7" {
		t.Errorf("rack %q", rack)
	}
	if rack := got[discovery.Name("node", "c.example:9100")].Labels["rack"]; rack != "none" {
		t.Errorf("rack %q", rack)
	}
	for _, m := range []string{"r1", "r2"} {
		text := a.Bundle(m).Files[allocapi.StaticTargetsFile]
		for _, key := range []string{"observers", "match", "weight", "shard_key", "{{endpoint"} {
			if strings.Contains(text, key) {
				t.Errorf("%s's share holds %s:\n%s", m, key, text)
			}
		}
	}
	a.mu.Lock()
	in := a.inputs
	a.mu.Unlock()
	i := in.targetIndex[discovery.Name("node", "a.example:9100")]
	if in.shardKeys[i] != "a.example" || in.weights[i] != 2000 {
		t.Errorf("shard key %q, weight %d", in.shardKeys[i], in.weights[i])
	}
	groups, err := a.SD("websites")
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, g := range groups {
		targets = append(targets, g.Labels["__param_target"]+" "+g.Labels["team"])
	}
	if want := []string{"https://docs.example/health web", "https://shop.example/health web"}; !slices.Equal(targets, want) {
		t.Errorf("served %v, want %v", targets, want)
	}
	st := a.Status()
	if len(st.Rules) != 2 || st.Rules[1].File != "probe" || st.Rules[1].Skipped[discovery.SkipUnfilled] != 1 || st.Rules[0].Targets != 3 {
		t.Errorf("rules %+v", st.Rules)
	}
	var metrics strings.Builder
	if err := a.WriteMetrics(&metrics); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		`pue_allocator_observer_endpoints{observer="cmdb",type="group"} 6`,
		`pue_allocator_observer_refreshes_total{observer="cmdb",result="success"} 1`,
		`pue_allocator_rule_targets{rule="node"} 3`,
		`pue_allocator_rule_endpoints_matched{rule="websites"} 3`,
		`pue_allocator_rule_endpoints_skipped{reason="unfilled",rule="websites"} 1`,
		`pue_allocator_rule_errors_total{rule="node"} 0`,
	} {
		if !strings.Contains(metrics.String(), line+"\n") {
			t.Errorf("the metrics lack %s", line)
		}
	}
	if strings.Contains(metrics.String(), `kind="observer"`) {
		t.Error("an observer is counted among the discovery sources")
	}
}

// GET /v1/status?rule=<name>&endpoint=<key> says what the rule makes of
// the endpoint, and why.
func TestTheStatusExplainsARule(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, ruleProbes)
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	a, _ := settledAllocator(t, mustLoad(t, p), "r1")
	a.refreshDiscovery(context.Background())
	for query, want := range map[string]string{
		"rule=websites&endpoint=x.example:443": "makes no target (unfilled): the endpoint has no labels.team",
		"rule=node&endpoint=shop.example:443":  `does not match it: its labels.role is "web"`,
		"rule=node&endpoint=a.example:9100":    "makes the target node_a_example_3A9100",
	} {
		rec := httptest.NewRecorder()
		a.serveStatus(rec, httptest.NewRequest(http.MethodGet, StatusPath+"?"+query, nil))
		var e RuleExplanation
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || !strings.Contains(strings.Join(e.Lines, "\n"), want) {
			t.Errorf("%s: %d %s, want %q", query, rec.Code, rec.Body, want)
		}
	}
	for query, code := range map[string]int{"rule=nope&endpoint=x": http.StatusNotFound, "rule=node&endpoint=": http.StatusBadRequest, "rule=websites": http.StatusNotFound} {
		rec := httptest.NewRecorder()
		a.serveStatus(rec, httptest.NewRequest(http.MethodGet, StatusPath+"?"+query, nil))
		if rec.Code != code {
			t.Errorf("%s: %d, want %d", query, rec.Code, code)
		}
	}
}

// A follower that takes the leader's snapshot evaluates the rules itself
// and makes what the leader makes: byte-equal bundles, the same
// generations and the same service discovery answers.
func TestAFollowerMakesWhatTheLeaderMakes(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, ruleProbes)
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	members := []string{"r1", "r2", "r3"}
	leader, _ := settledAllocator(t, mustLoad(t, p), members...)
	leader.refreshDiscovery(context.Background())
	follower, _ := settledAllocator(t, mustLoad(t, p), members...)
	snap, _ := leader.snapshotOf()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var taken peerSnapshot
	if err := json.Unmarshal(raw, &taken); err != nil {
		t.Fatal(err)
	}
	follower.takeSnapshot(&taken)
	for _, m := range members {
		l, f := leader.Bundle(m), follower.Bundle(m)
		if l.Generation != f.Generation || l.Files[allocapi.StaticTargetsFile] != f.Files[allocapi.StaticTargetsFile] {
			t.Errorf("%s: the leader's bundle %s and the follower's %s differ:\n%s\n%s", m, l.Generation, f.Generation, l.Files[allocapi.StaticTargetsFile], f.Files[allocapi.StaticTargetsFile])
		}
	}
	lsd, _ := leader.SD("websites")
	fsd, _ := follower.SD("websites")
	ls, _ := json.Marshal(lsd)
	fs, _ := json.Marshal(fsd)
	if string(ls) != string(fs) || len(lsd) != 2 {
		t.Errorf("the service discovery answers differ:\n%s\n%s", ls, fs)
	}
}

// A follower that takes a snapshot whose endpoints are of another
// version's format keeps what it holds, and says so in its status.
func TestASnapshotOfAnotherFormatIsNotTaken(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, "")
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	leader, _ := settledAllocator(t, mustLoad(t, p), "r1")
	leader.refreshDiscovery(context.Background())
	follower, _ := settledAllocator(t, mustLoad(t, p), "r1")
	snap, _ := leader.snapshotOf()
	follower.takeSnapshot(&snap)
	before := follower.Bundle("r1").Generation
	for id, s := range snap.Sources {
		for i := range s.Groups {
			doc := s.Groups[i].Labels[endpointLabel]
			s.Groups[i].Labels = map[string]string{"__pue_endpoint_v99": doc}
		}
		snap.Sources[id] = s
	}
	follower.takeSnapshot(&snap)
	if got := follower.Bundle("r1").Generation; got != before {
		t.Error("the follower took endpoints of another format")
	}
	if len(share(t, follower, "r1")) != 3 {
		t.Errorf("the follower's share is %v", share(t, follower, "r1"))
	}
	other := false
	for _, s := range follower.Status().Sources {
		other = other || s.OtherVersion
	}
	if !other {
		t.Error("the status does not say the snapshot was of another format")
	}
}

// A reload that changes the rules alone evaluates them again with what the
// observers last found, without asking an observer.
func TestARuleOnlyReloadAsksNoObserver(t *testing.T) {
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte(`[{"targets": ["a.example:9100", "b.example:9100"], "labels": {"role": "node"}}]`))
	}))
	defer server.Close()
	static := strings.Replace(ruleStatic, "    file_sd:\n      files: [nodes.yaml]\n", "    http_sd:\n      url: "+server.URL+"\n", 1)
	p := writeInputs(t, testConfig, static, "")
	a, _ := settledAllocator(t, mustLoad(t, p), "r1")
	a.refreshDiscovery(context.Background())
	if n := asked.Load(); n != 1 || len(share(t, a, "r1")) != 2 {
		t.Fatalf("asked %d times, share %v", n, share(t, a, "r1"))
	}
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "targets.yaml", strings.Replace(static, "/metrics", "/stats", 1))
	if !a.Reload(p) {
		t.Fatal("the reload changed nothing")
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the reload asked the observer: %d asks", n)
	}
	for _, target := range allTargets(t, a, "r1") {
		if !strings.HasSuffix(target.Target, "/stats") {
			t.Errorf("%s was not made again: %s", target.Name, target.Target)
		}
	}
}

// The inputs are checked at load: a rule naming no observer of the files,
// an observer no rule names, one defined in both files, a probe job rule
// named as a static rule, and a rule whose target the configuration
// refuses.
func TestRulesAreCheckedAtLoad(t *testing.T) {
	for _, c := range []struct{ static, probes, want string }{
		{strings.Replace(ruleStatic, "observers: [cmdb]", "observers: [other]", 1), "", `names "other", which is no observer`},
		{strings.Replace(ruleStatic, "  - name: cmdb\n", "  - name: unused\n    dns_sd: {names: [a.example], type: A, port: 1}\n  - name: cmdb\n", 1), "", `observer "unused" is named by no rule`},
		{ruleStatic, "observers:\n  - name: cmdb\n    file_sd: {files: [x.json]}\n" + ruleProbes, `observer "cmdb" is defined twice`},
		{ruleStatic, strings.Replace(ruleProbes, "  - name: websites\n", "  - name: node\n", 1), `probe job "node" is a discovery rule named as a rule of the static target file`},
		{strings.Replace(ruleStatic, "collector: demo", "collector: nope", 1), "", "nope"},
		{strings.Replace(ruleStatic, "shard_key: endpoint", "shard_key: pod", 1), "", "shard_key"},
		{strings.Replace(ruleStatic, "      files: [nodes.yaml]\n", "      files: [nodes.yaml]\n    max_targets: 3\n", 1), "", "max_targets"},
		{"interval: 30s\ndiscovered_targets:\n  - name: node\n    observers: [cmdb]\n    match: {type: group}\n    collector: demo\n", "", "no observer"},
		{ruleStatic, strings.Replace(ruleProbes, "    collector: demo\n", "", 1), "collector is required"},
		{ruleStatic, strings.Replace(ruleProbes, "    observers: [cmdb]\n", "", 1), "observers must list"},
		{strings.Replace(ruleStatic, "    observers: [cmdb]\n", "", 1), "", "observers must list"},
		{ruleStatic, strings.Replace(ruleProbes, "    collector: demo\n", "    collector: demo\n    targets: [https://a.example]\n", 1), "discovery rule, whose targets"},
	} {
		p := writeInputs(t, testConfig, c.static, c.probes)
		if _, err := LoadInputs(p); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v, want %q", err, c.want)
		}
	}
}

const kubeStatic = `interval: 30s
observers:
  - name: pods
    kubernetes:
      role: pod
  - name: nodes
    kubernetes:
      role: node
discovered_targets:
  - name: kubelet
    observers: [nodes]
    match: {node.labels.zone: a}
    collector: demo
    target_template: "https://{{endpoint.address}}"
    labels_from_endpoint: true
`

const kubeProbes = `probe_jobs:
  - name: annotated
    observers: [pods]
    from_annotations:
      prefix: example.com/
      collectors: [demo, other]
`

// The kubernetes observers list pods and nodes, the probe job's targets are
// the pods that ask for one by their annotations, each with the collector
// they name, and a static rule makes a target of each node of its match.
func TestKubernetesObserversAndAnnotations(t *testing.T) {
	s := kubetest.New(t)
	s.InCluster(t)
	discovery.ServiceAccountDir.Set(s.Dir)
	t.Cleanup(func() { discovery.ServiceAccountDir.Set("/var/run/secrets/kubernetes.io/serviceaccount") })
	ready := []any{map[string]any{"type": "Ready", "status": "True"}}
	pod := func(name, ip string, annotations map[string]any) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": name, "namespace": "monitoring", "uid": name + "-uid", "annotations": annotations},
			"spec":   map[string]any{"containers": []any{map[string]any{"name": "c", "ports": []any{map[string]any{"name": "http", "containerPort": 8080}}}}},
			"status": map[string]any{"phase": "Running", "podIP": ip, "conditions": ready}}
	}
	s.Serve("/api/v1/namespaces/monitoring/pods", kubetest.List{Kind: "PodList", APIVersion: "v1", Items: []map[string]any{
		pod("a", "10.0.0.1", map[string]any{"example.com/scrape": "true", "example.com/collector": "other", "example.com/port": "http", "example.com/path": "/status"}),
		pod("b", "10.0.0.2", map[string]any{"example.com/scrape": "true", "example.com/collector": "demo", "example.com/port": "8080", "example.com/param.timeout": "5s"}),
		pod("c", "10.0.0.3", map[string]any{"example.com/scrape": "true", "example.com/collector": "demo", "example.com/port": "9999"}),
		pod("d", "10.0.0.4", nil),
	}})
	s.Serve("/api/v1/nodes", kubetest.List{Kind: "NodeList", APIVersion: "v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "n1", "labels": map[string]any{"zone": "a"}}, "status": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": "10.1.0.1"}}, "conditions": ready}},
		{"metadata": map[string]any{"name": "n2", "labels": map[string]any{"zone": "b"}}, "status": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": "10.1.0.2"}}, "conditions": ready}},
	}})
	p := writeInputs(t, testConfig, kubeStatic, kubeProbes)
	a, _ := settledAllocator(t, mustLoad(t, p), "r1")
	a.refreshDiscovery(context.Background())
	groups, err := a.SD("annotated")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, g := range groups {
		got = append(got, g.Labels["__param_target"]+" "+g.Labels["__param_collector"]+" "+g.Labels["__param_timeout"])
	}
	if want := []string{"http://10.0.0.1:8080/status other ", "http://10.0.0.2:8080 demo 5s"}; !slices.Equal(got, want) {
		t.Errorf("served %v, want %v", got, want)
	}
	targets := allTargets(t, a, "r1")
	kubelet := targets[discovery.Name("kubelet", "n1:10250")]
	if len(targets) != 1 || kubelet.Target != "https://10.1.0.1:10250" || kubelet.Labels["node"] != "n1" {
		t.Errorf("static targets %v", targets)
	}
	st := a.Status()
	if st.Rules[1].Errors != 1 || !strings.Contains(st.Rules[1].LastError, "declares no port") {
		t.Errorf("rules %+v", st.Rules)
	}
	// The job's view names the collectors its annotations may name, and
	// its observer among its sources.
	view, known := a.JobView("annotated", "", false)
	if !known || view.Spread.Collector != "demo or other" || len(view.Sources) != 1 || view.Sources[0].Owner != "pods" || view.Targets.Total != 2 {
		t.Errorf("the job's view is %+v, sources %+v", view.Spread, view.Sources)
	}
	// The sources table says what each observer lists.
	home := page(t, a, "")
	for _, want := range []string{">kubernetes pods of its own namespace</code>", ">kubernetes nodes</code>"} {
		if !strings.Contains(home, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	member, _ := a.MemberView("r1", "")
	var collectors []string
	for _, target := range member.Probes.List {
		collectors = append(collectors, target.Collector)
	}
	slices.Sort(collectors)
	if !slices.Equal(collectors, []string{"demo", "other"}) {
		t.Errorf("the member's view gives its probes the collectors %v", collectors)
	}
}

// page is the status page answered for query.
func page(t *testing.T, a *Allocator, query string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	a.serveStatusPage(rec, httptest.NewRequest(http.MethodGet, "/?"+query, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/?%s answered %d: %s", query, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// The status page lists the rules, each linking its view and its
// observers, and an observer among the sources as the endpoints of the
// rules it names, each linked; a rule's view, on the page and
// as JSON, is its targets and its observers, as an entry's is its targets
// and its sources.
func TestTheStatusPageShowsTheRules(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, ruleProbes)
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	a, _ := settledAllocator(t, mustLoad(t, p), "r1")
	a.refreshDiscovery(context.Background())
	home := page(t, a, "")
	for _, want := range []string{`<button type="button" role="tab" id="discovery-tab-rules" aria-controls="rules">Discovery rules <span class="count">`, `<div class="tab-panel" id="rules" role="tabpanel" aria-labelledby="discovery-tab-rules">
<h3 class="panel-title">Discovery rules</h3>`, `<a href="?rule=node"`, `<a href="?job=websites"`, `<tr id="observer-cmdb">`, `of the observer, read by</span> <a href="?rule=node"`, `<a href="?job=websites" title="the targets of the probe job websites">websites</a></td>`, `<a href="#observer-cmdb"`, "unfilled 1", `<a href="?rule=node" title="the static targets of the discovery rule node"><strong>node</strong></a><br><span class="muted kind">discovery rule</span>`, `probe job &#34;websites&#34;: 1 endpoint it matched made no target (unfilled)`} {
		if !strings.Contains(home, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, src := range a.Status().Sources {
		if src.Kind == observerKind && !slices.Equal(src.ReadBy, []discovery.RuleRef{{Name: "node", File: "static"}, {Name: "websites", File: "probe"}}) {
			t.Errorf("the observer %s is read by %v", src.Owner, src.ReadBy)
		}
	}
	view := page(t, a, "rule=node")
	for _, want := range []string{"<h1>Rule", "<strong>cmdb</strong>", discovery.Name("node", "a.example:9100"),
		"<tr><th>Matched</th>", "The rule's targets are spread over 1 member: 3 owned by each, the most", "r1: 3 static targets of the rule owned", `<form class="explain" method="get" action="#explanation">`, `<input type="hidden" name="rule" value="node">`} {
		if !strings.Contains(view, want) {
			t.Errorf("the rule's view lacks %q", want)
		}
	}
	if job := page(t, a, "job=websites"); !strings.Contains(job, "<tr><th>Skipped</th>") || !strings.Contains(job, `<input type="hidden" name="job" value="websites">`) {
		t.Errorf("the probe job rule's view lacks its counts or its explanation form:\n%s", job)
	}
	// The views explain a match in place, the fragment a refresh swaps in
	// too, the form keeping the endpoint asked.
	for _, query := range []string{"rule=node&endpoint=a.example:9100", "job=websites&endpoint=nope:1", "rule=node&endpoint=a.example:9100&format=fragment"} {
		if view := page(t, a, query); !strings.Contains(view, `<div class="explanation" id="explanation">`) || !strings.Contains(view, `value="`+strings.Split(strings.Split(query, "endpoint=")[1], "&")[0]+`"`) {
			t.Errorf("?%s does not explain the match in place:\n%s", query, view)
		}
	}
	// The form sends the view's other parameters again, not its own.
	if view := page(t, a, "rule=node&filter=a&meta=1&refresh=10s&endpoint=x:1"); !strings.Contains(view, `<form class="explain" method="get" action="#explanation">
<input type="hidden" name="rule" value="node">
<input type="hidden" name="filter" value="a">
<input type="hidden" name="meta" value="1">
<input type="hidden" name="refresh" value="10s">
<label>`) {
		t.Errorf("the explanation form does not keep the view's parameters:\n%s", view)
	}
	if view := page(t, a, "rule=node&endpoint=a.example:9100"); !strings.Contains(view, "makes the target "+discovery.Name("node", "a.example:9100")) ||
		!strings.Contains(view, `(<a href="v1/status?rule=node&amp;endpoint=a.example%3a9100">as JSON</a>)`) {
		t.Errorf("the explanation lacks the target made:\n%s", view)
	}
	if v, _ := a.EntryView("node", ""); v.RuleStatus == nil || v.RuleStatus.Name != "node" || v.RuleStatus.File != "static" {
		t.Errorf("the rule's view has the status %+v", v.RuleStatus)
	}
	if v, _ := a.JobView("websites", "", false); v.RuleStatus == nil || v.RuleStatus.File != "probe" {
		t.Errorf("the probe job rule's view has the status %+v", v.RuleStatus)
	}
	if unknown := page(t, a, "rule=websites"); !strings.Contains(unknown, `id="unknown-entry"`) {
		t.Error("a probe job is shown as a rule of the static target file")
	}
	rec := httptest.NewRecorder()
	a.serveStatus(rec, httptest.NewRequest(http.MethodGet, StatusPath+"?rule=node", nil))
	var v EntryView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || !v.Rule || v.Targets.Total != 3 || len(v.Sources) != 1 || v.Sources[0].Owner != "cmdb" || v.Spread.Targets != 3 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	for _, s := range a.Status().Spread.Static {
		if s.Entry == "node" && (len(s.Sources) != 1 || s.Sources[0].Name != "cmdb") {
			t.Errorf("the rule's spread has the sources %v", s.Sources)
		}
	}
}

// A follower that keeps its endpoints over a snapshot of another format
// says so on its page.
func TestThePageSaysASnapshotIsOfAnotherFormat(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, "")
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	leader, _ := settledAllocator(t, mustLoad(t, p), "r1")
	leader.refreshDiscovery(context.Background())
	follower, _ := settledAllocator(t, mustLoad(t, p), "r1")
	snap, _ := leader.snapshotOf()
	for id, s := range snap.Sources {
		for i := range s.Groups {
			s.Groups[i].Labels = map[string]string{"__pue_endpoint_v99": "{}"}
		}
		snap.Sources[id] = s
	}
	follower.takeSnapshot(&snap)
	if !strings.Contains(page(t, follower, ""), `class="bad other-version"`) {
		t.Error("the page does not say the snapshot was of another format")
	}
}

// An observer that sets no refresh_interval is asked every 10s, so a new
// endpoint makes its target within it; --discovery.refresh-interval, or the
// observer's own, wins.
func TestAnObserverIsAskedEveryTenSeconds(t *testing.T) {
	interval := func(p Paths) time.Duration {
		t.Helper()
		in := mustLoad(t, p)
		return in.rules.observers[0].refresh()
	}
	p := writeInputs(t, testConfig, ruleStatic, "")
	if got := interval(p); got != 10*time.Second {
		t.Errorf("asked every %s", got)
	}
	p.DiscoveryRefresh = time.Minute
	if got := interval(p); got != time.Minute {
		t.Errorf("with the flag, asked every %s", got)
	}
	own := writeInputs(t, testConfig, strings.Replace(ruleStatic, "      files: [nodes.yaml]\n", "      files: [nodes.yaml]\n      refresh_interval: 5m\n", 1), "")
	if got := interval(own); got != 5*time.Minute {
		t.Errorf("with its own, asked every %s", got)
	}
}

// An explanation takes the targets the last expansion checked as it found
// them, as an expansion does, rather than checking every target again.
func TestAnExplanationTakesTheChecksMadeBefore(t *testing.T) {
	p := writeInputs(t, testConfig, ruleStatic, ruleProbes)
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", ruleNodes)
	a, _ := settledAllocator(t, mustLoad(t, p), "r1")
	a.refreshDiscovery(context.Background())
	a.reloadMu.Lock()
	if len(a.checked) == 0 {
		a.reloadMu.Unlock()
		t.Fatal("the expansion checked nothing")
	}
	for text := range a.checked {
		a.checked[text] = checkedTarget{err: errors.New("as checked before")}
	}
	a.reloadMu.Unlock()
	explained, ok := a.ExplainRule("node", "a.example:9100")
	if !ok || !strings.Contains(strings.Join(explained.Lines, "\n"), "as checked before") {
		t.Errorf("the explanation checked the target again: %v", explained.Lines)
	}
}
