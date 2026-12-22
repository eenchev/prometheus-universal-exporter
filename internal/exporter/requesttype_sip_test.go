//go:build request_type_sip

package exporter

import (
	"net"
	"net/http"
	"strings"
	"testing"
)

// sipTestServer is a SIP server over UDP that answers every OPTIONS with
// status, echoing what a response echoes of its request.
func sipTestServer(t *testing.T, status string) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, from, err := conn.ReadFrom(buffer)
			if err != nil {
				return
			}
			reply := []string{"SIP/2.0 " + status}
			for line := range strings.SplitSeq(string(buffer[:n]), "\r\n") {
				for _, echoed := range []string{"Via:", "From:", "To:", "Call-ID:", "CSeq:"} {
					if strings.HasPrefix(line, echoed) {
						reply = append(reply, line)
					}
				}
			}
			reply = append(reply, "Server: stand-in/1.0", "Allow: INVITE, OPTIONS", "Content-Length: 0", "", "")
			_, _ = conn.WriteTo([]byte(strings.Join(reply, "\r\n")), from)
		}
	}()
	return conn.LocalAddr().String()
}

// A sip collector's probe gives the series its jq rules read from the
// document of the response, the status with the server as a label and a label
// value filled from the probe; a response that is no success is a probe that
// succeeded; the verbose self-metrics label the scrape with sip:// and the
// server; and a python transform reads the document as data.
func TestASIPCollectorProbe(t *testing.T) {
	up, missing := sipTestServer(t, "200 OK"), sipTestServer(t, "404 Not Found")
	server := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: pbx
    request:
      type: sip
    transform:
      type: jq
    metrics:
      - name: sip_up
        expression: .ok
        labels:
          - name: server
            expression: .server
          - name: site
            value: "{{param_site}}"
      - name: sip_status_code
        expression: .status_code
      - name: sip_methods_allowed
        expression: .allow | length
  - name: pbxpy
    request:
      type: sip
    transform:
      type: python
      script: |
        metric(name="sip_status_code", type="gauge", value=data["status_code"], labels={"reason": data["reason"]})
    metrics: []
`)
	checkTypeProbe(t, server, typeProbe{
		query:     "/probe?collector=pbx&param_site=lab&target=" + up,
		series:    `sip_methods_allowed 2` + "\n" + `sip_status_code 200` + "\n" + `sip_up{server="stand-in/1.0",site="lab"} 1`,
		refused:   "/probe?collector=pbx&param_site=lab&target=sip:pbx.example.com",
		refusedAs: "a target that is no server",
		scrape:    `http_exporter_scrapes_total{collector="pbx",http_method="OPTIONS",url="sip://` + up + `"} 1`,
		present:   []string{`http_exporter_sip_responses_total{class="2xx",collector="pbx"}`, `http_exporter_sip_resends_total{collector="pbx"}`},
	})
	recorder := probeOnce(t, server, "/probe?collector=pbx&param_site=lab&target="+missing, nil)
	if got := strings.Join(seriesLines(recorder.Body.String()), "\n"); recorder.Code != http.StatusOK || !strings.Contains(got, "sip_status_code 404") || !strings.Contains(got, `sip_up{server="stand-in/1.0",site="lab"} 0`) {
		t.Errorf("a 404: %d %v", recorder.Code, got)
	}
	checkPythonProbe(t, server, "/probe?collector=pbxpy&target="+missing, `sip_status_code{reason="Not Found"} 404`)
}
