package repository

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const kedaValues = `
allocator: {enabled: true}
autoscaling:
  enabled: true
  type: keda
  minReplicas: 2
  maxReplicas: 8
  targetBusy: 1.5
  targetStaticTargetsPerPod: 40
  behavior: {scaleDown: {stabilizationWindowSeconds: 600}}
  keda:
    prometheusAddress: http://prometheus:9090
    prometheusMetadata: {unsafeSsl: true}
    prometheusAuthenticationRef: {name: prometheus-login}
    fallback: {failureThreshold: 3, replicas: 4}
    triggers: [{type: cron, metadata: {timezone: UTC, start: 0 8 * * *, end: 0 18 * * *, desiredReplicas: "4"}}]
`

// autoscaling.type keda renders a ScaledObject in place of the
// HorizontalPodAutoscaler, with the allocator's static targets and the
// exporters' load as queries of Prometheus.
func TestChartScalesTheExportersWithKEDA(t *testing.T) {
	helm := requireHelm(t)
	docs := manifests(t, helm, "--namespace", "mon", "-f", valuesFile(t, kedaValues))
	const name = "test-prometheus-universal-exporter"
	for id := range docs {
		if strings.HasPrefix(id, "HorizontalPodAutoscaler/") {
			t.Errorf("type keda renders %s", id)
		}
	}
	if replicas := path(manifest(t, docs, "Deployment/"+name), "spec", "replicas"); replicas != nil {
		t.Errorf("the Deployment sets %v replicas, which are the autoscaler's to set", replicas)
	}
	object := manifest(t, docs, "ScaledObject/"+name)
	for want, at := range map[string][]string{
		name:         {"spec", "scaleTargetRef", "name"},
		"Deployment": {"spec", "scaleTargetRef", "kind"},
		"2":          {"spec", "minReplicaCount"},
		"8":          {"spec", "maxReplicaCount"},
		"4":          {"spec", "fallback", "replicas"},
		"600":        {"spec", "advanced", "horizontalPodAutoscalerConfig", "behavior", "scaleDown", "stabilizationWindowSeconds"},
	} {
		if got := text(path(object, at...)); got != want {
			t.Errorf("%s is %q, want %q", strings.Join(at, "."), got, want)
		}
	}
	list := path(object, "spec", "triggers")
	if list == nil {
		t.Fatal("the ScaledObject has no triggers")
	}
	triggers := list.Content
	if len(triggers) != 4 {
		t.Fatalf("%d triggers, want cpu, busy, static-targets and cron", len(triggers))
	}
	if text(path(triggers[0], "type")) != "cpu" || text(path(triggers[0], "metadata", "value")) != "80" {
		t.Error("the first trigger is no cpu trigger of 80")
	}
	if text(path(triggers[3], "type")) != "cron" {
		t.Error("keda.triggers is not passed through")
	}
	const pods = `{namespace="mon",pod=~"test-prometheus-universal-exporter-[a-z0-9]+-[a-z0-9]{5}"}[2m]`
	for i, want := range []struct{ name, threshold, query string }{
		{"busy", "1.5", "sum(rate(http_exporter_static_targets_scrape_seconds_total" + pods + ")) + sum(rate(http_exporter_probes_seconds_total" + pods + "))"},
		{"static-targets", "40", `max(pue_allocator_targets{kind="static",namespace="mon",service="test-prometheus-universal-exporter-allocator"})`},
	} {
		trigger := triggers[i+1]
		for expected, at := range map[string][]string{
			"prometheus":             {"type"},
			want.name:                {"name"},
			want.threshold:           {"metadata", "threshold"},
			want.query:               {"metadata", "query"},
			"http://prometheus:9090": {"metadata", "serverAddress"},
			"false":                  {"metadata", "ignoreNullValues"},
			"true":                   {"metadata", "unsafeSsl"},
			"prometheus-login":       {"authenticationRef", "name"},
		} {
			if got := text(path(trigger, at...)); got != expected {
				t.Errorf("%s: %s is %q, want %q", want.name, strings.Join(at, "."), got, expected)
			}
		}
	}
	if out, ok := helmTemplate(t, helm, chartDir, "-f", valuesFile(t, kedaValues), "--set", "autoscaling.keda.prometheusMetadata.ignoreNullValues=true"); !ok || strings.Count(out, `ignoreNullValues: "true"`) != 2 {
		t.Errorf("keda.prometheusMetadata does not set ignoreNullValues (%v):\n%s", ok, out)
	}
}

// The pods of the Deployment match, those of a release whose name goes on
// after this one's do not, and a name Kubernetes cuts still matches.
func TestChartKEDAQueryTakesTheReleasesOwnPods(t *testing.T) {
	helm := requireHelm(t)
	query := regexp.MustCompile(`pod=~"([^"]+)"`)
	long := strings.Repeat("e", 63)
	for _, c := range []struct {
		name, pod string
		want      bool
	}{
		{"exporter", "exporter-6b8cfc56cc-77pjb", true},
		{"exporter", "exporter-b-6b8cfc56cc-77pjb", false},
		{"exporter", "exporter-allocator-6b8cfc56cc-77pjb", false},
		{strings.Repeat("e", 46), strings.Repeat("e", 46) + "-6b8cfc56cc-77pjb", true},
		{long, long[:58] + "77pjb", true},
	} {
		out, ok := helmTemplate(t, helm, chartDir, "-f", valuesFile(t, kedaValues), "--set", "fullnameOverride="+c.name, "--show-only", "templates/scaledobject.yaml")
		found := query.FindStringSubmatch(out)
		if !ok || found == nil {
			t.Fatalf("no pod pattern for %s (%v):\n%s", c.name, ok, out)
		}
		if got := regexp.MustCompile("^(?:" + found[1] + ")$").MatchString(c.pod); got != c.want {
			t.Errorf("the pattern %s of %s matches the pod %s: %v, want %v", found[1], c.name, c.pod, got, c.want)
		}
	}
}

func TestChartRefusesAutoscalingOfTheOtherType(t *testing.T) {
	helm := requireHelm(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--set", "autoscaling.type=vpa"}, "type"},
		{[]string{"--set", "autoscaling.type=vpa", "--skip-schema-validation"}, `autoscaling.type "vpa" must be hpa`},
		{[]string{"--set", "autoscaling.keda.prometheusAddress="}, "need autoscaling.keda.prometheusAddress"},
		{[]string{"--set-json", `autoscaling.metrics=[{"type":"External"}]`}, "write them as KEDA triggers"},
		{[]string{"--set", "autoscaling.type=hpa"}, "autoscaling.keda.triggers is set, but autoscaling.type is hpa"},
		{[]string{"--set", "autoscaling.keda.prometheusMetadata.query=up"}, "prometheusMetadata sets query"},
		{[]string{"--set", "autoscaling.keda.rateWindow=soon", "--skip-schema-validation"}, `autoscaling.keda.rateWindow "soon" must be a Prometheus duration`},
		{[]string{"--set", "allocator.enabled=false"}, "autoscaling.enabled is true without allocator.enabled"},
		{[]string{"--set", "autoscaling.maxReplicas=null"}, "autoscaling.maxReplicas is null"},
		{[]string{"--set", "allocator.maxMembers=7"}, "autoscaling.maxReplicas 8 is above allocator.maxMembers 7"},
		{[]string{"--set", "allocator.maxMembers=7", "--set", "autoscaling.enabled=false", "--set", "replicaCount=9"}, "replicaCount 9 is above allocator.maxMembers 7"},
		{[]string{"--set", "autoscaling.maxReplicas=1"}, "is below autoscaling.minReplicas"},
	} {
		args := append([]string{"-f", valuesFile(t, kedaValues)}, c.args...)
		if out, ok := helmTemplate(t, helm, chartDir, args...); ok || !strings.Contains(out, c.want) {
			t.Errorf("%v: rendered %v, want a refusal with %q:\n%s", c.args, ok, c.want, out)
		}
	}
	if out, ok := helmTemplate(t, helm, chartDir, "--set", "allocator.enabled=true", "--set", "autoscaling.enabled=true", "--set", "autoscaling.type=keda", "--set", "autoscaling.targetCPUUtilizationPercentage=null"); ok || !strings.Contains(out, "targetStaticTargetsPerPod or keda.triggers") {
		t.Errorf("a ScaledObject with nothing to scale on rendered %v:\n%s", ok, out)
	}
}

// The notes warn when the autoscaler reads metrics that no monitor of the
// release has Prometheus scrape.
func TestChartNotesWarnAboutAutoscalingWithoutItsMetrics(t *testing.T) {
	helm := requireHelm(t)
	dir := chartWithNotesAsAManifest(t)
	const self, allocator = "renders no monitor for them", "allocator.serviceMonitor.enabled is false"
	for _, c := range []struct {
		args            []string
		self, allocator bool
	}{
		{nil, true, true},
		{[]string{"--set", "allocator.serviceMonitor.enabled=true"}, false, false},
		{[]string{"--set", "allocator.serviceMonitor.enabled=true", "--set", "selfMetrics.enabled=false"}, true, false},
		{[]string{"--set", "autoscaling.targetBusy=null", "--set", "autoscaling.targetStaticTargetsPerPod=null"}, false, false},
		{[]string{"--set", "autoscaling.enabled=false"}, false, false},
	} {
		args := append([]string{"-f", valuesFile(t, kedaValues), "--show-only", "templates/notes.yaml"}, c.args...)
		out, ok := helmTemplate(t, helm, dir, args...)
		if !ok {
			t.Fatalf("rendering failed:\n%s", out)
		}
		if strings.Contains(out, self) != c.self || strings.Contains(out, allocator) != c.allocator {
			t.Errorf("%v: want the self-metrics warning %v and the allocator's %v:\n%s", c.args, c.self, c.allocator, out)
		}
	}
}

// Without minReplicas a ScaledObject keeps one pod, as a
// HorizontalPodAutoscaler does: KEDA's own default is none, and no target
// would be scraped.
func TestChartKEDAKeepsAPodWithoutMinReplicas(t *testing.T) {
	helm := requireHelm(t)
	docs := manifests(t, helm, "--set", "allocator.enabled=true", "--set", "autoscaling.enabled=true", "--set", "autoscaling.type=keda", "--set", "autoscaling.minReplicas=null")
	if got := text(path(manifest(t, docs, "ScaledObject/test-prometheus-universal-exporter"), "spec", "minReplicaCount")); got != "1" {
		t.Errorf("minReplicaCount is %q, want 1", got)
	}
}

// A monitor's parameter keeps its name whatever YAML would read it as.
func TestChartMonitorParametersKeepTheirNames(t *testing.T) {
	helm := requireHelm(t)
	names := []string{"010", "no", "null", "1e3", "a: b", "#x"}
	for _, kind := range []string{"service", "pod"} {
		var params strings.Builder
		for _, name := range names {
			fmt.Fprintf(&params, "      %q: [v]\n", name)
		}
		values := valuesFile(t, "monitors:\n  - name: a\n    enabled: true\n    type: "+kind+"\n    collector: example\n    params:\n"+params.String())
		_, endpoints := probeMonitors(t, helm, "-f", values)
		rendered := path(endpoints["a"], "params")
		for _, name := range names {
			value := child(rendered, name)
			if value == nil {
				t.Errorf("%s: the parameter %q is lost", kind, name)
			}
		}
		for i := 0; rendered != nil && i < len(rendered.Content); i += 2 {
			if key := rendered.Content[i]; key.Tag != "!!str" {
				t.Errorf("%s: the parameter %q is a %s", kind, key.Value, key.Tag)
			}
		}
	}
}
