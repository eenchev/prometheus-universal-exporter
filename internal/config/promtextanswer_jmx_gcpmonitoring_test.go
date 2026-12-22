//go:build request_type_jmx && request_type_gcpmonitoring

package config

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A collector whose answer is Prometheus text the exporter makes, jmx's with
// request.format jmx_exporter and gcpmonitoring's with stackdriver_exporter or
// prometheus, decodes it with prometheus when decoder.type is auto, so a
// transform that cannot read that is refused when the configuration loads
// rather than failing every scrape. The advice does not name another
// decoder.type, which such a collector refuses.
func TestAPromTextAnswerTheTransformCannotReadIsRefused(t *testing.T) {
	for request, want := range map[string]string{
		"{type: jmx, format: jmx_exporter}": `collector "a" decodes with prometheus, chosen by request.format jmx_exporter, which answers Prometheus text, as decoder.type is auto, which its jq transform cannot read: it reads json, yaml, graphite, ndjson, sse, logfmt, toml, ini, influx, binary, protobuf or none; give the transform a pre_script that leaves its rules a mapping or a list, or use a transform that reads prometheus: python or prometheus`,
		"{type: gcpmonitoring, format: stackdriver_exporter, metrics: [{prefix: compute.googleapis.com/}]}": `chosen by request.format stackdriver_exporter, which answers Prometheus text, as decoder.type is auto, which its jq transform cannot read`,
		"{type: gcpmonitoring, format: prometheus, promql: [{query: up}]}":                                  `chosen by request.format prometheus, which answers Prometheus text`,
		"{type: jmx}": "",
		"{type: gcpmonitoring, metrics: [{prefix: compute.googleapis.com/}]}": "",
	} {
		doc := "collectors:\n  - name: a\n    request: " + request + "\n    transform: {type: jq}\n    metrics: [{name: v, expression: .v}]\n"
		_, err := Load(testutil.WriteFile(t, "config.yaml", doc))
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", request, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want an error holding %q", request, err, want)
		}
		if want == "" {
			continue
		}
		// A jq transform with a pre_script, and a prometheus transform,
		// read it.
		for _, transform := range []string{"{type: jq, pre_script: 'data = {}'}", "{type: prometheus}"} {
			doc := "collectors:\n  - name: a\n    request: " + request + "\n    transform: " + transform + "\n"
			if strings.Contains(transform, "jq") {
				doc += "    metrics: [{name: v, expression: .v}]\n"
			}
			if _, err := Load(testutil.WriteFile(t, "config.yaml", doc)); err != nil {
				t.Errorf("%s with %s: %v", request, transform, err)
			}
		}
	}
}
