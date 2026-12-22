package discovery

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Target groups are one list: what follows it is refused, not dropped, as
// the targets of a second YAML document would be.
func TestTargetGroupsAreOneList(t *testing.T) {
	for _, raw := range []string{`[{"targets":["a:1"]}]]`, `[{"targets":["a:1"]}]}`, `[] []`} {
		if _, err := ParseGroupsJSON([]byte(raw)); err == nil || !strings.Contains(err.Error(), "more follows the list") {
			t.Errorf("%s: %v", raw, err)
		}
	}
	if groups, err := ParseGroupsJSON([]byte("[{\"targets\":[\"a:1\"]}]\n")); err != nil || len(groups) != 1 {
		t.Errorf("%v, %v", groups, err)
	}
	if _, err := ParseGroupsYAML([]byte("- targets: [a:1]\n---\n- targets: [b:1]\n")); err == nil || !strings.Contains(err.Error(), "more than one YAML document") {
		t.Errorf("two YAML documents: %v", err)
	}
	for raw, want := range map[string]int{"": 0, "# none yet\n": 0, "---\n- targets: [a:1]\n": 1} {
		if groups, err := ParseGroupsYAML([]byte(raw)); err != nil || len(groups) != want {
			t.Errorf("%q: %v, %v", raw, groups, err)
		}
	}
}

// A panic of an ask is its failure, not the end of the process.
func TestASourceThatPanicsFails(t *testing.T) {
	d := &model.DiscoverySource{FileSD: &model.FileSDConfig{Files: []string{filepath.Join(t.TempDir(), "*.json")}}}
	if found, err := Refresh(t.Context(), d, nil, time.Minute, time.Second, 10, slog.Default()); found != nil || err == nil || !strings.HasPrefix(err.Error(), "asking the source panicked: ") {
		t.Errorf("found %v, %v", found, err)
	}
}

// A file read again is parsed only when its content changed, however it is
// written: in place with its size and time kept, or not at all. A file no
// longer matched is forgotten, and one that does not parse leaves what was
// kept of the others.
func TestAFileSDFileIsParsedAgainOnlyWhenItChanged(t *testing.T) {
	dir := t.TempDir()
	a := testutil.WriteIn(t, dir, "a.json", `[{"targets":["a:1"],"labels":{"team":"x"}}]`)
	b := testutil.WriteIn(t, dir, "b.yml", "- targets: [b:1]\n")
	source := &model.FileSDConfig{Files: []string{filepath.Join(dir, "*"), a}}
	var files Files
	refresh := func(want ...string) []TargetGroup {
		t.Helper()
		groups, err := files.Refresh(source)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, g := range groups {
			got = append(got, g.Targets...)
		}
		if !slices.Equal(got, want) || len(files.read) != len(want) {
			t.Fatalf("read %v, kept %d files; want %v", got, len(files.read), want)
		}
		return groups
	}
	first := refresh("a:1", "b:1")
	if again := refresh("a:1", "b:1"); &again[0].Targets[0] != &first[0].Targets[0] || &again[1].Targets[0] != &first[1].Targets[0] {
		t.Error("the files that did not change were parsed again")
	}
	written, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	testutil.WriteIn(t, dir, "a.json", `[{"targets":["a:2"],"labels":{"team":"x"}}]`)
	if err := os.Chtimes(a, written.ModTime(), written.ModTime()); err != nil {
		t.Fatal(err)
	}
	if changed := refresh("a:2", "b:1"); &changed[1].Targets[0] != &first[1].Targets[0] {
		t.Error("the file beside the one that changed was parsed again")
	}
	testutil.WriteIn(t, dir, "a.json", "[")
	for range 2 {
		if _, err := files.Refresh(source); err == nil || !strings.Contains(err.Error(), a) {
			t.Errorf("a file that does not parse: %v", err)
		}
	}
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	if left := refresh("b:1"); &left[0].Targets[0] != &first[1].Targets[0] {
		t.Error("the file left was parsed again")
	}
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	refresh()
}

// kubernetes.port takes the name of a Service's port, up to 63 characters,
// where a container's are held to 15.
func TestAServicesLongPortNameIsTaken(t *testing.T) {
	long := "http-prometheus-metrics"
	if name, _, err := KubernetesPort(&model.KubernetesConfig{Port: long}); err != nil || name != long {
		t.Errorf("%q, %v", name, err)
	}
	if _, _, err := KubernetesPort(&model.KubernetesConfig{Port: strings.Repeat("a", 64)}); err == nil {
		t.Error("a name of 64 characters was taken")
	}
}
