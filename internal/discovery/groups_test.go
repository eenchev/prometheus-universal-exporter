package discovery

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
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
