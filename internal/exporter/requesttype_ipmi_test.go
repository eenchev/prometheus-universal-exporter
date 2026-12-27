//go:build request_type_ipmi

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/ipmitest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// An ipmi collector's probe gives the series its jq rules read from the
// document of the BMC's answers, a sensor's value by its name and type and
// whether the chassis is powered on, with a label value filled from the
// probe; the verbose self-metrics label the scrape with ipmi://host:port
// and RMCP+; and a python transform reads the document as data.
func TestAnIPMICollectorProbe(t *testing.T) {
	bmc := ipmitest.Start(t)
	bmc.AddRecords(ipmitest.FullRecord(ipmitest.Sensor{ID: 1, Number: 1, Type: 0x01, Reading: 0x01, Unit: 1, M: 1, Name: "CPU Temp"}))
	bmc.Edit(func(b *ipmitest.BMC) { b.Readings[1] = []byte{45, 0xc0, 0x00} })
	password := testutil.WriteFile(t, "password", "secret\n")
	server := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: bmc
    request:
      type: ipmi
      username: monitor
      password_file: `+password+`
      reports: [sensors, chassis]
    transform:
      type: jq
    metrics:
      - name: ipmi_sensor_value
        items: .sensors[]
        expression: .value
        labels:
          - name: name
            expression: .name
          - name: type
            expression: .type
          - name: rack
            value: "{{param_rack}}"
      - name: ipmi_chassis_power_on
        expression: .chassis.power_on
  - name: device
    request:
      type: ipmi
      username: monitor
      password_file: `+password+`
      reports: [sel]
    transform:
      type: python
      script: |
        metric(name="ipmi_sel_entries", type="gauge", value=data["sel"]["entries"], labels={"ipmi": data["device"]["ipmi_version"]})
    metrics: []
`)
	checkTypeProbe(t, server, typeProbe{
		query:     "/probe?collector=bmc&param_rack=r1&target=" + bmc.Addr,
		series:    "ipmi_chassis_power_on 1\n" + `ipmi_sensor_value{name="CPU Temp",rack="r1",type="temperature"} 45`,
		refused:   "/probe?collector=bmc&param_rack=r1&target=ipmi://" + bmc.Addr,
		refusedAs: "a target with a scheme",
		scrape:    `http_exporter_scrapes_total{collector="bmc",http_method="RMCP+",url="ipmi://` + bmc.Addr + `"} 1`,
		present:   []string{`http_exporter_ipmi_session_failures_total{collector="bmc"}`, `http_exporter_ipmi_sensor_read_errors_total{collector="bmc"}`},
	})
	checkPythonProbe(t, server, "/probe?collector=device&target="+bmc.Addr, `ipmi_sel_entries{ipmi="2.0"} 12`)
}
