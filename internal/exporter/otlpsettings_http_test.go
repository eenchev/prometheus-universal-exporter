//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The Settings of the OTLP section give the values in force and say which
// are the defaults, and the settings of a signal only while it is on.
func TestTheStatusPageShowsTheOTLPSettings(t *testing.T) {
	cfg := otlpConfig("http://127.0.0.1:1/v1/metrics")
	cfg.Timeout = model.Duration(90 * time.Second)
	cfg.BatchMaxBytes = 100000
	cfg.RetryJitter = 0.5
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: cfg}, nil)
	page := getPage(t, server, "/static-targets/status")
	requireContains(t, page, `<details class="sec" id="otlp-settings">`, `timeout 1m30s, batch size 8192</span>`,
		`Request timeout</th><td>1m30s</td>`,
		`Batch size</th><td>8192 <span class="muted">(default)</span></td>`,
		`Batch bytes</th><td>100000 bytes</td>`,
		`Retry jitter</th><td>up to 50% off each wait</td>`,
		`Compression</th><td>gzip <span class="muted">(default)</span></td>`,
		`Resource attributes</th><td>deployment.environment</td>`)
	for _, absent := range []string{"Log level", "Trace propagation", ">TLS<"} {
		if strings.Contains(page, absent) {
			t.Errorf("without that signal or https the page shows %q", absent)
		}
	}
	o := otlpDetails(t, server).Settings
	if o.Timeout != "1m30s" || o.BatchMaxSize != model.DefaultOTLPBatchMaxSize || o.BatchMaxBytes != 100000 || o.TLS != nil || o.Propagate != nil {
		t.Errorf("the JSON gives the settings as %+v", o)
	}
}

// No credential of the otlp block reaches the page or its JSON, wherever the
// block can hold one.
func TestTheOTLPSettingsShowNoCredentials(t *testing.T) {
	const secret = "s3cr3t"
	cfg := otlpConfig("https://user-" + secret + ":pass-" + secret + "@127.0.0.1:1/v1/metrics?token=" + secret)
	cfg.Headers = map[string]string{"Authorization": "Bearer " + secret, "X-" + secret: "a"}
	cfg.ResourceAttributes = map[string]string{"team": secret}
	cfg.Logs = model.OTLPLogsConfig{Enabled: true, Level: "warn", Endpoint: "https://u:" + secret + "@127.0.0.1:1/v1/logs?api_key=" + secret}
	cfg.Traces = model.OTLPTracesConfig{Enabled: true, Endpoint: "https://u:" + secret + "@127.0.0.1:1/v1/traces?api_key=" + secret}
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: cfg}, nil)
	// Set once the server is up: the files are not there to be read.
	server.manager.Get().OTLP.TLS = model.TLSConfig{CAFile: "/" + secret + "/ca", CertFile: "/" + secret + "/cert", KeyFile: "/" + secret + "/key", InsecureSkipVerify: true, Set: true}
	page := getPage(t, server, "/static-targets/status")
	requireContains(t, page, "2 (hidden)", "certificate not verified, client certificate presented", "Trace propagation</th>", "Resource attributes</th><td>team</td>")
	answer := getPath(server, http.MethodGet, "/static-targets/status?format=json").Body.String()
	requireContains(t, answer, `"headers_count"`)
	for where, text := range map[string]string{"page": page, "JSON": answer} {
		// The JSON may escape text, but never these letters.
		if at := strings.Index(text, secret); at >= 0 {
			t.Errorf("the %s shows a credential: …%s…", where, text[max(at-80, 0):min(at+40, len(text))])
		}
		if strings.Contains(text, "Authorization") {
			t.Errorf("the %s names a header", where)
		}
	}
}
