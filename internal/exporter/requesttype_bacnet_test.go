//go:build request_type_bacnet

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/bacnettest"
)

// A bacnet collector's probe gives the series its jq rules read from the
// document of the points, its label values filled from the probe; the
// per-request self-metrics label the scrape with bacnet://host:port and
// READ, and its requests are counted.
func TestABACnetCollectorProbe(t *testing.T) {
	device := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		d.Properties["analog-input:3 present-value"] = bacnettest.Real(21.5)
	})
	server := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: ahu
    request:
      type: bacnet
      points:
        - name: temp
          object: analog-input:3
    transform:
      type: jq
    metrics:
      - name: ahu_temperature_celsius
        expression: .temp
        labels:
          - name: site
            value: "{{param_site}}"
  - name: ahupy
    request:
      type: bacnet
      points:
        - name: temp
          object: analog-input:3
    transform:
      type: python
      script: |
        metric(name="ahu_temperature_kelvin", type="gauge", value=data["temp"] + 273)
    metrics: []
`)
	checkTypeProbe(t, server, typeProbe{
		query:     "/probe?collector=ahu&param_site=berlin&target=" + device.Addr,
		series:    `ahu_temperature_celsius{site="berlin"} 21.5`,
		refused:   "/probe?collector=ahu&param_site=berlin&target=bacnet://" + device.Addr + "/0:0a",
		refusedAs: "a network that is none",
		scrape:    `http_exporter_scrapes_total{collector="ahu",http_method="READ",url="bacnet://` + device.Addr + `"} 1`,
		counted:   []string{`http_exporter_bacnet_requests_total{collector="ahu"}`},
		present:   []string{`http_exporter_bacnet_resends_total{collector="ahu"}`, `http_exporter_bacnet_point_errors_total{collector="ahu"}`},
	})
	checkPythonProbe(t, server, "/probe?collector=ahupy&target="+device.Addr, "ahu_temperature_kelvin 294.5")
}
