package repository

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// chartNameValues, with one of the two below, are the values under which the
// chart renders every kind of object it has.
const chartNameValues = `
sshAuth: {enabled: true, secretName: s, privateKeyKey: k, knownHosts: "h ssh-ed25519 AAAA"}
ingress: {enabled: true, className: "7", tls: [{secretName: x, hosts: [exporter.example.com]}]}
exposure: {allowWithoutWebAuth: true}
networkPolicy: {enabled: true}
podDisruptionBudget: {enabled: true}
kubernetesAccess: {enabled: true, namespaces: ["1", "2"], rules: [{apiGroups: [""], resources: [pods]}]}
topologySpreadConstraints: [{maxSkew: 1, topologyKey: zone, whenUnsatisfiable: ScheduleAnyway}]
`

// chartNameMonitors adds static targets, monitors and probes, and
// chartNameAllocator the target allocator, which takes their place.
const chartNameMonitors = `
staticTargets:
  enabled: true
  data: |
    targets:
      - {name: a, collector: example, target: "http://x"}
monitors:
  - {name: a, enabled: true, type: service, collector: example}
  - {name: "01", enabled: true, type: pod, collector: example}
probes:
  - {name: "02", collector: example, targets: ["https://a.b"]}
`

const chartNameAllocator = `
allocator: {enabled: true, replicas: 3, serviceMonitor: {enabled: true}, networkPolicy: {enabled: true}}
autoscaling: {enabled: true, type: keda}
`

// Whatever a release, a namespace or an override of a name is called, the
// chart's names, labels and namespaces are strings: Kubernetes allows names
// YAML reads as a number, a boolean, a null or a time, and refuses a label
// or a name that is not a string.
func TestChartNamesAreStringsWhateverTheyAreCalled(t *testing.T) {
	helm := requireHelm(t)
	values := map[string]string{"exporter": chartNameValues + chartNameMonitors, "allocator": chartNameValues + chartNameAllocator}
	values["hpa"] = strings.Replace(values["allocator"], "type: keda", "type: hpa", 1)
	for which, text := range values {
		file := filepath.Join(t.TempDir(), which+".yaml")
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"123", "1e3", "0x1f", "true", "no", "null", "2024-01-02"} {
			// A fullnameOverride may not begin with a digit
			// (TestChartNamesFollowTheRelease).
			fullname := name
			if name[0] >= '0' && name[0] <= '9' {
				fullname = "null"
			}
			for how, args := range map[string][]string{
				"release":  {"--namespace", name},
				"override": {"--set-string", "fullnameOverride=" + fullname + ",nameOverride=" + name + ",namespaceOverride=" + name + ",serviceAccount.name=" + name},
			} {
				release := "test"
				if how == "release" {
					release = name
				}
				kinds := map[string]bool{}
				for _, doc := range renderedDocumentsAs(t, helm, release, append([]string{"-f", file}, args...)...) {
					kind := path(doc, "kind").Value
					kinds[kind] = true
					for _, wrong := range notStrings(doc, kind) {
						t.Errorf("%s, %s %s: %s", which, how, name, wrong)
					}
				}
				if len(kinds) < 10 {
					t.Errorf("%s: only %d kinds rendered: %v", which, len(kinds), kinds)
				}
			}
		}
	}
}

// notStrings lists the names, namespaces and labels under node that are not
// strings to the YAML 1.1 reader Kubernetes' tools have: plain scalars that
// either it or YAML 1.2 reads as something else.
func notStrings(node *yaml.Node, where string) []string {
	var wrong []string
	if node.Kind == yaml.SequenceNode {
		for i, item := range node.Content {
			wrong = append(wrong, notStrings(item, fmt.Sprintf("%s[%d]", where, i))...)
		}
	}
	if node.Kind != yaml.MappingNode {
		return wrong
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		at := where + "." + key
		named := key == "name" || key == "namespace" || key == "serviceAccountName" || key == "secretName" || key == "ingressClassName" ||
			strings.HasPrefix(key, "app.kubernetes.io/")
		if named && value.Kind == yaml.ScalarNode && value.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
			old := map[string]bool{"y": true, "n": true, "yes": true, "no": true, "on": true, "off": true}
			if value.ShortTag() != "!!str" || old[strings.ToLower(value.Value)] {
				wrong = append(wrong, fmt.Sprintf("%s is %s, not a string", at, value.Value))
			}
		}
		wrong = append(wrong, notStrings(value, at)...)
	}
	return wrong
}
