//go:build request_type_opcua

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
)

// An opcua collector's probe gives the series its jq rules read from the
// document of the nodes, its label values filled from the probe; the
// per-request self-metrics label the scrape with the endpoint URL and
// READ, and its requests are counted.
func TestAnOPCUACollectorProbe(t *testing.T) {
	server := opcuawire.NewStandIn(t, func(s *opcuawire.StandIn) {
		s.Values = map[string]any{"ns=2;s=Spindle/Speed": 1200.5}
	})
	exporter := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: mill
    request:
      type: opcua
      nodes:
        - name: speed
          node_id: ns=2;s=Spindle/Speed
    transform:
      type: jq
    metrics:
      - name: mill_spindle_rpm
        expression: .speed
        labels:
          - name: site
            value: "{{param_site}}"
  - name: millpy
    request:
      type: opcua
      nodes:
        - name: speed
          node_id: ns=2;s=Spindle/Speed
    transform:
      type: python
      script: |
        metric(name="mill_spindle_hz", type="gauge", value=data["speed"] / 60)
    metrics: []
`)
	checkTypeProbe(t, exporter, typeProbe{
		query:     "/probe?collector=mill&param_site=berlin&target=" + server.Addr,
		series:    `mill_spindle_rpm{site="berlin"} 1200.5`,
		refused:   "/probe?collector=mill&param_site=berlin&target=http://" + server.Addr,
		refusedAs: "a scheme that is none",
		scrape:    `http_exporter_scrapes_total{collector="mill",http_method="READ",url="opc.tcp://` + server.Addr + `"} 1`,
		counted:   []string{`http_exporter_opcua_requests_total{collector="mill"}`},
		present:   []string{`http_exporter_opcua_bad_values_total{collector="mill"}`},
	})
	checkPythonProbe(t, exporter, "/probe?collector=millpy&target="+server.Addr, "mill_spindle_hz 20.008333333333333")
}
