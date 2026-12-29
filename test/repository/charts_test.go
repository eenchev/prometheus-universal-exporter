package repository

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A Helm template file may render more than one Kubernetes manifest: either
// because it declares several, or because it wraps one in a range over a list
// of values. Every manifest after the first needs its own `---`, and a template
// that omits it emits two manifests concatenated into a single YAML document.
// Nothing in `helm template` or `helm lint` notices — helm prints whatever the
// template produced — so the breakage only appears when someone applies the
// chart and Kubernetes rejects a document with two apiVersion keys. This test
// is the guard, because the chart's own CI steps cannot be.
//
// The rule checked here is deliberately narrow: a template that renders exactly
// one manifest, outside any range, needs no separator of its own, because helm
// already separates the files it renders.

// templateAction matches the block-forming actions of a Go template, in the
// order they appear, so the test can tell whether a line sits inside a range.
var templateAction = regexp.MustCompile(`\{\{-?\s*(if|range|with|define|block|end)\b`)

func chartTemplatePaths(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("charts/*/templates/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		t.Fatal("no chart templates found; this test must not silently pass if they move")
	}
	return paths
}

// manifestStarts reports, for each line that begins a manifest, whether it sits
// inside a range and whether a document separator immediately precedes it.
type manifestStart struct {
	line      int
	inRange   bool
	separated bool
}

func manifestStarts(document string) []manifestStart {
	var stack []string
	var previous string
	var starts []manifestStart
	for index, line := range strings.Split(document, "\n") {
		if strings.HasPrefix(line, "apiVersion:") {
			inRange := slices.Contains(stack, "range")
			starts = append(starts, manifestStart{line: index + 1, inRange: inRange, separated: previous == "---"})
		}
		for _, action := range templateAction.FindAllStringSubmatch(line, -1) {
			if action[1] == "end" {
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				continue
			}
			stack = append(stack, action[1])
		}
		if strings.TrimSpace(line) != "" {
			previous = strings.TrimSpace(line)
		}
	}
	return starts
}

func TestChartTemplatesSeparateEveryManifest(t *testing.T) {
	for _, path := range chartTemplatePaths(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			starts := manifestStarts(string(raw))
			if len(starts) == 0 {
				t.Fatalf("%s renders no manifest; it should not be a .yaml template", path)
			}
			for _, start := range starts {
				// One manifest, not repeated, is the whole file: helm puts the
				// separator between files itself.
				if len(starts) == 1 && !start.inRange {
					continue
				}
				if !start.separated {
					t.Errorf("%s:%d: this manifest is not preceded by a `---`, so it merges into the one before it",
						path, start.line)
				}
			}
		})
	}
}

// The self-metrics monitor is appended after the loop over `monitors`, and it
// usually renders after a monitor of the same kind — so without a separator
// of its own it would collide with one. Pinning it here
// keeps the fix from being undone by an edit to the surrounding block.
func TestSelfMetricsMonitorStartsItsOwnDocument(t *testing.T) {
	for _, name := range []string{"servicemonitor.yaml", "podmonitor.yaml"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile("charts/prometheus-universal-exporter/templates/" + name)
			if err != nil {
				t.Fatal(err)
			}
			document := string(raw)
			guard := `{{- if eq (include "prometheus-universal-exporter.selfMonitor" .)`
			index := strings.Index(document, guard)
			if index < 0 {
				t.Fatalf("%s no longer guards the self-metrics monitor as expected", name)
			}
			rest := document[index:]
			before, _, ok := strings.Cut(rest, "apiVersion:")
			if !ok {
				t.Fatalf("%s: the self-metrics guard is not followed by a manifest", name)
			}
			if !strings.Contains(before, "\n---\n") {
				t.Errorf("%s: the self-metrics monitor must open its own document, or it merges into the last monitor", name)
			}
		})
	}
}

// The chart renders some flags itself and rejects an extraArgs entry that
// repeats one of them, because Go's flag package keeps the last occurrence: the
// entry would win silently, and for --web.listen-address the container port and
// the probes would still follow server.listenAddress, leaving a pod that
// listens on one port while Kubernetes checks another. That guard is a list,
// and a list is only as good as the thing keeping it in step with the template
// beside it — so adding a flag to the Deployment without adding it to the guard
// has to fail here rather than in somebody's cluster.
func TestEveryRenderedFlagIsGuardedAgainstExtraArgs(t *testing.T) {
	deployment := readChartFile(t, "templates/deployment.yaml")
	helpers := readChartFile(t, "templates/_helpers.tpl")

	guarded := map[string]bool{}
	define := "{{- define \"prometheus-universal-exporter.extraArgs\" -}}"
	start := strings.Index(helpers, define)
	if start < 0 {
		t.Fatal("the extraArgs guard is gone or renamed; nothing stops a values entry from overriding a chart flag")
	}
	block := helpers[start:]
	if end := strings.Index(block, "{{- end }}\n{{- define"); end > 0 {
		block = block[:end]
	}
	for _, match := range flagReference.FindAllString(block, -1) {
		guarded[match] = true
	}
	if len(guarded) == 0 {
		t.Fatal("the extraArgs guard lists no flags; it has been renamed or emptied")
	}

	rendered := map[string]bool{}
	for _, line := range argLines(deployment) {
		for _, match := range flagReference.FindAllString(line, -1) {
			rendered[match] = true
		}
	}
	if len(rendered) == 0 {
		t.Fatal("the Deployment renders no flags; the args block has moved")
	}
	for flag := range rendered {
		if !guarded[flag] {
			t.Errorf("the Deployment renders %s but extraArgs does not reject it, so an entry repeating it would silently win", flag)
		}
	}
}

var flagReference = regexp.MustCompile(`--[a-z][a-z0-9.-]*`)

// argLines returns the body of the container's args block: the lines indented
// further than the key itself, up to whatever comes next.
func argLines(template string) []string {
	lines := strings.Split(template, "\n")
	start := -1
	indent := 0
	for index, line := range lines {
		if strings.TrimSpace(line) == "args:" {
			start = index + 1
			indent = len(line) - len(strings.TrimLeft(line, " "))
			break
		}
	}
	if start < 0 {
		return nil
	}
	var body []string
	for _, line := range lines[start:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line)-len(strings.TrimLeft(line, " ")) <= indent {
			break
		}
		body = append(body, line)
	}
	return body
}

// The three values have to exist and to default to empty, so a chart nobody
// asked for extras from renders exactly what it rendered before.
func TestExtraValuesDefaultToEmpty(t *testing.T) {
	values := readChartFile(t, "values.yaml")
	for _, key := range []string{"extraArgs", "extraVolumes", "extraVolumeMounts"} {
		if !strings.Contains(values, "\n"+key+": []\n") {
			t.Errorf("values.yaml must declare %s defaulting to []", key)
		}
	}
}

// The chart refuses a loopback server.listenAddress while rendering, so its
// messages must not offer one as an example of a good value either.
func TestTheChartSuggestsNoLoopbackListenAddress(t *testing.T) {
	for _, name := range []string{"templates/_helpers.tpl", "values.yaml", "values.schema.json", "README.md"} {
		text := readChartFile(t, name)
		for _, loopback := range []string{"[::1]:", "127.0.0.1:", "localhost:"} {
			if strings.Contains(text, loopback) {
				t.Errorf("%s offers the loopback address %q, which the chart refuses", name, loopback)
			}
		}
	}
}

func readChartFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("charts/prometheus-universal-exporter/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Every flag the exporter has is either rendered by the chart from a value, or
// a one-shot flag the chart refuses in extraArgs because it prints something
// and exits. A flag added to the exporter without either fails here, rather
// than leaving chart users to discover it and pass it through extraArgs.
func TestEveryExporterFlagIsHandledByTheChart(t *testing.T) {
	help := helpText(t)
	var flags []string
	for _, match := range regexp.MustCompile(`(?m)^  -([a-z.-]+)`).FindAllStringSubmatch(help, -1) {
		flags = append(flags, "--"+match[1])
	}
	if len(flags) == 0 {
		t.Fatal("the exporter lists no flags")
	}
	rendered := map[string]bool{}
	for _, line := range argLines(readChartFile(t, "templates/deployment.yaml")) {
		for _, match := range flagReference.FindAllString(line, -1) {
			rendered[match] = true
		}
	}
	oneShot := map[string]bool{}
	helpers := readChartFile(t, "templates/_helpers.tpl")
	start := strings.Index(helpers, "{{- $oneShot := dict")
	if start < 0 {
		t.Fatal("the extraArgs guard no longer lists the one-shot flags")
	}
	block, _, _ := strings.Cut(helpers[start:], "-}}")
	for _, match := range regexp.MustCompile(`"(--[a-z][a-z0-9.-]*)"`).FindAllStringSubmatch(block, -1) {
		oneShot[match[1]] = true
	}
	known := map[string]bool{"--help": true, "--h": true}
	for _, flag := range flags {
		known[flag] = true
		switch {
		case rendered[flag] && oneShot[flag]:
			t.Errorf("%s is both rendered by the chart and refused as a one-shot flag", flag)
		case !rendered[flag] && !oneShot[flag]:
			t.Errorf("the exporter has %s, but the chart neither renders it from a value nor refuses it in extraArgs", flag)
		}
	}
	for flag := range oneShot {
		if !known[flag] {
			t.Errorf("the chart refuses %s, which the exporter does not have", flag)
		}
	}
}

// The values behind the flags added for them default to what the exporter
// does without them, but for the limits, which are for the chart's memory
// limit.
func TestServerFlagValuesDefaults(t *testing.T) {
	values := readChartFile(t, "values.yaml")
	for _, line := range []string{"\n  logLevel: info\n", "\n  probeTimeoutOffset: \"\"\n", "\n  probeDefaultTimeout: \"\"\n", "\n  probeMaxTimeout: \"\"\n", "\n  probeMaxConcurrent: 64\n", "\n  pythonMaxWorkers: 24\n", "\n    memory: 512Mi\n"} {
		if !strings.Contains(values, line) {
			t.Errorf("values.yaml lacks %q", strings.TrimSpace(line))
		}
	}
	deployment := readChartFile(t, "templates/deployment.yaml")
	// Unset, --probe.timeout-offset is left out, so an image that predates the
	// flag still starts.
	if !strings.Contains(deployment, `{{- with (include "prometheus-universal-exporter.probeTimeoutOffset" .) }}`) {
		t.Error("--probe.timeout-offset must only be rendered when server.probeTimeoutOffset is set")
	}
	if !strings.Contains(deployment, `{{- with (include "prometheus-universal-exporter.probeDefaultTimeout" .) }}`) {
		t.Error("--probe.default-timeout must only be rendered when server.probeDefaultTimeout is set")
	}
}

// The Go memory limit is a share of the container's, which the exporter
// reads itself: the chart renders the ratio as a flag, on by default.
func TestTheChartSetsTheGoMemoryLimitRatio(t *testing.T) {
	deployment := readChartFile(t, "templates/deployment.yaml")
	if !strings.Contains(deployment, `{{- with (include "prometheus-universal-exporter.memoryLimitRatio" .) }}`) {
		t.Error("the Deployment does not render --runtime.memory-limit-ratio from goMemLimit")
	}
	if strings.Contains(deployment, "GOMEMLIMIT") {
		t.Error("the Deployment still sets GOMEMLIMIT to the whole memory limit")
	}
	if !strings.Contains(readChartFile(t, "values.yaml"), "\ngoMemLimit:\n  enabled: true\n  ratio: 0.8\n") {
		t.Error("goMemLimit must default to enabled with ratio 0.8")
	}
}

// The probes' timings come from values, with some slack for liveness, and
// the check itself stays the chart's; the allocator's as the exporter's.
func TestTheProbesTimingsAreValues(t *testing.T) {
	values := readChartFile(t, "values.yaml")
	for _, want := range []string{
		"\nlivenessProbe:\n  periodSeconds: 10\n  timeoutSeconds: 3\n  failureThreshold: 5\n",
		"\nreadinessProbe:\n  periodSeconds: 10\n  timeoutSeconds: 3\n  failureThreshold: 3\n",
		"\n  livenessProbe:\n    periodSeconds: 10\n    timeoutSeconds: 3\n    failureThreshold: 5\n",
		"\n  readinessProbe:\n    periodSeconds: 10\n    timeoutSeconds: 3\n    failureThreshold: 3\n",
	} {
		if !strings.Contains(values, want) {
			t.Errorf("values.yaml lacks %q", want)
		}
	}
	deployment := readChartFile(t, "templates/deployment.yaml")
	for _, want := range []string{
		"httpGet: {path: /health, port: http}\n            {{- end }}\n            {{- with .Values.livenessProbe }}",
		"httpGet: {path: /ready, port: http}\n            {{- end }}\n            {{- with .Values.readinessProbe }}",
		`"prometheus-universal-exporter.validateProbe" (list "livenessProbe" .Values.livenessProbe)`,
		`"prometheus-universal-exporter.validateProbe" (list "readinessProbe" .Values.readinessProbe)`,
	} {
		if !strings.Contains(deployment, want) {
			t.Errorf("the Deployment lacks %q", want)
		}
	}
	allocator := readChartFile(t, "templates/allocator-deployment.yaml")
	for _, want := range []string{
		"httpGet: {path: /health, port: http}\n            {{- end }}\n            {{- with $allocator.livenessProbe }}",
		"httpGet: {path: /ready, port: http}\n            {{- end }}\n            {{- with $allocator.readinessProbe }}",
		`"prometheus-universal-exporter.validateProbe" (list "allocator.livenessProbe" $allocator.livenessProbe)`,
		`"prometheus-universal-exporter.validateProbe" (list "allocator.readinessProbe" $allocator.readinessProbe)`,
	} {
		if !strings.Contains(allocator, want) {
			t.Errorf("the allocator's Deployment lacks %q", want)
		}
	}
}

// The PodDisruptionBudget is optional, off by default, selects the
// Deployment's pods and takes one of minAvailable and maxUnavailable.
func TestThePodDisruptionBudget(t *testing.T) {
	pdb := readChartFile(t, "templates/poddisruptionbudget.yaml")
	deployment := readChartFile(t, "templates/deployment.yaml")
	for _, want := range []string{
		"{{- if .Values.podDisruptionBudget.enabled }}",
		"apiVersion: policy/v1\nkind: PodDisruptionBudget",
		"sets both minAvailable and maxUnavailable",
		`maxUnavailable: {{ if kindIs "invalid" $pdb.maxUnavailable }}1{{ else }}{{ include "prometheus-universal-exporter.budgetCount" (list "podDisruptionBudget.maxUnavailable" $pdb.maxUnavailable) }}{{ end }}`,
		"app.kubernetes.io/name: {{ include \"prometheus-universal-exporter.name\" . | quote }}\n      app.kubernetes.io/instance: {{ .Release.Name | quote }}",
	} {
		if !strings.Contains(pdb, want) {
			t.Errorf("the PodDisruptionBudget lacks %q", want)
		}
	}
	if !strings.Contains(deployment, "app.kubernetes.io/name: {{ include \"prometheus-universal-exporter.name\" . | quote }}\n      app.kubernetes.io/instance: {{ .Release.Name | quote }}") {
		t.Error("the Deployment's selector changed; the PodDisruptionBudget must select the same pods")
	}
	if !strings.Contains(readChartFile(t, "values.yaml"), "\npodDisruptionBudget:\n  enabled: false\n") {
		t.Error("podDisruptionBudget must be disabled by default")
	}
}

// Every replica scrapes every static target, which the chart says in its
// notes when it renders more than one or autoscales, naming the targets
// exported over OTLP.
func TestTheChartWarnsAboutReplicatedStaticTargets(t *testing.T) {
	notes := readChartFile(t, "templates/NOTES.txt")
	for _, want := range []string{
		"{{- if or (gt $replicas 1) .Values.autoscaling.enabled }}",
		"{{- $replicas = int .Values.autoscaling.maxReplicas }}",
		`(get . "export_via_otlp")`,
		"OTLP once per replica, as duplicate series",
	} {
		if !strings.Contains(notes, want) {
			t.Errorf("NOTES.txt lacks %q", want)
		}
	}
}

// The autoscaler, a HorizontalPodAutoscaler or a KEDA ScaledObject, is
// optional, scales the Deployment, and then owns its replica count.
func TestTheAutoscalers(t *testing.T) {
	const scaled = "kind: Deployment\n    name: {{ include \"prometheus-universal-exporter.fullname\" . | quote }}"
	for file, wants := range map[string][]string{
		"templates/horizontalpodautoscaler.yaml": {
			`{{- if eq (include "prometheus-universal-exporter.autoscaler" .) "hpa" }}`,
			`{{- include "prometheus-universal-exporter.validateAutoscaling" . }}`,
			"apiVersion: autoscaling/v2\nkind: HorizontalPodAutoscaler", scaled,
		},
		"templates/scaledobject.yaml": {
			`{{- if eq (include "prometheus-universal-exporter.autoscaler" .) "keda" }}`,
			`{{- include "prometheus-universal-exporter.validateAutoscaling" . }}`,
			"apiVersion: keda.sh/v1alpha1\nkind: ScaledObject", scaled,
		},
	} {
		text := readChartFile(t, file)
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", file, want)
			}
		}
	}
	if !strings.Contains(readChartFile(t, "templates/deployment.yaml"), "{{- if not .Values.autoscaling.enabled }}") {
		t.Error("the Deployment renders replicas under autoscaling")
	}
	if !strings.Contains(readChartFile(t, "values.yaml"), "\nautoscaling:\n  enabled: false\n") {
		t.Error("autoscaling must be disabled by default")
	}
}

// tableFlags returns the exporter flags named in the rows of the first
// Markdown table after heading in text, a row being a line that starts with
// a value in backquotes.
func tableFlags(t *testing.T, name, text, heading string) map[string]bool {
	t.Helper()
	_, section, found := strings.Cut(text, heading)
	if !found {
		t.Fatalf("%s has no %q", name, strings.TrimSpace(heading))
	}
	flags := map[string]bool{}
	inTable := false
	for line := range strings.SplitSeq(section, "\n") {
		if !strings.HasPrefix(line, "|") {
			if inTable {
				break
			}
			continue
		}
		inTable = true
		if strings.HasPrefix(line, "| `") {
			for _, flag := range flagReference.FindAllString(line, -1) {
				flags[flag] = true
			}
		}
	}
	if len(flags) == 0 {
		t.Fatalf("%s: the table after %q names no flags", name, strings.TrimSpace(heading))
	}
	return flags
}

// The chart README says every flag a serving exporter takes has a value, and
// lists them in a table; the specification holds the same table as the
// requirement. Both left flags out, --web.static-targets-path and
// --runtime.memory-limit-ratio among them, and the README's list of the
// one-shot flags, which have no value, left out --print-schema=static-targets.
// The tables name exactly the flags the Deployment renders, and the one-shot
// sentence every other flag the exporter defines, so a flag added to the
// exporter or to the chart cannot be left out of either again.
func TestChartFlagTablesListEveryFlag(t *testing.T) {
	var flags []string
	for _, match := range regexp.MustCompile(`(?m)^  -([a-z.-]+)`).FindAllStringSubmatch(helpText(t), -1) {
		flags = append(flags, "--"+match[1])
	}
	if len(flags) == 0 {
		t.Fatal("the exporter lists no flags")
	}
	rendered := map[string]bool{}
	for _, line := range argLines(readChartFile(t, "templates/deployment.yaml")) {
		for _, match := range flagReference.FindAllString(line, -1) {
			rendered[match] = true
		}
	}
	readme := readChartFile(t, "README.md")
	tables := map[string]map[string]bool{
		"the chart README":            tableFlags(t, "the chart README", readme, "\n### Exporter flags\n"),
		"docs/SPECIFICATION-CHART.md": tableFlags(t, "docs/SPECIFICATION-CHART.md", docText(t, "docs/SPECIFICATION-CHART.md"), "\n### 33.10 Helm values\n"),
	}
	oneShot := ""
	for line := range strings.SplitSeq(readme, "\n") {
		if strings.HasPrefix(line, "The one-shot flags") {
			oneShot = line
		}
	}
	if oneShot == "" {
		t.Fatal("the chart README no longer has its sentence listing the one-shot flags")
	}
	for _, flag := range flags {
		for name, table := range tables {
			if rendered[flag] && !table[flag] {
				t.Errorf("the chart renders %s from a value, but the flag table of %s does not list it", flag, name)
			}
		}
		if !rendered[flag] && !strings.Contains(oneShot, "`"+flag+"`") {
			t.Errorf("the exporter has the one-shot flag %s, which the chart README's list of them leaves out", flag)
		}
	}
	for name, table := range tables {
		for flag := range table {
			if !rendered[flag] {
				t.Errorf("the flag table of %s lists %s, which the chart does not render", name, flag)
			}
		}
	}
}

// A monitor is named after its entry's name, which the values schema
// requires, so the monitor templates carry no other name for one: the
// fallback made of the entry's index could never render, and the
// specification called the name optional beside the rule requiring it.
func TestMonitorTemplatesNameAMonitorAfterItsEntry(t *testing.T) {
	for _, name := range []string{"templates/servicemonitor.yaml", "templates/podmonitor.yaml"} {
		template := readChartFile(t, name)
		if !strings.Contains(template, `  name: "{{ include "prometheus-universal-exporter.fullname" $root }}-{{ $monitor.name }}"`+"\n") {
			t.Errorf("%s does not name a probe monitor <fullname>-<name>", name)
		}
		for _, fallback := range []string{"-monitor-", "$index }}{{ end }}"} {
			if strings.Contains(template, fallback) {
				t.Errorf("%s still holds a fallback name for a monitor without one (%q), which the schema never lets through", name, fallback)
			}
		}
		// Both templates check and render the credential the same way.
		if !strings.Contains(template, `include "prometheus-universal-exporter.monitorAuth" (list $root $monitor)`) {
			t.Errorf("%s does not render the monitor's credential through the shared check", name)
		}
	}
	var schema struct {
		Properties struct {
			Monitors struct {
				Items struct {
					Required []string `json:"required"`
				} `json:"items"`
			} `json:"monitors"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(readChartFile(t, "values.schema.json")), &schema); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(schema.Properties.Monitors.Items.Required, "name") {
		t.Errorf("the values schema no longer requires a monitor's name: %v", schema.Properties.Monitors.Items.Required)
	}
	if spec := docText(t, "docs/SPECIFICATION-CHART.md"); strings.Contains(spec, "unique optional resource name") {
		t.Error("the specification still calls a monitor's name optional")
	}
}

// The static target example in values.yaml's comments is one document, and
// one the exporter takes: its last lines, the target's labels and otlp
// settings, had drifted below the monitor values, where they read as a
// comment on those and left the example above them cut short; and put back,
// they lacked the export_via_otlp the exporter requires beside a target's
// otlp settings.
func TestTheStaticTargetExampleInTheValuesIsWhole(t *testing.T) {
	values := readChartFile(t, "values.yaml")
	_, rest, found := strings.Cut(values, "\n  # Example:\n  # data: |\n")
	if !found {
		t.Fatal("values.yaml no longer shows an example static target document")
	}
	var example strings.Builder
	for _, line := range strings.SplitAfter(rest, "\n") {
		text, commented := strings.CutPrefix(line, "  #   ")
		if !commented {
			break
		}
		example.WriteString(text)
	}
	// As the exporter reads the document, so a key it does not know, or a
	// target it would refuse, fails here.
	document, err := config.LoadStaticTargets(testutil.WriteIn(t, t.TempDir(), "static-targets.yaml", example.String()))
	if err == nil {
		err = config.ValidateStaticTargets(document)
	}
	if err != nil {
		t.Fatalf("the exporter does not take the example: %v\n%s", err, example.String())
	}
	if len(document.Targets) != 1 {
		t.Fatalf("the example has %d targets, want 1:\n%s", len(document.Targets), example.String())
	}
	target := document.Targets[0]
	if target.Name == "" || target.Collector == "" || target.Target == "" || target.Request.Path == "" || target.Labels["region"] == "" || !target.ExportViaOTLP || target.OTLP.ServiceName == "" {
		t.Errorf("the example's target is cut short: %+v", target)
	}
	// Nothing commented trails the monitor values.
	_, after, found := strings.Cut(values, "\n    targets: []\n")
	if !found {
		t.Fatal("values.yaml no longer ends staticTargets.monitor with targets")
	}
	if strings.HasPrefix(after, "  #") {
		line, _, _ := strings.Cut(after, "\n")
		t.Errorf("a commented line follows the monitor values, belonging to nothing there: %q", line)
	}
}
