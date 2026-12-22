//go:build !select_request_types || request_type_amqp || request_type_dns || request_type_ftp || request_type_gcpmonitoring || request_type_imap || request_type_ipmi || request_type_jmx || request_type_kafka || request_type_kubernetes || request_type_ldap || request_type_modbus || request_type_mongodb || request_type_mqtt || request_type_nats || request_type_ntp || request_type_pop3 || request_type_radius || request_type_redis || request_type_s3file || request_type_sip || request_type_smtp || request_type_snmp || request_type_tcp || request_type_tlscert || request_type_websocket || request_type_whois || request_type_modbusrtu || request_type_bacnet || request_type_opcua || request_type_solarmanv5

package exporter

import (
	"strconv"
	"strings"
	"testing"
)

// requireTypeCounts checks a type's own counter series in metrics, the
// self-metrics: each of counted at 1 or more, each of present there.
func requireTypeCounts(t *testing.T, metrics string, counted, present []string) {
	t.Helper()
	value := func(series string) (float64, bool) {
		for line := range strings.SplitSeq(metrics, "\n") {
			if rest, ok := strings.CutPrefix(line, series+" "); ok {
				v, err := strconv.ParseFloat(rest, 64)
				return v, err == nil
			}
		}
		return 0, false
	}
	for _, series := range counted {
		if v, ok := value(series); !ok || v < 1 {
			t.Errorf("%s is %v (found %v), want 1 or more", series, v, ok)
		}
	}
	for _, series := range present {
		if _, ok := value(series); !ok {
			t.Errorf("no %s in the self-metrics", series)
		}
	}
}
