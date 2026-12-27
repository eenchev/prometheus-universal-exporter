//go:build request_type_sip

package allocator

import "testing"

// The allocator, built with the opt-in sip type as the exporters it serves
// are, takes its collectors, static targets and probe jobs: a SIP server
// is a target it allocates as any other, the files a sip collector names
// are the replicas', and a target that is a SIP URI is refused.
func TestTheAllocatorTakesSIPCollectors(t *testing.T) {
	targets := "interval: 1m\ntargets:\n  - name: pbx_1\n    collector: pbx\n    target: "
	checkAllocatorTakes(t, optInInputs{
		collectors: `collectors:
  - name: pbx
    request:
      type: sip
      transport: tls
      username: monitor
      password_file: MISSING/password
      tls:
        ca_file: MISSING/ca.pem
    transform: {type: jq}
    metrics:
      - name: sip_up
        expression: .ok
`,
		targets: targets + "pbx1.example.com\n",
		probes:  "probe_jobs:\n  - name: pbxs\n    collector: pbx\n    targets: ['pbx2.example.com:5061', pbx3.example.com]\n",
		refused: targets + "sip:monitor@pbx1.example.com\n",
		why:     "is a SIP URI",
	})
}
