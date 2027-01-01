package repository

import (
	"encoding/base64"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// The chart's target allocator: allocator.enabled deploys pue-allocator beside
// the exporter and switches the exporter pods to allocator mode. The tests
// render the chart with helm and read the manifests as Kubernetes and the
// Prometheus Operator would, parsed rather than searched for text.

// allocatorProbeJobs is a probe job of the default configuration's collector.
const allocatorProbeJobs = `allocator.probeJobs=[{"name":"websites","collector":"example","params":{"timeout":"10s"},"targets":["https://shop.example"]}]`

// allocatorStaticTargets is a static target document of the default
// configuration's collector, in a values file.
func allocatorStaticTargets(t *testing.T) string {
	t.Helper()
	return valuesFile(t, `allocator:
  staticTargets:
    data: |
      interval: 1m
      targets:
        - name: legacy
          collector: example
          target: http://legacy.example:8080
`)
}

// text is a scalar node's value, or "" for a node that is not there, so a
// missing field fails its check rather than the test.
func text(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	return node.Value
}

// manifests renders the chart and returns its manifests by "Kind/name".
func manifests(t *testing.T, helm string, args ...string) map[string]*yaml.Node {
	t.Helper()
	byName := map[string]*yaml.Node{}
	for _, doc := range renderedDocuments(t, helm, args...) {
		byName[text(path(doc, "kind"))+"/"+text(path(doc, "metadata", "name"))] = doc
	}
	return byName
}

// manifest returns the manifest named key, failing the test without it.
func manifest(t *testing.T, docs map[string]*yaml.Node, key string) *yaml.Node {
	t.Helper()
	doc, found := docs[key]
	if !found {
		names := make([]string, 0, len(docs))
		for name := range docs {
			names = append(names, name)
		}
		slices.Sort(names)
		t.Fatalf("no %s among the rendered manifests %v", key, names)
	}
	return doc
}

// scalars lists the values of a sequence of scalars, such as a container's
// args.
func scalars(node *yaml.Node) []string {
	var values []string
	if node != nil {
		for _, item := range node.Content {
			values = append(values, item.Value)
		}
	}
	return values
}

// named returns the entry of a sequence whose name is name: a volume, a
// mount, an environment variable.
func named(node *yaml.Node, name string) *yaml.Node {
	if node != nil {
		for _, item := range node.Content {
			if path(item, "name") != nil && text(path(item, "name")) == name {
				return item
			}
		}
	}
	return nil
}

// entries returns the entries of a sequence, none for a node that is
// not there.
func entries(node *yaml.Node) []*yaml.Node {
	if node == nil {
		return nil
	}
	return node.Content
}

// matchLabels returns a selector's labels as a map.
func matchLabels(node *yaml.Node) map[string]string {
	labels := map[string]string{}
	if node != nil {
		for i := 0; i+1 < len(node.Content); i += 2 {
			labels[node.Content[i].Value] = node.Content[i+1].Value
		}
	}
	return labels
}

// selects reports whether a selector's labels are all among labels.
func selects(selector, labels map[string]string) bool {
	for key, value := range selector {
		if labels[key] != value {
			return false
		}
	}
	return len(selector) > 0
}

// With the allocator enabled the chart renders the allocator's Deployment,
// running /bin/pue-allocator from the exporter's image with its files, a
// headless Service on port 9116 named http, its ConfigMaps, a disruption
// budget and a NetworkPolicy; and the exporter pods run in allocator mode:
// the --allocator.* flags pointing at that Service, with the pod's name and
// address from the downward API, a cache emptyDir, and no configuration or
// static target file.
func TestChartRendersTheAllocatorAndTheExporterInAllocatorMode(t *testing.T) {
	helm := requireHelm(t)
	docs := manifests(t, helm, "--set", "allocator.enabled=true", "-f", allocatorStaticTargets(t), "--set-json", allocatorProbeJobs)

	allocator := manifest(t, docs, "Deployment/test-prometheus-universal-exporter-allocator")
	if got := text(path(allocator, "spec", "replicas")); got != "2" {
		t.Errorf("the allocator runs %s replicas, want 2", got)
	}
	container := path(allocator, "spec", "template", "spec", "containers", "0")
	if got := scalars(path(container, "command")); !slices.Equal(got, []string{"/bin/pue-allocator"}) {
		t.Errorf("the allocator's command is %v, want the binary beside the exporter's in the image", got)
	}
	if got := text(path(container, "image")); got != "ghcr.io/eenchev/prometheus-universal-exporter:"+chartAppVersion(t) {
		t.Errorf("the allocator runs image %s, want the exporter's", got)
	}
	wantArgs := []string{
		"--web.listen-address=:9116",
		"--config.file=/etc/prometheus-universal-exporter/config.yaml",
		"--static-targets.file=/etc/prometheus-universal-exporter-static-targets/static-targets.yaml",
		"--probe-targets.file=/etc/prometheus-universal-exporter-probe-targets/probe-targets.yaml",
		"--web.token-file=/var/run/prometheus-universal-exporter/allocator-token/token",
		"--log.level=info",
		"--runtime.memory-limit-ratio=0.8",
		"--members.settle=15s",
		"--members.max=1000",
	}
	if got := scalars(path(container, "args")); !slices.Equal(got, wantArgs) {
		t.Errorf("the allocator's args are %v, want %v", got, wantArgs)
	}
	volumes := path(allocator, "spec", "template", "spec", "volumes")
	for volume, configMap := range map[string]string{
		"config":         "test-prometheus-universal-exporter",
		"static-targets": "test-prometheus-universal-exporter-allocator-static-targets",
		"probe-targets":  "test-prometheus-universal-exporter-allocator-probe-targets",
	} {
		if got := path(named(volumes, volume), "configMap", "name"); got == nil || got.Value != configMap {
			t.Errorf("the allocator's volume %s is not the ConfigMap %s: %v", volume, configMap, got)
		}
	}
	probeTargets := text(path(manifest(t, docs, "ConfigMap/test-prometheus-universal-exporter-allocator-probe-targets"), "data", "probe-targets.yaml"))
	var file struct {
		ProbeJobs []struct {
			Name, Collector string
			Params          map[string]string
			Targets         []string
		} `yaml:"probe_jobs"`
	}
	if err := yaml.Unmarshal([]byte(probeTargets), &file); err != nil || len(file.ProbeJobs) != 1 || file.ProbeJobs[0].Name != "websites" || file.ProbeJobs[0].Collector != "example" || file.ProbeJobs[0].Params["timeout"] != "10s" || !slices.Equal(file.ProbeJobs[0].Targets, []string{"https://shop.example"}) {
		t.Errorf("the probe targets file does not hold the probe job as given (%v):\n%s", err, probeTargets)
	}
	if got := text(path(manifest(t, docs, "ConfigMap/test-prometheus-universal-exporter-allocator-static-targets"), "data", "static-targets.yaml")); !strings.Contains(got, "name: legacy") {
		t.Errorf("the static targets file is not the document given:\n%s", got)
	}

	service := manifest(t, docs, "Service/test-prometheus-universal-exporter-allocator")
	if text(path(service, "spec", "clusterIP")) != "None" || text(path(service, "spec", "ports", "0", "name")) != "http" || text(path(service, "spec", "ports", "0", "port")) != "9116" {
		t.Error("the allocator's Service is not headless with port http, 9116")
	}
	allocatorPods := matchLabels(path(allocator, "spec", "template", "metadata", "labels"))
	if !selects(matchLabels(path(service, "spec", "selector")), allocatorPods) {
		t.Error("the allocator's Service does not select the allocator's pods")
	}
	if got := text(path(manifest(t, docs, "PodDisruptionBudget/test-prometheus-universal-exporter-allocator"), "spec", "maxUnavailable")); got != "1" {
		t.Errorf("the allocator's disruption budget allows %s unavailable, want 1", got)
	}

	exporter := manifest(t, docs, "Deployment/test-prometheus-universal-exporter")
	exporterContainer := path(exporter, "spec", "template", "spec", "containers", "0")
	args := scalars(path(exporterContainer, "args"))
	for _, want := range []string{
		"--allocator.url=http://test-prometheus-universal-exporter-allocator.default.svc:9116",
		"--allocator.cache-dir=/var/cache/prometheus-universal-exporter",
		"--allocator.member=$(POD_NAME)",
		"--allocator.advertise=$(POD_IP):8080",
		"--web.static-targets-path=/static-targets",
		"--allocator.token-file=/var/run/prometheus-universal-exporter/allocator-token/token",
	} {
		if !slices.Contains(args, want) {
			t.Errorf("the exporter's args %v lack %s", args, want)
		}
	}
	for _, arg := range args {
		for _, refused := range []string{"--config.file", "--static-targets.file"} {
			if strings.HasPrefix(arg, refused) {
				t.Errorf("the exporter in allocator mode is given %s", arg)
			}
		}
	}
	env := path(exporterContainer, "env")
	for name, field := range map[string]string{"POD_NAME": "metadata.name", "POD_IP": "status.podIP"} {
		if got := path(named(env, name), "valueFrom", "fieldRef", "fieldPath"); got == nil || got.Value != field {
			t.Errorf("the exporter's %s does not come from %s", name, field)
		}
	}
	exporterVolumes := path(exporter, "spec", "template", "spec", "volumes")
	if named(exporterVolumes, "config") != nil || named(path(exporterContainer, "volumeMounts"), "config") != nil {
		t.Error("the exporter in allocator mode mounts the configuration ConfigMap")
	}
	if cache := named(exporterVolumes, "allocator-cache"); path(cache, "emptyDir") == nil {
		t.Error("the exporter's cache is not an emptyDir")
	}
	if mount := named(path(exporterContainer, "volumeMounts"), "allocator-cache"); path(mount, "mountPath") == nil || text(path(mount, "mountPath")) != "/var/cache/prometheus-universal-exporter" {
		t.Error("the exporter's cache is not mounted at its cache directory")
	}

	// Every selector of the exporter's leaves the allocator's pods out, and
	// the allocator's NetworkPolicy lets the exporter's pods in.
	exporterPods := matchLabels(path(exporter, "spec", "template", "metadata", "labels"))
	for _, key := range []string{"Service/test-prometheus-universal-exporter", "ServiceMonitor/test-prometheus-universal-exporter-self", "PodMonitor/test-prometheus-universal-exporter-static-targets"} {
		selector := path(manifest(t, docs, key), "spec", "selector")
		if labels := child(selector, "matchLabels"); labels != nil {
			selector = labels
		}
		if selects(matchLabels(selector), allocatorPods) {
			t.Errorf("%s selects the allocator's pods", key)
		}
		if strings.HasPrefix(key, "Service/") && !selects(matchLabels(selector), exporterPods) {
			t.Errorf("%s no longer selects the exporter's pods", key)
		}
	}
	if selects(matchLabels(path(manifest(t, docs, "ServiceMonitor/test-prometheus-universal-exporter-self"), "spec", "selector", "matchLabels")), matchLabels(path(service, "metadata", "labels"))) {
		t.Error("the self-metrics monitor selects the allocator's Service")
	}
	policy := manifest(t, docs, "NetworkPolicy/test-prometheus-universal-exporter-allocator")
	if !selects(matchLabels(path(policy, "spec", "podSelector", "matchLabels")), allocatorPods) {
		t.Error("the allocator's NetworkPolicy does not apply to the allocator's pods")
	}
	if !selects(matchLabels(path(policy, "spec", "ingress", "0", "from", "0", "podSelector", "matchLabels")), exporterPods) {
		t.Error("the allocator's NetworkPolicy does not let the exporter's pods in")
	}
	if got := path(policy, "spec", "ingress", "0", "from", "1", "podSelector", "matchLabels", "app.kubernetes.io/name"); got == nil || got.Value != "prometheus" {
		t.Error("the allocator's NetworkPolicy does not let the Prometheus Operator's Prometheus pods in by default")
	}
}

// Each probe job renders a ScrapeConfig whose HTTP service discovery reads
// the job's path on the allocator's Service, with no relabeling, since the
// allocator's answer sets the address, the path and the parameters itself.
// The shared token, when set, is presented there, sent by the exporter pods
// and required by the allocator; and the exporter's Basic Auth, when on, is
// presented on the probes.
func TestChartRendersAScrapeConfigPerProbeJob(t *testing.T) {
	helm := requireHelm(t)
	docs := manifests(t, helm, "--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","targets":["https://shop.example"]},{"name":"apis","collector":"example","targets":["https://api.example"]}]`,
		"--set", "allocator.scrapeConfig.interval=1m", "--set", "allocator.scrapeConfig.scrapeTimeout=20s", "--set", "allocator.scrapeConfig.labels.release=main")
	for _, job := range []string{"websites", "apis"} {
		scrape := manifest(t, docs, "ScrapeConfig/test-prometheus-universal-exporter-"+job)
		if got := text(path(scrape, "apiVersion")); got != "monitoring.coreos.com/v1alpha1" {
			t.Errorf("the ScrapeConfig of %s is %s", job, got)
		}
		sd := path(scrape, "spec", "httpSDConfigs", "0")
		if got := text(path(sd, "url")); got != "http://test-prometheus-universal-exporter-allocator.default.svc:9116/v1/sd/"+job {
			t.Errorf("the ScrapeConfig of %s reads %s", job, got)
		}
		if got := text(path(sd, "refreshInterval")); got != "30s" {
			t.Errorf("the ScrapeConfig of %s refreshes every %s, want 30s", job, got)
		}
		if auth := path(sd, "authorization"); text(path(auth, "credentials", "name")) != "test-prometheus-universal-exporter-allocator-token" || text(path(auth, "credentials", "key")) != "token" {
			t.Errorf("the ScrapeConfig of %s does not present the token the chart generated", job)
		}
		if path(scrape, "spec", "basicAuth") != nil {
			t.Errorf("the ScrapeConfig of %s presents a Basic Auth credential nobody set", job)
		}
		if text(path(scrape, "spec", "scrapeInterval")) != "1m" || text(path(scrape, "spec", "scrapeTimeout")) != "20s" || text(path(scrape, "metadata", "labels", "release")) != "main" {
			t.Errorf("the ScrapeConfig of %s does not carry the interval, timeout and labels given", job)
		}
		for _, key := range []string{"relabelings", "metricsPath", "params"} {
			if path(scrape, "spec", key) != nil {
				t.Errorf("the ScrapeConfig of %s sets %s, which the allocator's answer sets", job, key)
			}
		}
	}

	docs = manifests(t, helm, "--set", "allocator.enabled=true", "--set-json", allocatorProbeJobs, "--set", "allocator.tokenSecret.name=allocator-token", "--set", "allocator.tokenSecret.key=shared",
		"--set", "webAuth.enabled=true", "--set", "webAuth.secretName=exporter-auth")
	scrape := manifest(t, docs, "ScrapeConfig/test-prometheus-universal-exporter-websites")
	auth := path(scrape, "spec", "httpSDConfigs", "0", "authorization")
	if text(path(auth, "type")) != "Bearer" || text(path(auth, "credentials", "name")) != "allocator-token" || text(path(auth, "credentials", "key")) != "shared" {
		t.Error("the ScrapeConfig does not present the allocator's token")
	}
	if text(path(scrape, "spec", "basicAuth", "username", "name")) != "exporter-auth" || text(path(scrape, "spec", "basicAuth", "password", "name")) != "exporter-auth" {
		t.Error("the ScrapeConfig does not present the exporter's Basic Auth on its probes")
	}
	exporter := path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter"), "spec", "template", "spec")
	if !slices.Contains(scalars(path(exporter, "containers", "0", "args")), "--allocator.token-file=/var/run/prometheus-universal-exporter/allocator-token/token") {
		t.Error("the exporter is not given the token file")
	}
	if got := path(named(path(exporter, "volumes"), "allocator-token"), "secret", "items", "0", "key"); got == nil || got.Value != "shared" {
		t.Error("the exporter does not mount the token's key")
	}
	// The credential Secrets stay mounted in allocator mode.
	if named(path(exporter, "volumes"), "web-auth") == nil {
		t.Error("the exporter in allocator mode no longer mounts the webAuth Secret")
	}
	allocator := path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter-allocator"), "spec", "template", "spec")
	if !slices.Contains(scalars(path(allocator, "containers", "0", "args")), "--web.token-file=/var/run/prometheus-universal-exporter/allocator-token/token") {
		t.Error("the allocator is not given the token file")
	}

	// No probe job, or the ScrapeConfigs switched off, renders none.
	for _, args := range [][]string{
		{"--set", "allocator.enabled=true"},
		{"--set", "allocator.enabled=true", "--set-json", allocatorProbeJobs, "--set", "allocator.scrapeConfig.enabled=false"},
	} {
		out, ok := helmTemplate(t, helm, chartDir, args...)
		if !ok || strings.Contains(out, "kind: ScrapeConfig") {
			t.Errorf("%v rendered a ScrapeConfig, or failed (%v):\n%s", args, ok, out)
		}
	}
}

// In allocator mode the exporter is always a Deployment, scaled by the
// HorizontalPodAutoscaler, with no Service of its own beside its one Service,
// and the values schema refuses an allocator.cache key: the cache is the
// emptyDir alone.
// allocator.configWatchInterval and allocator.discoveryRefreshInterval are
// rendered as the allocator's --config.watch-interval and
// --discovery.refresh-interval when set, 0s reading the input files once, up
// to 24h, the flags' bound, and left out when empty
// (TestChartRendersTheAllocatorAndTheExporterInAllocatorMode). A 0
// written as a number is a value of its own, not taken for unset: it reads
// the input files once.
func TestChartSetsHowOftenTheAllocatorLooksForChanges(t *testing.T) {
	helm := requireHelm(t)
	requireSchemaSkipping(t, helm)
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"--set-string", "allocator.configWatchInterval=30s", "--set-string", "allocator.discoveryRefreshInterval=15s"}, []string{"--config.watch-interval=30s", "--discovery.refresh-interval=15s"}},
		{[]string{"--set-string", "allocator.configWatchInterval=0s", "--set-string", "allocator.discoveryRefreshInterval="}, []string{"--config.watch-interval=0s"}},
		{[]string{"--set-string", "allocator.configWatchInterval=", "--set-string", "allocator.discoveryRefreshInterval=2m"}, []string{"--discovery.refresh-interval=2m"}},
		{[]string{"--set-string", "allocator.configWatchInterval=24h", "--set-string", "allocator.discoveryRefreshInterval=1440m"}, []string{"--config.watch-interval=24h", "--discovery.refresh-interval=1440m"}},
		{[]string{"--set", "allocator.configWatchInterval=0"}, []string{"--config.watch-interval=0"}},
	} {
		docs := manifests(t, helm, append([]string{"--set", "allocator.enabled=true"}, c.args...)...)
		var got []string
		for _, arg := range scalars(path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter-allocator"), "spec", "template", "spec", "containers", "0", "args")) {
			if strings.HasPrefix(arg, "--config.watch-interval=") || strings.HasPrefix(arg, "--discovery.refresh-interval=") {
				got = append(got, arg)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%v renders %v, want %v", c.args, got, c.want)
		}
	}
}

func TestChartRunsTheExporterAsADeploymentInAllocatorMode(t *testing.T) {
	helm := requireHelm(t)
	docs := manifests(t, helm, "--set", "allocator.enabled=true", "--set", "autoscaling.enabled=true")
	manifest(t, docs, "Deployment/test-prometheus-universal-exporter")
	if text(path(manifest(t, docs, "HorizontalPodAutoscaler/test-prometheus-universal-exporter"), "spec", "scaleTargetRef", "kind")) != "Deployment" {
		t.Error("the HorizontalPodAutoscaler does not scale the Deployment")
	}
	for name := range docs {
		if strings.HasPrefix(name, "StatefulSet/") || (strings.HasPrefix(name, "Service/") && name != "Service/test-prometheus-universal-exporter" && name != "Service/test-prometheus-universal-exporter-allocator") {
			t.Errorf("allocator mode renders %s", name)
		}
	}
	if out, ok := helmTemplate(t, helm, chartDir, "--set", "allocator.enabled=true", "--set", "allocator.cache.persistent=true"); ok || !strings.Contains(out, "cache") {
		t.Errorf("the values schema accepted allocator.cache, or refused it without naming it (%v):\n%s", ok, out)
	}
}

// In allocator mode the exporter pods' checksum leaves the configuration
// out, since it reaches them from the allocator without a restart, while the
// allocator's pods roll on it; without the allocator the exporter's pods roll
// on it as before. A change of web.ui alone rolls the allocator's pods only
// when they do not watch their files.
func TestChartRollsTheAllocatorAndNotTheExporterOnAConfigurationChange(t *testing.T) {
	helm := requireHelm(t)
	checksums := func(args ...string) (exporter, allocator string) {
		docs := manifests(t, helm, args...)
		exporter = text(path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter"), "spec", "template", "metadata", "annotations", "checksum/config"))
		if doc, found := docs["Deployment/test-prometheus-universal-exporter-allocator"]; found {
			allocator = text(path(doc, "spec", "template", "metadata", "annotations", "checksum/config"))
		}
		return exporter, allocator
	}
	changed := valuesFile(t, "config:\n  data:\n    config.yaml: |\n      collectors: []\n")
	exporterBefore, allocatorBefore := checksums("--set", "allocator.enabled=true")
	exporterAfter, allocatorAfter := checksums("--set", "allocator.enabled=true", "-f", changed)
	if exporterBefore != exporterAfter {
		t.Error("a configuration change rolls the exporter's pods in allocator mode")
	}
	if allocatorBefore == allocatorAfter || allocatorBefore == "" {
		t.Error("a configuration change does not roll the allocator's pods")
	}
	_, staticAfter := checksums("--set", "allocator.enabled=true", "-f", allocatorStaticTargets(t))
	if staticAfter == allocatorBefore {
		t.Error("a static target change does not roll the allocator's pods")
	}
	pages := func(ui string) string {
		return valuesFile(t, "config:\n  data:\n    config.yaml: |\n      web: {ui: "+ui+"}\n      collectors: []\n")
	}
	for _, watch := range []string{"", "30s", "0", "0s"} {
		args := []string{"--set", "allocator.enabled=true", "--set", "allocator.configWatchInterval=" + watch, "-f"}
		exporterOff, allocatorOff := checksums(append(args, pages("{enabled: false}"))...)
		exporterOn, allocatorOn := checksums(append(args, pages("{debug: full, show_gone: 5m}"))...)
		if exporterOff != exporterOn {
			t.Errorf("a watch interval of %q: a change of web.ui rolls the exporter's pods", watch)
		}
		if rolls, want := allocatorOff != allocatorOn, strings.HasPrefix(watch, "0"); rolls != want {
			t.Errorf("a watch interval of %q: a change of web.ui rolls the allocator's pods: %v, want %v", watch, rolls, want)
		}
	}
	plainBefore, _ := checksums()
	plainAfter, _ := checksums("-f", changed)
	if plainBefore == plainAfter {
		t.Error("without the allocator a configuration change no longer rolls the exporter's pods")
	}
}

// With the allocator serving static targets the static targets monitor reads
// every exporter pod's share; with egress rules the exporter's NetworkPolicy
// lets its pods reach the allocator.
func TestChartScrapesTheAllocatorsStaticTargetsAndLetsThePodsReachIt(t *testing.T) {
	helm := requireHelm(t)
	docs := manifests(t, helm, "--set", "allocator.enabled=true", "-f", allocatorStaticTargets(t), "--set", "networkPolicy.enabled=true", "--set-json", `networkPolicy.egress=[{"to":[{"ipBlock":{"cidr":"10.0.0.0/8"}}]}]`)
	monitor := manifest(t, docs, "PodMonitor/test-prometheus-universal-exporter-static-targets")
	if text(path(monitor, "spec", "podMetricsEndpoints", "0", "path")) != "/static-targets" {
		t.Error("the static targets monitor does not read the static targets path")
	}
	egress := path(manifest(t, docs, "NetworkPolicy/test-prometheus-universal-exporter"), "spec", "egress")
	allocatorPods := matchLabels(path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter-allocator"), "spec", "template", "metadata", "labels"))
	reached := false
	for _, rule := range entries(egress) {
		if selects(matchLabels(path(rule, "to", "0", "podSelector", "matchLabels")), allocatorPods) && text(path(rule, "ports", "0", "port")) == "9116" {
			reached = true
		}
	}
	if !reached {
		t.Error("the exporter's egress rules do not let its pods reach the allocator")
	}
	// Without static targets at the allocator there is nothing to scrape.
	out, ok := helmTemplate(t, helm, chartDir, "--set", "allocator.enabled=true")
	if !ok || strings.Contains(out, "-static-targets\n") {
		t.Errorf("the static targets monitor or ConfigMap rendered with no static targets, or rendering failed (%v)", ok)
	}
}

// The combinations the allocator cannot run with fail rendering with a
// sentence saying what to change, refused by the values schema where it can
// say so, and by the templates with the schema skipped.
func TestChartRefusesWhatTheAllocatorCannotRunWith(t *testing.T) {
	tier.Slow(t)
	helm := requireHelm(t)
	requireSchemaSkipping(t, helm)
	for name, tc := range map[string]struct {
		args             []string
		schema, template string
	}{
		"the allocator beside static targets": {[]string{"--set", "allocator.enabled=true", "--set", "staticTargets.enabled=true", "--set", "staticTargets.data=targets: []"},
			"staticTargets.enabled", "allocator.enabled and staticTargets.enabled are both true"},
		"a probe monitor beside the allocator": {[]string{"--set", "allocator.enabled=true", "--set-json", `monitors=[{"name":"apps","enabled":true,"type":"service","collector":"example"}]`},
			"monitors.0.enabled", "monitors entry apps is enabled beside allocator.enabled"},
		"a probe job of an unknown collector": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"nope","targets":["https://shop.example"]}]`},
			"", `allocator.probeJobs entry websites names collector "nope", which config.data does not define`},
		"a probe job without a collector": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites"}]`},
			"allocator.probeJobs.0", "allocator.probeJobs entry websites names no collector"},
		"a probe job named in upper case": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"Websites","collector":"example","targets":["https://shop.example"]}]`},
			"allocator.probeJobs.0.name", `allocator.probeJobs entry #0 has name "Websites"`},
		"two probe jobs of one name": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"w","collector":"example","targets":["https://a.example"]},{"name":"w","collector":"example","targets":["https://b.example"]}]`},
			"", `allocator.probeJobs entries #0 and #1 are both named "w"`},
		"a probe job without targets": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example"}]`},
			"missing property 'targets'", "allocator.probeJobs entry websites lists no targets"},
		"a probe job of no target": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","targets":[]}]`},
			"allocator.probeJobs.0.targets", "allocator.probeJobs entry websites lists no targets"},
		"a probe job with a key the allocator refuses": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","targets":["https://shop.example"],"target":"https://docs.example"}]`},
			"additional properties 'target' not allowed", "allocator.probeJobs entry websites has the key target, which the allocator refuses"},
		"staticTargets.expandEnv beside the allocator": {[]string{"--set", "allocator.enabled=true", "--set", "staticTargets.expandEnv=true"},
			"staticTargets.expandEnv", "staticTargets.expandEnv is true beside allocator.enabled"},
		"no allocator replica": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.replicas=0"},
			"allocator.replicas", "allocator.replicas 0 must be a whole number from 1 to 2147483647"},
		"no member the allocator takes": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.maxMembers=0"},
			"allocator.maxMembers", "allocator.maxMembers 0 must be a whole number from 1 to 2147483647"},
		"a settle that is no duration": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.settle=soon"},
			"allocator.settle", `allocator.settle "soon" must be a Go duration from 0 to 1h`},
		"a settle over 1h": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.settle=2h"},
			"", `allocator.settle "2h" must be a Go duration from 0 to 1h`},
		"a settle just over 1h": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.settle=1h0m0.001s"},
			"", `allocator.settle "1h0m0.001s" must be a Go duration from 0 to 1h`},
		"a settle no duration holds": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.settle=99999999h"},
			"", `allocator.settle "99999999h" must be a Go duration from 0 to 1h`},
		"a settle of a number": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.settle=30"},
			"allocator.settle", `allocator.settle "30" must be a Go duration from 0 to 1h`},
		"a heartbeat interval that is no duration": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.heartbeatInterval=soon"},
			"allocator.heartbeatInterval", `allocator.heartbeatInterval "soon" must be a Go duration from 1s to 2m`},
		"a heartbeat interval under 1s": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.heartbeatInterval=999ms"},
			"", `allocator.heartbeatInterval "999ms" must be a Go duration from 1s to 2m`},
		"a heartbeat interval over 2m": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.heartbeatInterval=2m1s"},
			"", `allocator.heartbeatInterval "2m1s" must be a Go duration from 1s to 2m`},
		"a heartbeat interval of zero": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.heartbeatInterval=0s"},
			"", `allocator.heartbeatInterval "0s" must be a Go duration from 1s to 2m`},
		"a watch interval that is no duration": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.configWatchInterval=often"},
			"allocator.configWatchInterval", `allocator.configWatchInterval "often" must be a Go duration from 0 to 24h`},
		"a watch interval over 24h": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.configWatchInterval=24h0m1s"},
			"", `allocator.configWatchInterval "24h0m1s" must be a Go duration from 0 to 24h`},
		"a watch interval no duration holds": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.configWatchInterval=99999999h"},
			"", `allocator.configWatchInterval "99999999h" must be a Go duration from 0 to 24h`},
		"a watch interval of a number": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.configWatchInterval=30"},
			"allocator.configWatchInterval", `allocator.configWatchInterval "30" must be a Go duration from 0 to 24h`},
		"a refresh interval that is no duration": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.discoveryRefreshInterval=often"},
			"allocator.discoveryRefreshInterval", `allocator.discoveryRefreshInterval "often" must be a Go duration from 1s to 24h`},
		"a refresh interval under 1s": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.discoveryRefreshInterval=500ms"},
			"", `allocator.discoveryRefreshInterval "500ms" must be a Go duration from 1s to 24h`},
		"a refresh interval of zero": {[]string{"--set", "allocator.enabled=true", "--set-string", "allocator.discoveryRefreshInterval=0s"},
			"", `allocator.discoveryRefreshInterval "0s" must be a Go duration from 1s to 24h`},
		"a refresh interval of the number zero": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.discoveryRefreshInterval=0"},
			"allocator.discoveryRefreshInterval", `allocator.discoveryRefreshInterval "0" must be a Go duration from 1s to 24h`},
		"a refresh interval over 24h": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.discoveryRefreshInterval=1441m"},
			"", `allocator.discoveryRefreshInterval "1441m" must be a Go duration from 1s to 24h`},
		"a refresh interval no duration holds": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.discoveryRefreshInterval=99999999h"},
			"", `allocator.discoveryRefreshInterval "99999999h" must be a Go duration from 1s to 24h`},
		"a peer timing without peers": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.peerCheckInterval=5s"},
			"", "allocator.peerCheckInterval is set, but no probe job nor discovered_targets entry has a discovery source"},
		"a failure threshold without peers": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.peerFailureThreshold=3"},
			"", "allocator.peerFailureThreshold is set, but no probe job nor discovered_targets entry has a discovery source"},
		"a peer check interval that is no duration": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerCheckInterval=often"},
			"allocator.peerCheckInterval", `allocator.peerCheckInterval "often" must be a Go duration from 500ms to 1m`},
		"a peer check interval under 500ms": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerCheckInterval=499ms", "--set", "allocator.peerCheckTimeout=100ms"},
			"", `allocator.peerCheckInterval "499ms" must be a Go duration from 500ms to 1m`},
		"a peer check interval over 1m": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerCheckInterval=1m1s"},
			"", `allocator.peerCheckInterval "1m1s" must be a Go duration from 500ms to 1m`},
		"a peer check timeout under 100ms": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerCheckTimeout=99ms"},
			"", `allocator.peerCheckTimeout "99ms" must be a Go duration from 100ms to less than allocator.peerCheckInterval (2s)`},
		"a peer check timeout of the interval": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerCheckTimeout=2s"},
			"", `allocator.peerCheckTimeout "2s" must be a Go duration from 100ms to less than allocator.peerCheckInterval (2s)`},
		"a peer check interval under the default timeout": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerCheckInterval=800ms"},
			"", `allocator.peerCheckTimeout "1s" must be a Go duration from 100ms to less than allocator.peerCheckInterval (800ms)`},
		"a peer snapshot timeout under the check timeout": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerSnapshotTimeout=999ms"},
			"", `allocator.peerSnapshotTimeout "999ms" must be a Go duration from allocator.peerCheckTimeout (1s) to 5m`},
		"a peer snapshot timeout over 5m": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerSnapshotTimeout=5m1s"},
			"", `allocator.peerSnapshotTimeout "5m1s" must be a Go duration from allocator.peerCheckTimeout (1s) to 5m`},
		"a peer failure threshold of zero": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerFailureThreshold=0"},
			"allocator.peerFailureThreshold", "allocator.peerFailureThreshold 0 must be a whole number from 1 to 20"},
		"a peer failure threshold over 20": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.probeJobs=[{"name":"websites","collector":"example","discovery":[{"http_sd":{"url":"https://cmdb.example/sd"}}]}]`, "--set", "allocator.peerFailureThreshold=21"},
			"allocator.peerFailureThreshold", "allocator.peerFailureThreshold 21 must be a whole number from 1 to 20"},
		"an unknown log level": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.logLevel=loud"},
			"allocator.logLevel", `allocator.logLevel "loud" must be debug, info, warn or error`},
		"the pod's address in env": {[]string{"--set", "allocator.enabled=true", "--set-json", `env=[{"name":"POD_IP","value":"10.0.0.1"}]`},
			"", "env has a POD_IP entry"},
		"an allocator flag as an extra": {[]string{"--set", "allocator.enabled=true", "--set-json", `extraArgs=["--allocator.member=x"]`},
			"", "sets --allocator.member, which the chart already manages"},
		"static target names beside the allocator": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.staticTargets.data=targets: []", "--set-json", `staticTargets.monitor.targets=["legacy"]`},
			"", "staticTargets.monitor.targets is set beside allocator.enabled"},
		"a mount over the cache": {[]string{"--set", "allocator.enabled=true", "--set-json", `extraVolumeMounts=[{"name":"x","mountPath":"/var/cache/prometheus-universal-exporter/"}]`},
			"", "which the chart already mounts as the allocator cache directory"},
		"a credential over the token": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.tokenSecret.name=t", "--set", "webAuth.enabled=true", "--set", "webAuth.secretName=s", "--set", "webAuth.mountPath=/var/run/prometheus-universal-exporter/allocator-token"},
			"", "is also the allocator token directory"},
		"an allocator ServiceMonitor timeout over its interval": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.serviceMonitor.enabled=true", "--set", "allocator.serviceMonitor.interval=10s", "--set", "allocator.serviceMonitor.scrapeTimeout=1m"},
			"", "allocator.serviceMonitor has scrapeTimeout 1m, longer than its interval 10s"},
		"an allocator pod label the chart sets": {[]string{"--set", "allocator.enabled=true", "--set-json", `allocator.podLabels={"app.kubernetes.io/name":"mine"}`},
			"", "allocator.podLabels sets app.kubernetes.io/name, which the chart sets itself"},
		"a scrape timeout over its interval": {[]string{"--set", "allocator.enabled=true", "--set", "allocator.scrapeConfig.interval=10s", "--set", "allocator.scrapeConfig.scrapeTimeout=1m"},
			"", "allocator.scrapeConfig has scrapeTimeout 1m, longer than its interval 10s"},
	} {
		t.Run(name, func(t *testing.T) {
			want := tc.schema
			if want == "" {
				want = tc.template
			}
			if out, ok := helmTemplate(t, helm, chartDir, tc.args...); ok || !namesInHelmError(out, want) {
				t.Errorf("with the schema: ok=%v, want an error naming %q:\n%s", ok, want, out)
			}
			if out, ok := helmTemplate(t, helm, chartDir, append([]string{"--skip-schema-validation"}, tc.args...)...); ok || !strings.Contains(out, tc.template) {
				t.Errorf("without the schema: ok=%v, want an error naming %q:\n%s", ok, tc.template, out)
			}
		})
	}
}

// chartAppVersion returns the appVersion of Chart.yaml, the exporter release
// an empty image tag deploys.
func chartAppVersion(t *testing.T) string {
	t.Helper()
	var chart struct {
		AppVersion string `yaml:"appVersion"`
	}
	if err := yaml.Unmarshal([]byte(readChartFile(t, "Chart.yaml")), &chart); err != nil || chart.AppVersion == "" {
		t.Fatalf("Chart.yaml has no appVersion: %v", err)
	}
	return chart.AppVersion
}

// The allocator always requires a token: without one, any pod the
// NetworkPolicy's default peer admits, a Prometheus-labelled pod of any
// namespace, could heartbeat as a member, be handed targets and be probed
// with the exporter's credential. With allocator.tokenSecret.name empty the
// chart renders a Secret <fullname>-allocator-token with a random token under
// allocator.tokenSecret.key, and every party is wired to it as to a named
// one: the allocator's --web.token-file, the exporter's
// --allocator.token-file, both pods' mounts of the Secret, the ScrapeConfigs
// and the allocator's ServiceMonitor. helm template reads no cluster, so each
// render generates a new token. With a name the chart renders no Secret.
func TestChartGeneratesTheAllocatorsTokenUnlessASecretIsNamed(t *testing.T) {
	helm := requireHelm(t)
	const tokenFile = "/var/run/prometheus-universal-exporter/allocator-token/token"
	wired := func(docs map[string]*yaml.Node, secret, key string) {
		t.Helper()
		allocator := path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter-allocator"), "spec", "template", "spec")
		exporter := path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter"), "spec", "template", "spec")
		for _, pod := range []struct {
			name, volume, flag string
			spec               *yaml.Node
		}{
			{"allocator", "token", "--web.token-file=" + tokenFile, allocator},
			{"exporter", "allocator-token", "--allocator.token-file=" + tokenFile, exporter},
		} {
			if !slices.Contains(scalars(path(pod.spec, "containers", "0", "args")), pod.flag) {
				t.Errorf("the %s is not run with %s", pod.name, pod.flag)
			}
			volume := named(path(pod.spec, "volumes"), pod.volume)
			if text(path(volume, "secret", "secretName")) != secret || text(path(volume, "secret", "items", "0", "key")) != key || text(path(volume, "secret", "items", "0", "path")) != "token" {
				t.Errorf("the %s's volume %s is not the key %s of the Secret %s", pod.name, pod.volume, key, secret)
			}
			if text(path(named(path(pod.spec, "containers", "0", "volumeMounts"), pod.volume), "mountPath")) != filepath.Dir(tokenFile) {
				t.Errorf("the %s does not mount the token at %s", pod.name, filepath.Dir(tokenFile))
			}
		}
		for _, auth := range []*yaml.Node{
			path(manifest(t, docs, "ScrapeConfig/test-prometheus-universal-exporter-websites"), "spec", "httpSDConfigs", "0", "authorization"),
			path(manifest(t, docs, "ServiceMonitor/test-prometheus-universal-exporter-allocator"), "spec", "endpoints", "0", "authorization"),
		} {
			if text(path(auth, "type")) != "Bearer" || text(path(auth, "credentials", "name")) != secret || text(path(auth, "credentials", "key")) != key {
				t.Errorf("a ScrapeConfig or the allocator's ServiceMonitor does not present the key %s of the Secret %s", key, secret)
			}
		}
	}
	const generated = "Secret/test-prometheus-universal-exporter-allocator-token"
	args := []string{"--set", "allocator.enabled=true", "--set-json", allocatorProbeJobs, "--set", "allocator.serviceMonitor.enabled=true"}
	var tokens []string
	for range 2 {
		docs := manifests(t, helm, append(args, "--set", "allocator.tokenSecret.key=shared")...)
		wired(docs, "test-prometheus-universal-exporter-allocator-token", "shared")
		secret := manifest(t, docs, generated)
		if text(path(secret, "metadata", "labels", "app.kubernetes.io/name")) != "prometheus-universal-exporter-allocator" {
			t.Error("the generated token's Secret does not carry the allocator's labels")
		}
		encoded := text(path(secret, "data", "shared"))
		token, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(token) < 32 {
			t.Errorf("the generated Secret holds %q under shared, not a token of 32 characters or more (%v)", encoded, err)
		}
		tokens = append(tokens, string(token))
	}
	if tokens[0] == tokens[1] {
		t.Errorf("two renders generated the same token %q; it is meant to be random", tokens[0])
	}

	docs := manifests(t, helm, append(args, "--set", "allocator.tokenSecret.name=allocator-token")...)
	wired(docs, "allocator-token", "token")
	for name := range docs {
		if strings.HasPrefix(name, "Secret/") {
			t.Errorf("with allocator.tokenSecret.name the chart renders %s", name)
		}
	}
	if _, found := manifests(t, helm)[generated]; found {
		t.Error("without the allocator the chart renders its token's Secret")
	}
}

// allocator.sameVersion renders --members.same-version after the
// allocation's flags, so exporter pods of another version than the
// allocator's are kept out of the member list; false, the default, renders
// no flag.
func TestChartKeepsExportersOfAnotherVersionOutWhenAsked(t *testing.T) {
	helm := requireHelm(t)
	const name = "test-prometheus-universal-exporter-allocator"
	for sameVersion, want := range map[string]bool{"true": true, "false": false} {
		docs := manifests(t, helm, "--set", "allocator.enabled=true", "--set", "allocator.sameVersion="+sameVersion)
		args := scalars(path(manifest(t, docs, "Deployment/"+name), "spec", "template", "spec", "containers", "0", "args"))
		if got := slices.Contains(args, "--members.same-version"); got != want {
			t.Errorf("with allocator.sameVersion %s the allocator's arguments are %v", sameVersion, args)
		}
		if want && args[len(args)-1] != "--members.same-version" {
			t.Errorf("--members.same-version is not after the allocation's flags: %v", args)
		}
	}
}

// With the allocator, a stopping exporter pod keeps serving until Prometheus
// has moved on from it: from the pod that a probe job's targets named, and,
// where a PodMonitor reads the static targets, to the pods that took them
// over. Without it, or when the value is set, the delay is as before.
func TestTheShutdownDelayCoversTheAllocatorsHandover(t *testing.T) {
	tier.Slow(t)
	helm := requireHelm(t)
	static := []string{"--set", "allocator.enabled=true", "-f", allocatorStaticTargets(t)}
	jobs := []string{"--set", "allocator.enabled=true", "--set-json", allocatorProbeJobs}
	for name, tc := range map[string]struct {
		args         []string
		delay, grace string
		monitor      string
	}{
		"no allocator":                          {delay: "5s"},
		"an allocator of nothing":               {args: []string{"--set", "allocator.enabled=true"}, delay: "5s"},
		"probe jobs":                            {args: jobs, delay: "40s", grace: "65"},
		"probe jobs without their ScrapeConfig": {args: append(slices.Clone(jobs), "--set", "allocator.scrapeConfig.enabled=false"), delay: "5s"},
		"probe jobs refreshed by default":       {args: append(slices.Clone(jobs), "--set", "allocator.scrapeConfig.refreshInterval="), delay: "60s", grace: "85"},
		"probe jobs refreshed often":            {args: append(slices.Clone(jobs), "--set", "allocator.scrapeConfig.refreshInterval=1500ms"), delay: "12s", grace: "37"},
		"static targets":                        {args: static, delay: "45s", grace: "70", monitor: "PodMonitor"},
		"static targets read seldom":            {args: append(slices.Clone(static), "--set", "staticTargets.monitor.interval=5m"), delay: "60s", grace: "85", monitor: "PodMonitor"},
		"static targets through the Service":    {args: append(slices.Clone(static), "--set", "staticTargets.monitor.type=service"), delay: "5s", monitor: "ServiceMonitor"},
		"static targets without a monitor":      {args: append(slices.Clone(static), "--set", "staticTargets.monitor.enabled=false"), delay: "5s"},
		"both":                                  {args: append(slices.Clone(static), jobs...), delay: "45s", grace: "70", monitor: "PodMonitor"},
		"a delay that is set":                   {args: append(slices.Clone(static), "--set", "server.shutdownDelay=5s"), delay: "5s", monitor: "PodMonitor"},
	} {
		t.Run(name, func(t *testing.T) {
			docs := manifests(t, helm, tc.args...)
			pod := path(manifest(t, docs, "Deployment/test-prometheus-universal-exporter"), "spec", "template", "spec")
			if got := text(path(pod, "terminationGracePeriodSeconds")); got != tc.grace {
				t.Errorf("the grace period is %q, want %q", got, tc.grace)
			}
			var flags []string
			for _, arg := range path(pod, "containers").Content[0].Content {
				if arg.Kind != yaml.SequenceNode {
					continue
				}
				for _, a := range arg.Content {
					if strings.HasPrefix(a.Value, "--web.shutdown-delay") {
						flags = append(flags, a.Value)
					}
				}
			}
			if want := []string{"--web.shutdown-delay=" + tc.delay}; !slices.Equal(flags, want) {
				t.Errorf("the pod has %q, want %q", flags, want)
			}
			for _, kind := range []string{"PodMonitor", "ServiceMonitor"} {
				if _, found := docs[kind+"/test-prometheus-universal-exporter-static-targets"]; found != (kind == tc.monitor) {
					t.Errorf("a %s of the static targets: %v, want the monitor to be %q", kind, found, tc.monitor)
				}
			}
		})
	}
}
