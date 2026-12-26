package exporter

import (
	"reflect"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The exporter exports no label, and no OTLP attribute, with an empty
// value. Besides the labels of a collector's series, two things of its own
// had one: an OTLP resource attribute written "", and the target label of
// the health series of a static target that names no target.

// An OTLP resource attribute written "" is the attribute left out, as a
// transform.labels value written "" is the label left out: the
// exporter-wide resource does not carry it, and a static target's sets
// nothing, so that an exporter-wide attribute of the name stays where a
// value that is not empty replaces it. The resource was exported with an
// attribute of no value, and a target's "" emptied the exporter-wide one.
func TestAnOTLPResourceAttributeWrittenEmptyIsLeftOut(t *testing.T) {
	cfg := model.OTLPConfig{ServiceName: "exporter", ResourceAttributes: map[string]string{"deployment.environment": "test", "service.namespace": "", "region": "eu"}}
	if got, want := defaultResourceIdentity(cfg).Attributes, map[string]string{"deployment.environment": "test", "region": "eu"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the exporter-wide resource has the attributes %q, want %q", got, want)
	}
	target := &model.StaticTarget{Name: "eu"}
	target.OTLP.ServiceName, target.OTLP.ResourceAttributes = "legacy", map[string]string{"region": "", "team": "", "deployment.environment": "prod", "zone": "a"}
	identity := targetResource(target, cfg)
	if want := map[string]string{"deployment.environment": "prod", "region": "eu", "zone": "a"}; identity.ServiceName != "legacy" || !reflect.DeepEqual(identity.Attributes, want) {
		t.Errorf("the target's resource is %q with the attributes %q, want legacy with %q", identity.ServiceName, identity.Attributes, want)
	}
	for _, attribute := range identity.attributes() {
		if attribute.Value.StringValue == "" {
			t.Errorf("the resource carries %s without a value", attribute.Key)
		}
	}
	// A resource is known by its attributes: two targets that differ only
	// in an attribute written "" share one.
	other := &model.StaticTarget{Name: "us"}
	other.OTLP.ServiceName, other.OTLP.ResourceAttributes = "legacy", map[string]string{"deployment.environment": "prod", "zone": "a"}
	if identity.key() != targetResource(other, cfg).key() {
		t.Errorf("the resources %q and %q are told apart", identity.key(), targetResource(other, cfg).key())
	}
}

// The health series of a static target that names no target have no target
// label: they had target="", which to Prometheus is no label. A target
// that names one has the label, the target's own labels that have a value
// are added, and no label of the health series is empty, with a target
// address or without.
func TestTheHealthSeriesOfAStaticTargetWithoutATargetHaveNoTargetLabel(t *testing.T) {
	c := &model.Collector{Name: "text"}
	tried := 0
	for _, address := range []string{"", "http://a.example", "http://user:secret@a.example/x?token=t", "a.example:8080"} {
		for _, labels := range []map[string]string{nil, {"team": "core"}, {"team": "", "zone": "a"}, {"target": "mine", "zone": "a"}, {"target": "", "collector": "other"}} {
			tried++
			target := model.StaticTarget{Name: "eu", Target: address, Labels: labels}
			got := staticTargetHealthMetrics(target, c, 1, false, 0.5, time.Unix(1700000000, 0))
			if len(got.Metrics) != 3 {
				t.Fatalf("%d health series", len(got.Metrics))
			}
			for _, m := range got.Metrics {
				for name, value := range m.Labels {
					if value == "" {
						t.Errorf("%q with %q: %s has the label %s empty", address, labels, m.Name, name)
					}
				}
				for name, value := range labels {
					if name != "target" && name != "collector" && value != "" && m.Labels[name] != value {
						t.Errorf("%q with %q: %s has the labels %q, without the target's %s", address, labels, m.Name, m.Labels, name)
					}
				}
			}
			if _, has := got.Metrics[0].Labels["target"]; has != (address != "") {
				t.Errorf("%q with %q: the health series have the labels %q", address, labels, got.Metrics[0].Labels)
			}
		}
	}
	if tried != 20 {
		t.Fatalf("%d targets were tried", tried)
	}
}
