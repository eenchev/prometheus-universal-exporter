//go:build !select_request_types || request_type_http

package allocator

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Every page's sidebar has Help, on every screen: the documentation and the
// endpoints page, which says what each endpoint does; the top bar does not
// link the documentation again. The endpoints page takes the token as the
// status page does.
func TestThePagesLinkTheEndpointsPageUnderHelp(t *testing.T) {
	p := writeInputs(t, testConfig, "", "")
	a := New(mustLoad(t, p), Options{Settle: 15 * time.Second, Clock: newFakeClock(), Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	h := a.Handler("tok")
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("me:tok"))
	if rec := ask(h, EndpointsPath, ""); rec.Code != http.StatusUnauthorized || !strings.Contains(strings.Join(rec.Header().Values("WWW-Authenticate"), " "), "Basic") {
		t.Errorf("the endpoints page without the token answered %d %v", rec.Code, rec.Header())
	}
	help := `<p class="group-title" aria-hidden="true">Help</p>
<div role="group" aria-label="Help" data-group="Help"><a href="./?reads=">Identify metric source</a><a href="endpoints"`
	for _, path := range []string{"/", "/?member=r1", EndpointsPath} {
		rec := ask(h, path, basic)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s answered %d: %s", path, rec.Code, rec.Body)
		}
		body := rec.Body.String()
		if !strings.Contains(body, help) {
			t.Errorf("%s has no Help group with the documentation and the endpoints page", path)
		}
		if strings.Contains(body, `<a class="btn" href="`+statusDocs+`">Documentation</a>`) {
			t.Errorf("the top bar of %s still links the documentation", path)
		}
	}
	body := ask(h, EndpointsPath, basic).Body.String()
	for _, want := range []string{
		"<title>Endpoints · PUE Target Allocator</title>",
		`<a href="endpoints" aria-current="page">Endpoints</a>`,
		`<a href="v1/status">/v1/status</a>`,
		"<code>GET " + allocapi.OwnersPath + "?collector=&lt;name&gt;</code>",
		"<code>POST " + allocapi.HeartbeatPath + "</code>",
		"<code>GET " + SnapshotPath + "</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the endpoints page lacks %q", want)
		}
	}
}
