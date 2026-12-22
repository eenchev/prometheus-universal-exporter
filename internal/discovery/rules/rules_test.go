package rules

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"gopkg.in/yaml.v3"
)

// observers are the observers the tests' rules may name.
var observers = []discovery.Observer{
	{Name: "pods", Kind: discovery.KindKubernetes, Role: RolePod},
	{Name: "slices", Kind: discovery.KindKubernetes, Role: RoleEndpointSlice},
	{Name: "services", Kind: discovery.KindKubernetes, Role: RoleService},
	{Name: "nodes", Kind: discovery.KindKubernetes, Role: RoleNode},
	{Name: "dns", Kind: discovery.KindDNSSD},
	{Name: "files", Kind: discovery.KindFileSD},
	{Name: "files2", Kind: discovery.KindFileSD},
}

// collectors are the configuration's collectors and their request types.
var collectors = map[string]string{"node": "http", "redis": "redis", "web": "http"}

func options(probe bool) discovery.RuleOptions {
	return discovery.RuleOptions{
		Probe: probe, Observers: observers, DefaultMaxTargets: 100,
		Collector: func(name string) (string, bool) { t, ok := collectors[name]; return t, ok },
	}
}

// read reads rules from YAML, a list of entries.
func read(t *testing.T, text string, o discovery.RuleOptions) (discovery.RuleSet, error) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	return Engine{}.ReadRules(doc.Content[0].Content, o)
}

func mustRead(t *testing.T, text string, o discovery.RuleOptions) discovery.RuleSet {
	t.Helper()
	set, err := read(t, text, o)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// host takes every target, but those whose target is in refuse, and has
// the names in written.
type host struct {
	refuse  map[string]bool
	written map[string]bool
}

func (h host) Check(m *discovery.Made) error {
	if h.refuse[m.Target] {
		return errors.New("refused")
	}
	return nil
}

func (h host) Written(name string) bool { return h.written[name] }

// collectorHost is a host that says the collectors in force.
type collectorHost struct{ host }

func (collectorHost) Collector(name string) (string, bool) { t, ok := collectors[name]; return t, ok }

func port(observer, key, address string, fields map[string]string, fieldMaps map[string]map[string]string) discovery.Endpoint {
	f := map[string]string{"address": address}
	host, p, _ := strings.Cut(address, ":")
	f["host"], f["port"] = host, p
	maps.Copy(f, fields)
	return discovery.Endpoint{Type: TypePort, Key: key, Observer: observer, Fields: f, Maps: fieldMaps}
}

func targets(o *discovery.RuleOutcome) []string {
	var out []string
	for _, m := range o.Made {
		out = append(out, m.Target)
	}
	return out
}

// A match takes a value, a list of values, ~ and an anchored RE2
// expression, and a mapping of a map's keys; an endpoint without the field
// never matches, whatever the value.
func TestAMatchTakesValuesListsRegexpsAndMaps(t *testing.T) {
	set := mustRead(t, `
- name: m
  observers: [pods]
  match:
    type: port
    port_name: [metrics, http]
    namespace: ~prod-.*
    pod.labels: {app: web}
`, options(false))
	labels := map[string]map[string]string{"pod.labels": {"app": "web"}}
	endpoints := map[string][]discovery.Endpoint{"pods": {
		port("pods", "a", "10.0.0.1:9100", map[string]string{"port_name": "metrics", "namespace": "prod-eu"}, labels),
		port("pods", "b", "10.0.0.2:9100", map[string]string{"port_name": "http", "namespace": "prod-us"}, labels),
		port("pods", "c", "10.0.0.3:9100", map[string]string{"port_name": "grpc", "namespace": "prod-eu"}, labels),
		port("pods", "d", "10.0.0.4:9100", map[string]string{"port_name": "metrics", "namespace": "xprod-eu"}, labels),
		port("pods", "e", "10.0.0.5:9100", map[string]string{"port_name": "metrics", "namespace": "prod-eu"}, map[string]map[string]string{"pod.labels": {"app": "db"}}),
		port("pods", "f", "10.0.0.6:9100", map[string]string{"namespace": "prod-eu"}, labels),
		{Type: TypePod, Key: "g", Observer: "pods", Fields: map[string]string{"address": "10.0.0.7", "namespace": "prod-eu"}, Maps: labels},
	}}
	ev := set.Evaluate(endpoints, host{}, map[string]bool{}, nil)
	if got := targets(ev.Rules[0]); !slices.Equal(got, []string{"10.0.0.1:9100", "10.0.0.2:9100"}) {
		t.Errorf("made %v", got)
	}
	if ev.Rules[0].Matched != 2 {
		t.Errorf("matched %d", ev.Rules[0].Matched)
	}
}

// A rule is refused at load when it reads a field no endpoint of its
// observers has, by match or by a placeholder, or a type they never give.
func TestARuleReadingAFieldItsObserversLackIsRefused(t *testing.T) {
	for text, want := range map[string]string{
		`[{name: a, observers: [dns], match: {pod.name: x}}]`:                                                "match reads pod.name, which no endpoint",
		`[{name: a, observers: [dns], match: {type: dns}, target_template: "{{endpoint.node}}"}]`:            "placeholder {{endpoint.node}} reads node",
		`[{name: a, observers: [slices], match: {type: pod}}]`:                                               "match type [pod] is no type of endpoint",
		`[{name: a, observers: [pods], match: {type: pod, port_name: x}}]`:                                   "match reads port_name",
		`[{name: a, observers: [nope], match: {type: pod}}]`:                                                 `observers names "nope", which is no observer`,
		`[{name: a, observers: [dns], match: {dns.name: "~("}}]`:                                             "is not an RE2 regular expression",
		`[{name: a, observers: [dns], match: {type: dns}, when: "true"}]`:                                    "exactly one of match, when and from_annotations",
		`[{name: a, observers: [dns]}]`:                                                                      "exactly one of match, when and from_annotations",
		`[{name: a, observers: [dns], match: {type: dns}, target_template: "{{address}}"}]`:                  "an inline discovery's placeholder",
		`[{name: a, observers: [dns], match: {type: dns}, target_template: "{{endpoint.host | upper}}"}]`:    "filters are not taken",
		`[{name: a, observers: [dns], match: {type: dns}, interval: "{{endpoint.port}}s"}]`:                  "interval holds an endpoint placeholder",
		`[{name: a, observers: [dns], match: {type: dns}}, {name: a, observers: [dns], match: {type: dns}}]`: "is defined twice",
		`[{name: 1a, observers: [dns], match: {type: dns}}]`:                                                 "must be letters, digits and underscores",
		`[{name: a, observers: [dns], match: {type: dns}, max_targets: 0}]`:                                  "max_targets",
		`[{name: a, observers: [dns], match: {type: dns}, shard_key: pod}]`:                                  `shard_key "pod" is none of address, endpoint`,
	} {
		if _, err := read(t, text, options(false)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
}

// A placeholder is filled from the endpoint, or its default; one without a
// default whose field the endpoint lacks leaves no target, as unfilled. A
// value holding {{ is kept as it is, never read for placeholders again.
func TestPlaceholdersAreFilledOnceFromTheEndpoint(t *testing.T) {
	set := mustRead(t, `
- name: t
  observers: [files]
  match: {type: group}
  target_template: "http://{{endpoint.host}}:{{endpoint.port}}{{endpoint.labels.path:-/metrics}}"
  labels:
    team: "{{endpoint.labels.team}}"
    zone: "{{endpoint.labels.zone:-none}}"
`, options(false))
	group := func(address string, labels map[string]string) discovery.Endpoint {
		return Engine{}.Endpoints("files", discovery.KindFileSD, []discovery.Target{{Address: address, Labels: labels}})[0]
	}
	endpoints := map[string][]discovery.Endpoint{"files": {
		group("a:1", map[string]string{"team": "x", "path": "/p"}),
		group("b:2", map[string]string{"team": "{{endpoint.key}}"}),
		group("c:3", map[string]string{"zone": "z"}),
	}}
	ev := set.Evaluate(endpoints, host{}, map[string]bool{}, nil)
	r := ev.Rules[0]
	if got := targets(r); !slices.Equal(got, []string{"http://a:1/p", "http://b:2/metrics"}) {
		t.Fatalf("made %v", got)
	}
	labelsOf := func(m *discovery.Made) map[string]string {
		var n struct {
			Labels map[string]string `yaml:"labels"`
		}
		if err := m.Node.Decode(&n); err != nil {
			t.Fatal(err)
		}
		return n.Labels
	}
	if got := labelsOf(r.Made[1]); got["team"] != "{{endpoint.key}}" || got["zone"] != "none" {
		t.Errorf("labels %v", got)
	}
	if r.Skipped[discovery.SkipUnfilled] != 1 {
		t.Errorf("skipped %v", r.Skipped)
	}
}

// A target the host refuses is left out as refused, one whose name another
// target has as name_clash, and those past max_targets as over_bound.
func TestTheReasonsARuleMakesNoTarget(t *testing.T) {
	set := mustRead(t, `
- name: r
  observers: [files, files2]
  match: {type: group}
  max_targets: 2
`, options(false))
	endpoints := map[string][]discovery.Endpoint{
		"files":  Engine{}.Endpoints("files", discovery.KindFileSD, []discovery.Target{{Address: "a:1"}, {Address: "b:2"}, {Address: "c:3"}, {Address: "d:4"}}),
		"files2": Engine{}.Endpoints("files2", discovery.KindFileSD, []discovery.Target{{Address: "b:2"}, {Address: "e:5"}}),
	}
	h := host{refuse: map[string]bool{"a:1": true}, written: map[string]bool{discovery.Name("r", "c:3"): true}}
	ev := set.Evaluate(endpoints, h, map[string]bool{}, nil)
	r := ev.Rules[0]
	if got := targets(r); !slices.Equal(got, []string{"b:2", "d:4"}) {
		t.Errorf("made %v", got)
	}
	want := map[string]int{discovery.SkipRefused: 1, discovery.SkipNameClash: 2, discovery.SkipOverBound: 1}
	if !reflect.DeepEqual(r.Skipped, want) {
		t.Errorf("skipped %v, want %v", r.Skipped, want)
	}
}

// An exclusive rule takes the endpoints it matches from every rule after
// it, of this file and of the file evaluated after it with the same
// claimed; a rule that is not exclusive leaves them.
func TestAnExclusiveRuleStopsLaterRules(t *testing.T) {
	set := mustRead(t, `
- {name: first, observers: [files], match: {address: "a:1"}, exclusive: true}
- {name: second, observers: [files], match: {type: group}}
- {name: third, observers: [files], match: {type: group}}
`, options(false))
	endpoints := map[string][]discovery.Endpoint{"files": Engine{}.Endpoints("files", discovery.KindFileSD, []discovery.Target{{Address: "a:1"}, {Address: "b:2"}})}
	claimed := map[string]bool{}
	ev := set.Evaluate(endpoints, host{}, claimed, nil)
	if got := targets(ev.Rules[1]); !slices.Equal(got, []string{"b:2"}) || ev.Rules[1].Skipped[discovery.SkipExclusive] != 1 {
		t.Errorf("second made %v, skipped %v", got, ev.Rules[1].Skipped)
	}
	if got := targets(ev.Rules[2]); !slices.Equal(got, []string{"b:2"}) {
		t.Errorf("third made %v", got)
	}
	probe := mustRead(t, `[{name: job, observers: [files], match: {type: group}, collector: node}]`, options(true))
	if got := targets(probe.Evaluate(endpoints, host{}, claimed, nil).Rules[0]); !slices.Equal(got, []string{"b:2"}) {
		t.Errorf("the probe job made %v after the exclusive rule", got)
	}
}

// The same endpoints make the same targets whatever order they come in:
// each observer's in key order, the rules in file order.
func TestTheTargetsDoNotDependOnTheEndpointsOrder(t *testing.T) {
	set := mustRead(t, `
- {name: a, observers: [files, dns], match: {port: "~9.*"}, labels_from_endpoint: true, max_targets: 30}
- {name: b, observers: [dns], when: '.port > 9010', weight_template: "{{endpoint.port}}", shard_key: endpoint}
`, options(false))
	var files, dns []discovery.Target
	for i := range 40 {
		address := "10.0.0." + string(rune('a'+i%26)) + ":" + string(rune('0'+i%10)) + "9" + string(rune('0'+i/10)) + "0"
		files = append(files, discovery.Target{Address: address})
		dns = append(dns, discovery.Target{Address: "h" + address, Labels: map[string]string{discovery.DNSNameLabel: "x.example"}})
	}
	render := func(f, d []discovery.Target) string {
		endpoints := map[string][]discovery.Endpoint{
			"files": Engine{}.Endpoints("files", discovery.KindFileSD, f),
			"dns":   Engine{}.Endpoints("dns", discovery.KindDNSSD, d),
		}
		r := rand.New(rand.NewPCG(uint64(len(f)), 3))
		for _, list := range endpoints {
			r.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
		}
		ev := set.Evaluate(endpoints, host{}, map[string]bool{}, nil)
		var b strings.Builder
		for _, o := range ev.Rules {
			for _, m := range o.Made {
				text, _ := yaml.Marshal(m.Node)
				fmt.Fprintf(&b, "%s %s %s", m.Name, m.ShardKey, text)
			}
		}
		return b.String()
	}
	want := render(files, dns)
	for range 5 {
		r := rand.New(rand.NewPCG(1, 2))
		f, d := slices.Clone(files), slices.Clone(dns)
		r.Shuffle(len(f), func(i, j int) { f[i], f[j] = f[j], f[i] })
		if got := render(f, d); got != want {
			t.Fatal("the targets differ with the endpoints' order")
		}
	}
	if want == "" {
		t.Fatal("no targets made")
	}
}

// A when program reads the endpoint's document, its numbers and booleans as
// such; a program that reads the clock, the environment, its input or a
// file is refused at load, so every instance makes the same targets.
func TestAWhenProgramIsPure(t *testing.T) {
	for _, name := range impure {
		program := name
		if strings.HasPrefix(name, "$") {
			program = name + " | true"
		}
		if _, err := compileWhen(program); err == nil || !strings.Contains(err.Error(), "reads the endpoint alone") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := compileWhen(`import "a" as a; true`); err == nil {
		t.Error("an import is taken")
	}
	set := mustRead(t, `[{name: w, observers: [slices], when: '.ready and .port == 9100 and (.slice.labels.tier // "") == "a"'}]`, options(false))
	e := port("slices", "k", "10.0.0.1:9100", map[string]string{"ready": "true"}, map[string]map[string]string{"slice.labels": {"tier": "a"}})
	other := port("slices", "l", "10.0.0.2:9100", map[string]string{"ready": "false"}, nil)
	ev := set.Evaluate(map[string][]discovery.Endpoint{"slices": {e, other}}, host{}, map[string]bool{}, nil)
	if got := targets(ev.Rules[0]); !slices.Equal(got, []string{"10.0.0.1:9100"}) {
		t.Errorf("made %v", got)
	}
	failing := mustRead(t, `[{name: w, observers: [slices], when: '.port'}]`, options(false))
	ev = failing.Evaluate(map[string][]discovery.Endpoint{"slices": {e}}, host{}, map[string]bool{}, nil)
	if ev.Rules[0].Errors != 1 || !strings.Contains(ev.Rules[0].LastError, "not a boolean") {
		t.Errorf("errors %d, %q", ev.Rules[0].Errors, ev.Rules[0].LastError)
	}
	slow := mustRead(t, `[{name: w, observers: [slices], when: 'def f: f; f'}]`, options(false))
	ev = slow.Evaluate(map[string][]discovery.Endpoint{"slices": {e}}, host{}, map[string]bool{}, nil)
	if ev.Rules[0].Errors != 1 || !strings.Contains(ev.Rules[0].LastError, "ran longer than") {
		t.Errorf("errors %d, %q", ev.Rules[0].Errors, ev.Rules[0].LastError)
	}
}

func podEndpoint(key, ip string, annotations map[string]string, ports map[string]string) discovery.Endpoint {
	return discovery.Endpoint{Type: TypePod, Key: key, Observer: "pods", Fields: map[string]string{"address": ip, "host": ip, "namespace": "ns", "pod.name": key},
		Maps: map[string]map[string]string{"pod.annotations": annotations, "pod.ports": ports}}
}

// A from_annotations rule makes a target of a pod that asks for one, at
// its own host and a port it declares, with the collector, parameters,
// interval and path its annotations give; a wrong annotation makes none and
// is the rule's error.
func TestAnnotationsAskForATarget(t *testing.T) {
	set := mustRead(t, `
- name: ann
  observers: [pods, services]
  from_annotations: {prefix: example.com/, collectors: [web, redis]}
`, options(false))
	ports := map[string]string{"9100": "9100", "metrics": "9100", "6379": "6379"}
	ok := map[string]string{"example.com/scrape": "true", "example.com/collector": "web", "example.com/port": "metrics", "example.com/path": "/m", "example.com/param.region": "eu", "example.com/interval": "30s"}
	endpoints := map[string][]discovery.Endpoint{"pods": {
		podEndpoint("a", "10.0.0.1", ok, ports),
		podEndpoint("b", "10.0.0.2", map[string]string{"example.com/scrape": "false", "example.com/collector": "web", "example.com/port": "9100"}, ports),
		podEndpoint("c", "10.0.0.3", map[string]string{"example.com/scrape": "true", "example.com/collector": "web", "example.com/port": "9100", "example.com/target": "evil:1"}, ports),
		podEndpoint("d", "10.0.0.4", map[string]string{"example.com/scrape": "true", "example.com/collector": "node", "example.com/port": "9100"}, ports),
		podEndpoint("e", "10.0.0.5", map[string]string{"example.com/scrape": "true", "example.com/collector": "web", "example.com/port": "8080"}, ports),
		podEndpoint("f", "fd00::1", map[string]string{"example.com/scrape": "true", "example.com/collector": "redis", "example.com/port": "6379"}, ports),
		podEndpoint("g", "10.0.0.7", map[string]string{"example.com/scrape": "true", "example.com/collector": "redis", "example.com/port": "6379", "example.com/path": "/x"}, ports),
	}, "services": {
		{Type: TypeService, Key: "ns/s:80", Observer: "services", Fields: map[string]string{"address": "s.ns.svc:80", "host": "s.ns.svc", "port": "80", "port_name": "http"},
			Maps: map[string]map[string]string{"service.annotations": {"example.com/scrape": "true", "example.com/collector": "web", "example.com/port": "http"}}},
		{Type: TypeService, Key: "ns/s:81", Observer: "services", Fields: map[string]string{"address": "s.ns.svc:81", "host": "s.ns.svc", "port": "81", "port_name": "admin"},
			Maps: map[string]map[string]string{"service.annotations": {"example.com/scrape": "true", "example.com/collector": "web", "example.com/port": "http"}}},
	}}
	ev := set.Evaluate(endpoints, host{}, map[string]bool{}, nil)
	r := ev.Rules[0]
	if got := targets(r); !slices.Equal(got, []string{"http://10.0.0.1:9100", "[fd00::1]:6379", "http://s.ns.svc:80"}) {
		t.Errorf("made %v", got)
	}
	if r.Errors != 4 {
		t.Errorf("errors %d, last %s", r.Errors, r.LastError)
	}
	text, _ := yaml.Marshal(r.Made[0].Node)
	for _, want := range []string{"collector: web", "interval: 30s", "region: eu", "path: /m"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the target lacks %q:\n%s", want, text)
		}
	}
	probe := mustRead(t, `[{name: ann, observers: [pods], from_annotations: {prefix: example.com/, collectors: [web]}}]`, options(true))
	m := probe.Evaluate(endpoints, host{}, map[string]bool{}, nil).Rules[0].Made[0]
	if m.Target != "http://10.0.0.1:9100/m" || m.Collector != "web" || m.Params["region"] != "eu" {
		t.Errorf("the probe target is %+v", m)
	}
	// The exporter reads its rules before it has a configuration, taking
	// any collector, of no request type, and its host says the collectors
	// in force as the rules are evaluated.
	standalone := options(false)
	standalone.Standalone = true
	standalone.Collector = func(string) (string, bool) { return "", true }
	set = mustRead(t, `[{name: a, observers: [pods], from_annotations: {prefix: example.com/, collectors: [web]}}]`, standalone)
	m = set.Evaluate(endpoints, collectorHost{}, map[string]bool{}, nil).Rules[0].Made[0]
	if text, _ = yaml.Marshal(m.Node); m.Target != "http://10.0.0.1:9100" || !strings.Contains(string(text), "collector: web") {
		t.Errorf("the exporter's target is %+v:\n%s", m, text)
	}
	for text, want := range map[string]string{
		`[{name: a, observers: [dns], from_annotations: {prefix: example.com/, collectors: [web]}}]`:                      "none of the rule's observers",
		`[{name: a, observers: [pods], from_annotations: {prefix: example.com, collectors: [web]}}]`:                      "ending in /",
		`[{name: a, observers: [pods], from_annotations: {prefix: example.com/, collectors: [nope]}}]`:                    "no collector",
		`[{name: a, observers: [pods], from_annotations: {prefix: example.com/, collectors: [web]}, collector: web}]`:     "collector is set",
		`[{name: a, observers: [pods], from_annotations: {prefix: example.com/, collectors: [web]}, target_template: x}]`: "target_template is set",
		`[{name: a, observers: [pods], from_annotations: {prefix: example.com/, collectors: [web], other: 1}}]`:           "not found",
	} {
		if _, err := read(t, text, options(false)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
}

// labels_from_endpoint adds the namespace, pod, container, node and service
// an endpoint has, and the rule's own labels win; shard_key: endpoint
// allocates by the key without its port; weight_template gives a positive
// weight, and the rule's weight otherwise.
func TestLabelsFromEndpointShardKeyAndWeight(t *testing.T) {
	set := mustRead(t, `
- name: l
  observers: [pods]
  match: {type: port}
  labels_from_endpoint: true
  labels: {node: mine}
  shard_key: endpoint
  weight: 3
  weight_template: "{{endpoint.pod.annotations.weight:-0}}"
`, options(false))
	e := port("pods", "ns/p/uid:9100", "10.0.0.1:9100", map[string]string{"namespace": "ns", "pod.name": "p", "container": "c", "node": "n1"},
		map[string]map[string]string{"pod.annotations": {"weight": "2.5"}})
	f := port("pods", "ns/q/uid:9100", "10.0.0.2:9100", map[string]string{"namespace": "ns", "pod.name": "q"}, nil)
	ev := set.Evaluate(map[string][]discovery.Endpoint{"pods": {e, f}}, host{}, map[string]bool{}, nil)
	made := ev.Rules[0].Made
	text, _ := yaml.Marshal(made[0].Node)
	for _, want := range []string{"namespace: ns", "pod: p", "container: c", "node: mine"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}
	if made[0].ShardKey != "ns/p/uid" || made[0].Weight != 2.5 || made[1].Weight != 3 || !made[1].HasWeight {
		t.Errorf("shard key %q, weights %v %v", made[0].ShardKey, made[0].Weight, made[1].Weight)
	}
}

// Explain says what a rule made of one endpoint and why.
func TestExplainSaysWhy(t *testing.T) {
	set := mustRead(t, `[{name: x, observers: [files], match: {labels.team: a}, target_template: "{{endpoint.labels.host}}"}]`, options(false))
	endpoints := map[string][]discovery.Endpoint{"files": Engine{}.Endpoints("files", discovery.KindFileSD, []discovery.Target{
		{Address: "a:1", Labels: map[string]string{"team": "a", "host": "h"}},
		{Address: "b:2", Labels: map[string]string{"team": "b"}},
		{Address: "c:3", Labels: map[string]string{"team": "a"}},
	})}
	for key, want := range map[string]string{
		"a:1": "makes the target x_a_3A1, of h",
		"b:2": `does not match it: its labels.team is "b"`,
		"c:3": "makes no target (unfilled): the endpoint has no labels.host",
		"d:4": "none of the rule's observers has an endpoint of the key",
	} {
		tr := &discovery.Trace{Rule: "x", Key: key}
		set.Evaluate(endpoints, host{}, map[string]bool{}, tr)
		lines, ok := tr.Lines, tr.Known
		if !ok || !strings.Contains(strings.Join(lines, "\n"), want) {
			t.Errorf("%s: %v, want %q", key, lines, want)
		}
	}
	nope := &discovery.Trace{Rule: "nope", Key: "a:1"}
	if set.Evaluate(endpoints, host{}, map[string]bool{}, nope); nope.Known {
		t.Error("an unknown rule is explained")
	}
	// A trace a set evaluated before told stays: the static target file's
	// rule of a name is explained before a probe job of the same name.
	probe := mustRead(t, `[{name: x, observers: [files], match: {labels.team: b}, collector: web}]`, options(true))
	tr := &discovery.Trace{Rule: "x", Key: "b:2"}
	set.Evaluate(endpoints, host{}, map[string]bool{}, tr)
	probe.Evaluate(endpoints, host{}, map[string]bool{}, tr)
	if text := strings.Join(tr.Lines, "\n"); !strings.Contains(text, "does not match it") || strings.Contains(text, "makes the target") {
		t.Errorf("a later set's rule of the name took the trace: %v", tr.Lines)
	}
}

// A rule is checked at load as the target it makes of a sample endpoint of
// each type its observers find.
func TestARuleIsCheckedWithASampleEndpoint(t *testing.T) {
	o := options(false)
	var seen []string
	o.Check = func(m *discovery.Made) error {
		seen = append(seen, m.Target)
		if strings.HasPrefix(m.Target, "svc.") {
			return errors.New("no services")
		}
		return nil
	}
	if _, err := read(t, `[{name: s, observers: [pods, slices], match: {port: "~.*"}}]`, o); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []string{"192.0.2.1:9100", "192.0.2.1:9100"}) {
		t.Errorf("checked %v", seen)
	}
	if _, err := read(t, `[{name: s, observers: [services], match: {type: service}}]`, o); err == nil || !strings.Contains(err.Error(), "sample endpoint of type service") {
		t.Errorf("%v", err)
	}
}

// The endpoints of a dns_sd observer carry the record's name and an SRV
// record's target and port, those of a file_sd one its group's labels; each
// address is one endpoint, keyed by it, in key order.
func TestTheEndpointsOfDNSAndGroups(t *testing.T) {
	dns := Engine{}.Endpoints("d", discovery.KindDNSSD, []discovery.Target{
		{Address: "b.example:2", Labels: map[string]string{discovery.DNSNameLabel: "_x._tcp.example.", discovery.DNSSRVTargetLabel: "b.example.", discovery.DNSSRVPortLabel: "2"}},
		{Address: "[fd00::1]:9100", Labels: map[string]string{discovery.DNSNameLabel: "a.example."}},
		{Address: "b.example:2"},
	})
	if len(dns) != 2 || dns[0].Key != "[fd00::1]:9100" || dns[0].Fields["host"] != "fd00::1" || dns[1].Fields["dns.srv_port"] != "2" || dns[1].Type != TypeDNS {
		t.Errorf("%+v", dns)
	}
	groups := Engine{}.Endpoints("f", discovery.KindHTTPSD, []discovery.Target{{Address: "x", Labels: map[string]string{"__meta_a": "1"}}})
	if groups[0].Type != TypeGroup || groups[0].Maps["labels"]["__meta_a"] != "1" || groups[0].Fields["host"] != "x" {
		t.Errorf("%+v", groups)
	}
	if _, has := groups[0].Fields["port"]; has {
		t.Error("an address without a port has one")
	}
}

// shard_key: endpoint is the key without a port at its end.
func TestShardKeyOf(t *testing.T) {
	for key, want := range map[string]string{
		"ns/p/uid:9100":  "ns/p/uid",
		"ns/p/uid":       "ns/p/uid",
		"[fd00::1]:9100": "[fd00::1]",
		"[fd00::1]":      "[fd00::1]",
		"ns/s:http":      "ns/s:http",
	} {
		if got := shardKeyOf(key); got != want {
			t.Errorf("%s: %s, want %s", key, got, want)
		}
	}
}

// What an explanation or a rule's error shows of an endpoint withholds a
// value whose key reads as a credential, and masks what reads as one in
// any other value.
func TestExplanationsWithholdCredentials(t *testing.T) {
	set := mustRead(t, `[{name: x, observers: [pods], match: {pod.annotations.example.com/db-password: open, pod.labels.note: open}}]`, options(false))
	endpoints := map[string][]discovery.Endpoint{"pods": {
		{Type: TypePod, Key: "a", Observer: "pods", Fields: map[string]string{"address": "10.0.0.1"},
			Maps: map[string]map[string]string{"pod.annotations": {"example.com/db-password": "hunter2"}, "pod.labels": {"note": "x"}}},
		{Type: TypePod, Key: "b", Observer: "pods", Fields: map[string]string{"address": "10.0.0.2"},
			Maps: map[string]map[string]string{"pod.annotations": {"example.com/db-password": "open"}, "pod.labels": {"note": "Bearer abcdefghijklmnop"}}},
	}}
	for key, secret := range map[string]string{"a": "hunter2", "b": "abcdefghijklmnop"} {
		tr := &discovery.Trace{Rule: "x", Key: key}
		set.Evaluate(endpoints, host{}, map[string]bool{}, tr)
		lines := tr.Lines
		text := strings.Join(lines, "\n")
		if strings.Contains(text, secret) || !strings.Contains(text, "does not match") {
			t.Errorf("%s: %s", key, text)
		}
	}
	failing := mustRead(t, `[{name: w, observers: [pods], when: '"token=" + .pod.labels.note | error'}]`, options(false))
	ev := failing.Evaluate(map[string][]discovery.Endpoint{"pods": endpoints["pods"][1:]}, host{}, map[string]bool{}, nil)
	if strings.Contains(ev.Rules[0].LastError, "abcdefghijklmnop") || ev.Rules[0].Errors != 1 {
		t.Errorf("the error shows %q", ev.Rules[0].LastError)
	}
}

// A discovered_targets rule's request is filled for each endpoint, each
// string with a placeholder alone, and one that reads no endpoint's field
// is refused at load.
func TestARulesRequestIsFilledPerEndpoint(t *testing.T) {
	set := mustRead(t, `
- name: r
  observers: [pods]
  match: {type: port}
  collector: web
  request:
    headers: {Host: "{{endpoint.host}}.example", Accept: text/plain}
    body: "{{endpoint.pod.labels.app:-none}}"
`, options(false))
	endpoints := map[string][]discovery.Endpoint{"pods": {
		port("pods", "a", "10.0.0.1:9100", nil, map[string]map[string]string{"pod.labels": {"app": "web"}}),
		port("pods", "b", "10.0.0.2:9100", nil, nil),
	}}
	ev := set.Evaluate(endpoints, host{}, map[string]bool{}, nil)
	var got []string
	for _, m := range ev.Rules[0].Made {
		text, _ := yaml.Marshal(m.Node)
		_, request, _ := strings.Cut(string(text), "request:")
		got = append(got, strings.Join(strings.Fields(request), " "))
	}
	want := []string{
		"headers: {Host: 10.0.0.1.example, Accept: text/plain} body: web",
		"headers: {Host: 10.0.0.2.example, Accept: text/plain} body: none",
	}
	if !slices.Equal(got, want) {
		t.Errorf("requests\n%q\nwant\n%q", got, want)
	}
	if _, err := read(t, `
- name: r
  observers: [pods]
  match: {type: port}
  collector: web
  request: {body: "{{endpoint.nope}}"}
`, options(false)); err == nil || !strings.Contains(err.Error(), "reads nope") {
		t.Errorf("a request placeholder of no field: %v", err)
	}
}
