//go:build request_type_amqp || request_type_ftp || request_type_gcpmonitoring || request_type_imap || request_type_ipmi || request_type_jmx || request_type_kafka || request_type_modbus || request_type_mongodb || request_type_mqtt || request_type_nats || request_type_pop3 || request_type_radius || request_type_sip || request_type_smtp || request_type_websocket || request_type_whois || request_type_modbusrtu || request_type_bacnet || request_type_opcua

package exporter

import (
	"net/http"
	"strings"
	"testing"
)

// typeProbe is what the probe test of a request type checks through the
// exporter's endpoints, as the opt-in types' tests share it.
type typeProbe struct {
	// query is a probe of a collector, with a label value filled from a
	// parameter, and series what it gives, sorted, one a line.
	query, series string
	// refused is a probe the type answers 400, refusedAs what it is, and
	// refusedSays, when set, what the answer says.
	refused, refusedAs, refusedSays string
	// scrape is the series of http_exporter_scrapes_total the verbose
	// self-metrics label the probe of query with, by the type's URL and
	// method.
	scrape string
	// counted are series of the type's own counter families
	// (fetch.TypeCounter) the probe counted at least one in, and present
	// series of them it may have left at zero.
	counted, present []string
}

// checkTypeProbe checks p against server, whose self-metrics are verbose.
func checkTypeProbe(t *testing.T, server *Server, p typeProbe) {
	t.Helper()
	recorder := probeOnce(t, server, p.query, nil)
	if got := strings.Join(seriesLines(recorder.Body.String()), "\n"); recorder.Code != http.StatusOK || got != p.series {
		t.Errorf("%s: %d %v\n%s", p.query, recorder.Code, got, recorder.Body)
	}
	if recorder := probeOnce(t, server, p.refused, nil); recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), p.refusedSays) {
		t.Errorf("%s: %d %s", p.refusedAs, recorder.Code, recorder.Body)
	}
	metrics := probeOnce(t, server, "/self-metrics", nil).Body.String()
	if !strings.Contains(metrics, p.scrape+"\n") {
		t.Errorf("no %s in\n%s", p.scrape, metrics)
	}
	requireTypeCounts(t, metrics, p.counted, p.present)
}

// checkPythonProbe checks that a probe of a collector with a python
// transform, query, gives series: the script reads the type's answer as
// data. Without Python the test ends here, skipped.
func checkPythonProbe(t *testing.T, server *Server, query, series string) {
	t.Helper()
	requirePython(t)
	recorder := probeOnce(t, server, query, nil)
	if got := strings.Join(seriesLines(recorder.Body.String()), "\n"); recorder.Code != http.StatusOK || got != series {
		t.Errorf("python: %d %v\n%s", recorder.Code, got, recorder.Body)
	}
}
