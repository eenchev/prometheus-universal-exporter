package model

import (
	"strings"
	"testing"
)

// The identity is one for configurations a backend takes for one writer, and
// another for each that it can tell apart. Credentials do not count, and an
// export that is off has none.
func TestTheOTLPIdentityIsThatOfTheResourceAndTheEndpoint(t *testing.T) {
	base := func() OTLPConfig {
		return OTLPConfig{Enabled: true, Endpoint: "https://user:secret@otel.example/v1/metrics?token=a", ServiceName: "pue",
			ResourceAttributes: map[string]string{"env": "prod", "zone": "a"}, Headers: map[string]string{"Authorization": "Bearer a"}}
	}
	want := base().Identity()
	if len(want) != OTLPIdentityLength || strings.Trim(want, "0123456789abcdef") != "" {
		t.Fatalf("the identity is %q", want)
	}
	for what, change := range map[string]struct {
		same bool
		by   func(*OTLPConfig)
	}{
		"another header":             {true, func(o *OTLPConfig) { o.Headers = map[string]string{"Authorization": "Bearer b"} }},
		"another password and token": {true, func(o *OTLPConfig) { o.Endpoint = "https://user:other@OTEL.example/v1/metrics?token=b" }},
		"an attribute left empty":    {true, func(o *OTLPConfig) { o.ResourceAttributes["pod"] = "" }},
		"another host":               {false, func(o *OTLPConfig) { o.Endpoint = "https://other.example/v1/metrics" }},
		"another path":               {false, func(o *OTLPConfig) { o.Endpoint = "https://otel.example/tenant/v1/metrics" }},
		"another service":            {false, func(o *OTLPConfig) { o.ServiceName = "other" }},
		"another attribute value":    {false, func(o *OTLPConfig) { o.ResourceAttributes["zone"] = "b" }},
		"an exporter instance": {false, func(o *OTLPConfig) {
			o.ExporterInstance = OTLPExporterInstanceConfig{Enabled: true, Attribute: "pod", Value: "a"}
		}},
		"an exporter instance, not on":  {true, func(o *OTLPConfig) { o.ExporterInstance = OTLPExporterInstanceConfig{Attribute: "pod", Value: "a"} }},
		"an endpoint that is no URL":    {false, func(o *OTLPConfig) { o.Endpoint = "http://a b\x7f" }},
		"an export at another interval": {true, func(o *OTLPConfig) { o.Interval = Duration(1) }},
	} {
		o := base()
		change.by(&o)
		if got := o.Identity(); got == "" || (got == want) != change.same {
			t.Errorf("%s: identity %q against %q, want the same: %v", what, got, want, change.same)
		}
	}
	off := base()
	off.Enabled = false
	if got := off.Identity() + (OTLPConfig{Enabled: true}).Identity(); got != "" {
		t.Errorf("an export that is off, or has no endpoint, has the identity %q", got)
	}
}
