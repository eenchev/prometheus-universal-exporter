//go:build !select_request_types || request_type_http

package allocator

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Many discovered targets are checked together, and the inputs they make are
// those made when each is checked on its own: the same targets, texts and
// digest, and the same words for each that is refused.
func TestTargetsCheckedTogetherAreAsCheckedAlone(t *testing.T) {
	in, err := LoadInputs(Paths{
		Config: testutil.WriteFile(t, "config.yaml", `collectors:
  - name: c
    request: {type: http}
    transform: {type: prometheus}
`),
		StaticTargets: testutil.WriteFile(t, "targets.yaml", `interval: 1m
discovered_targets:
  - name: node
    collector: c
    target_template: http://{{address}}/metrics
    labels: {team: infra}
    discovery:
      - file_sd: {files: [sd.json]}
`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var list []discovered
	for i := range 2*config.DiscoveredTogether + 40 {
		address := fmt.Sprintf("10.0.%d.%d:9100", i/250, i%250)
		if i == config.DiscoveredTogether+3 {
			address = "bad host:9100"
		}
		list = append(list, discovered{Address: address, Labels: map[string]string{"rack": "yes", "note": "a: 'b'\n#c"}})
	}
	found := sourcesFound{targets: map[string][]discovered{in.discoverySources()[0].key: list}}
	out, skipped, now := in.expand(found, nil)
	alone := map[string]checkedTarget{}
	for _, d := range list {
		c := &candidate{entry: in.entries[0], address: d.Address, target: "http://" + d.Address + "/metrics", labels: d.Labels, name: discovery.Name(in.entries[0].name, d.Address)}
		node := c.node()
		alone[checkedKey(c.entry.name, c.name, c.target, c.labels)] = checkTarget(node, func() (*model.StaticTarget, error) {
			target, err := config.CheckDiscoveredTarget(in.static.head, node)
			if err == nil {
				err = config.ValidateStaticTargetsAgainst(&model.StaticTargetFile{Targets: []model.StaticTarget{*target}}, in.Config)
			}
			return target, err
		})
	}
	want, wantSkipped, wantNow := in.expand(found, alone)
	if len(out.Targets.Targets) != len(list)-1 || !reflect.DeepEqual(out.Targets, want.Targets) || !slices.Equal(out.static.targets, want.static.targets) || out.digest != want.digest {
		t.Errorf("%d targets checked together differ from the %d checked alone", len(out.Targets.Targets), len(want.Targets.Targets))
	}
	if len(skipped) != 1 || !slices.Equal(skipped, wantSkipped) {
		t.Errorf("skipped %q, want %q", skipped, wantSkipped)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(now)), slices.Sorted(maps.Keys(wantNow))) {
		t.Error("the targets remembered differ")
	}
}
