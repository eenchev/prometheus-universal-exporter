//go:build !select_request_types || request_type_http

package exporter

import (
	"reflect"
	"testing"
)

// The Collectors page asks a run of an http collector for a URL, its own probe
// parameters with their defaults and the others its type takes, and, of a
// pasted response, the body with its Content-Type, status and headers; so
// does the playground, an http collector, of a pasted response.
func TestTheDebugPageAsksAnHTTPCollectorForAURLAndItsParameters(t *testing.T) {
	server := debugFormServer(t, `  - name: weather
    request:
      type: http
      path: /forecast/{{param_city:sofia}}
      query: {days: "{{param_days}}"}
      forward_headers: [X-Tenant]
    decoder: {type: json}
    transform: {type: jq}
    metrics: [{name: t, expression: .t}]
`)
	page, form := debugFormPage(t, server, "weather")
	want := collectorForm{
		RequestType: "http", Kind: "http · jq", TargetRequired: true, Answer: "Paste what the target answers: the body, with its Content-Type, status and headers",
		ContentType: true, HTTPAnswer: true, TargetLabel: "URL", TargetHint: "https://host:port",
		Params:      []formParam{{Name: "param_city", Default: "sofia"}, {Name: "param_days", Required: true}},
		OtherParams: []string{"method", "path", "body", "insecure_skip_verify", "follow_redirects", "enable_http2", "new_connection", "ip_family", "header_X-Tenant"},
	}
	if !reflect.DeepEqual(form, want) {
		t.Errorf("the form is %+v, want %+v", form, want)
	}
	requireDebugForm(t, page, form)
	requireInPage(t, page, `<p class="note" id="fetched-through"></p>`,
		`<strong>Debug</strong> makes the same probe as <code>/probe?debug=true</code> would`)
	playground, _ := debugFormPage(t, server, "")
	requireInPage(t, playground, `<div id="content-type-part">`, `<div class="narrow" id="status-part">`, `<div id="headers-part" role="group" aria-labelledby="headers-title">`)
}
