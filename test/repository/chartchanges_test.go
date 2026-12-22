package repository

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Artifact Hub shows a chart version's changelog from its
// artifacthub.io/changes annotation, not from CHANGELOG.md, so
// release-chart.yml writes the release's section into Chart.yaml with
// tools/chart-changes.py before it checks and packages the chart.

const chartChangesTool = "tools/chart-changes.py"

// artifactHubChange is a change of the annotation, as Artifact Hub reads it.
type artifactHubChange struct {
	Kind        string `yaml:"kind"`
	Description string `yaml:"description"`
	Links       []struct {
		Name string `yaml:"name"`
		URL  string `yaml:"url"`
	} `yaml:"links"`
}

// chartChanges runs the tool on a copy of Chart.yaml for version and
// changelog, and returns the copy's changes, the tool's error output and
// its exit status.
func chartChanges(t *testing.T, version, changelog string) ([]artifactHubChange, string, int) {
	t.Helper()
	chart := filepath.Join(t.TempDir(), "Chart.yaml")
	if err := os.WriteFile(chart, []byte(read(t, chartDir+"Chart.yaml")), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", chartChangesTool, version, chart, changelog)
	var errOut strings.Builder
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, errOut.String(), exit.ExitCode()
		}
		t.Fatal(err)
	}
	var written struct {
		Version     string            `yaml:"version"`
		Annotations map[string]string `yaml:"annotations"`
	}
	if err := yaml.Unmarshal([]byte(read(t, chart)), &written); err != nil {
		t.Fatalf("the Chart.yaml written does not parse: %v", err)
	}
	var changes []artifactHubChange
	if err := yaml.Unmarshal([]byte(written.Annotations["artifacthub.io/changes"]), &changes); err != nil {
		t.Fatalf("the annotation written does not parse: %v", err)
	}
	return changes, errOut.String(), 0
}

// The section's lines are the changes: What changed for you of the kind
// changed, New added and Fixed fixed, a line wrapped over several one
// change, its links its links, one into the repository made a URL on main,
// and written as their text in the description.
func TestTheChartChangesAreTheChangelogsSection(t *testing.T) {
	changelog := filepath.Join(t.TempDir(), "CHANGELOG.md")
	const text = "# Changelog\n\n## Unreleased\n\n### What changed for you\n\n- Nothing; you can upgrade without changes.\n\n" +
		"## chart 9.1.0\n\n### What changed for you\n\n- Deploys exporter 9.1.0: read its `### What changed for you`\n  before upgrading.\n\n" +
		"### New\n\n- `server.x` renders `--x`\n  ([Probe deadlines](docs/RUNNING.md#probe-deadlines)).\n\n### Fixed\n\n- A \"quoted\" fix, see [the spec](https://example.com/spec).\n\n" +
		"## chart 9.0.0\n\n### What changed for you\n\n- Nothing; you can upgrade without changes.\n"
	if err := os.WriteFile(changelog, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	changes, stderr, status := chartChanges(t, "9.1.0", changelog)
	if status != 0 {
		t.Fatalf("exit %d: %s", status, stderr)
	}
	if len(changes) != 3 {
		t.Fatalf("changes %+v, want the section's three", changes)
	}
	if c := changes[0]; c.Kind != "changed" || c.Description != "Deploys exporter 9.1.0: read its `### What changed for you` before upgrading." || len(c.Links) != 0 {
		t.Errorf("the first change is %+v", c)
	}
	if c := changes[1]; c.Kind != "added" || c.Description != "`server.x` renders `--x` (Probe deadlines)." || len(c.Links) != 1 ||
		c.Links[0].Name != "Probe deadlines" || c.Links[0].URL != "https://github.com/eenchev/prometheus-universal-exporter/blob/main/docs/RUNNING.md#probe-deadlines" {
		t.Errorf("the second change is %+v", c)
	}
	if c := changes[2]; c.Kind != "fixed" || c.Description != `A "quoted" fix, see the spec.` || len(c.Links) != 1 || c.Links[0].URL != "https://example.com/spec" {
		t.Errorf("the third change is %+v", c)
	}
	for version, want := range map[string]string{"9.2.0": `has no '## chart 9.2.0' section`, "9.1": "is not a MAJOR.MINOR.PATCH version"} {
		if _, stderr, status := chartChanges(t, version, changelog); status == 0 || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d, %q, want it refused saying %q", version, status, stderr, want)
		}
	}
}

// The chart's own version has its changes from CHANGELOG.md, so its release
// writes them, and Chart.yaml has none written by hand, which the tool
// would refuse: CHANGELOG.md is the one place they are written.
func TestTheChartsVersionHasItsChangesForArtifactHub(t *testing.T) {
	chart := readChartMetadata(t)
	if _, ok := chart.Annotations["artifacthub.io/changes"]; ok {
		t.Errorf("Chart.yaml sets artifacthub.io/changes; the chart's release writes it from CHANGELOG.md (%s)", chartChangesTool)
	}
	changes, stderr, status := chartChanges(t, chart.Version, "CHANGELOG.md")
	if status != 0 || len(changes) == 0 {
		t.Fatalf("chart %s: exit %d: %s", chart.Version, status, stderr)
	}
	for _, c := range changes {
		if c.Kind == "" || c.Description == "" {
			t.Errorf("chart %s: a change is %+v", chart.Version, c)
		}
	}
}

// The chart's release writes the changes after it has read its version and
// before it checks the chart and packages it, so what is pushed carries them.
func TestTheChartReleaseWritesItsChanges(t *testing.T) {
	workflow := read(t, ".github/workflows/release-chart.yml")
	write := strings.Index(workflow, "python3 "+chartChangesTool+` "$VERSION" charts/prometheus-universal-exporter/Chart.yaml`)
	version := strings.Index(workflow, "id: version")
	lint := strings.Index(workflow, "helm lint charts/prometheus-universal-exporter")
	pack := strings.Index(workflow, "helm package charts/prometheus-universal-exporter")
	if write < 0 || version < 0 || lint < 0 || pack < 0 || version >= write || write >= lint || lint >= pack {
		t.Errorf("release-chart.yml writes the changes at %d, reads the version at %d, lints at %d and packages at %d; want them written after the version and before the lint and the package", write, version, lint, pack)
	}
}
