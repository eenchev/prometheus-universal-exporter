//go:build !select_request_types || request_type_http

package fetch_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A connection the target ended, or that went silent, is made again by the
// next scrape, over HTTP/1.1 and over HTTP/2, whose one connection every
// scrape shares.
func TestAnHTTPConnectionTheTargetEndedIsMadeAgain(t *testing.T) {
	fetch.SetHTTP2Pings(t, 200*time.Millisecond, 200*time.Millisecond)
	for _, two := range []bool{false, true} {
		t.Run(fmt.Sprintf("HTTP/2 %v", two), func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor == 2 != two {
					t.Errorf("the scrape speaks %s", r.Proto)
				}
				_, _ = fmt.Fprint(w, `{"up": 1}`)
			}))
			server.EnableHTTP2 = true
			server.StartTLS()
			t.Cleanup(server.Close)
			c := testutil.Collector("reopens", "json")
			c.Request = model.RequestConfig{Type: fetch.RequestTypeHTTP, EnableHTTP2: two, TLS: model.TLSConfig{InsecureSkipVerify: true}}
			if err := fetch.ValidateRequest(&c); err != nil {
				t.Fatal(err)
			}
			fetchtest.CheckReopens(t, fetchtest.NewRelay(t, server.Listener.Addr().String()), fetchtest.Kept{
				Collector: &c, Settles: 500 * time.Millisecond, Target: func(addr string) string { return "https://" + addr + "/" },
			})
		})
	}
}
