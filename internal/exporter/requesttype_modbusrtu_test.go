//go:build request_type_modbusrtu

package exporter

import (
	"encoding/binary"
	"io"
	"net"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// rtuCRC is Modbus RTU's CRC-16 of b.
func rtuCRC(b []byte) uint16 {
	sum := uint16(0xFFFF)
	for _, c := range b {
		sum ^= uint16(c)
		for range 8 {
			if sum&1 != 0 {
				sum = sum>>1 ^ 0xA001
			} else {
				sum >>= 1
			}
		}
	}
	return sum
}

// A modbusrtu collector's probe through a gateway gives the series its jq
// rules read from the document of the values, its label values filled from
// the probe; the per-request self-metrics label the scrape with
// modbusrtu://host:port/unit and READ, and its reads are counted.
func TestAModbusRTUCollectorProbe(t *testing.T) {
	stub := testutil.NewTCPStub(t, func(conn net.Conn) {
		frame := make([]byte, 8)
		for {
			if _, err := io.ReadFull(conn, frame); err != nil {
				return
			}
			// Two registers, 0x0001 0x86A0: 100000 as a u32.
			answer := []byte{frame[0], frame[1], 4, 0x00, 0x01, 0x86, 0xA0}
			answer = binary.LittleEndian.AppendUint16(answer, rtuCRC(answer))
			_, _ = conn.Write(answer)
		}
	})
	server := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: meter
    request:
      type: modbusrtu
      read:
        - name: energy
          table: input
          address: 72
          type: u32
    transform:
      type: jq
    metrics:
      - name: meter_energy_watt_hours_total
        type: counter
        expression: .energy
        labels:
          - name: site
            value: "{{param_site}}"
  - name: meterpy
    request:
      type: modbusrtu
      read:
        - name: energy
          type: u32
    transform:
      type: python
      script: |
        metric(name="meter_energy_kwh", type="gauge", value=data["energy"] / 1000)
    metrics: []
`)
	checkTypeProbe(t, server, typeProbe{
		query:     "/probe?collector=meter&param_site=berlin&target=modbusrtu://" + stub.Addr + "/3",
		series:    `meter_energy_watt_hours_total{site="berlin"} 100000`,
		refused:   "/probe?collector=meter&param_site=berlin&target=modbusrtu://" + stub.Addr + "/248",
		refusedAs: "a unit that is none",
		scrape:    `http_exporter_scrapes_total{collector="meter",http_method="READ",url="modbusrtu://` + stub.Addr + `/3"} 1`,
		counted:   []string{`http_exporter_modbusrtu_reads_total{collector="meter"}`},
		present:   []string{`http_exporter_modbusrtu_exceptions_total{collector="meter"}`, `http_exporter_modbusrtu_crc_errors_total{collector="meter"}`},
	})
	// A python transform reads the document as data.
	checkPythonProbe(t, server, "/probe?collector=meterpy&target="+stub.Addr, "meter_energy_kwh 100")
}
