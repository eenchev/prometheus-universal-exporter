//go:build request_type_websocket && request_type_kafka && request_type_mqtt && request_type_ftp && request_type_amqp && request_type_nats && request_type_mongodb

package config

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A static target that asks for plaintext by its scheme and sets a tls block
// of its own, or has its collector's, is refused when the file loads, naming
// the target, as it is for redis: it went out in the clear, the password
// with it, and nothing said so.
func TestAStaticTargetWithAPlaintextSchemeBesideTLSIsRefused(t *testing.T) {
	for scheme, request := range map[string]string{
		"mqtt": "{type: mqtt, topics: [a]}", "ws": "{type: websocket}", "nats": "{type: nats}", "amqp": "{type: amqp, queues: [a]}",
		"mongodb": "{type: mongodb}", "kafka": "{type: kafka}", "ftp": "{type: ftp, root: /data, path: a.json}",
	} {
		for _, own := range []bool{true, false} {
			if own && scheme != "mqtt" && scheme != "ws" && scheme != "ftp" {
				continue // a target of the type sets no tls block
			}
			kind, target := request, ""
			if own {
				target = "    request: {tls: {}}\n"
			} else {
				kind = strings.TrimSuffix(request, "}") + ", tls: {}}"
			}
			cfg, err := Load(testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: c\n    request: "+kind+"\n    transform: {type: jq}\n    metrics: [{name: v, expression: .a}]\n"))
			if err != nil {
				t.Errorf("%s: %v", scheme, err)
				continue
			}
			file, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval: 1m\ntargets:\n  - name: plain\n    collector: c\n    target: "+scheme+"://db.example.com\n"+target))
			if err != nil {
				t.Errorf("%s: %v", scheme, err)
				continue
			}
			err = ValidateStaticTargetsAgainst(file, cfg)
			if err == nil || !strings.Contains(err.Error(), `"plain"`) || !strings.Contains(err.Error(), "target asks for plaintext with "+scheme+"://, but request.tls is set") {
				t.Errorf("%s, the target's own block %v: %v", scheme, own, err)
			}
		}
	}
}
