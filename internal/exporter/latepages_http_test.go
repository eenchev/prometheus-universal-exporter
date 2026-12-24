//go:build !select_request_types || request_type_http

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// What a page waits for is said once it is late, in the same way on every
// page (pagekit.LateScript): a probe and a run, a collector's YAML, the
// further series, the endpoint test and a status page's refresh.
func TestThePagesSayThatAnAnswerIsLate(t *testing.T) {
	server := debugPageServer(t, &model.Config{
		Collectors: []model.Collector{roomsCollector("rooms")},
		OTLP:       model.OTLPConfig{Enabled: true, Endpoint: "http://127.0.0.1:4318"},
	})
	server.SetDebug(DebugFull)
	requireContains(t, getPage(t, server, "/collectors?collector=rooms"), "const lateAfter = 300;",
		`const came = lateAnswer(statusLine, $("output-to-come"));`,
		`const came = lateAnswer(statusLine, $("output-body").hidden ? $("output-to-come") : null);`,
		`$("collector-to-come").hidden = false;`, `lateButton($(all ? "series-all" : "series-next"))`,
		`<div class="to-come" id="output-to-come" aria-hidden="true" hidden>`)
	requireContains(t, getPage(t, server, "/debug/otlp"), "const lateAfter = 300;", `lateAnswer(result, $("otlp-test-to-come"))`)
	requireContains(t, getPage(t, server, server.staticTargetsStatusEndpoint()), "const lateAfter = 300;", `lateButton($("refresh-now"))`)
}
