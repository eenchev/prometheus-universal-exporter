package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

func TestParseInsecureSkipVerifyOverride(t *testing.T) {
	withoutOverride := httptest.NewRequest(http.MethodGet, "/probe", nil).URL.Query()
	overrides, err := ParseRequestOverrides(withoutOverride)
	if err != nil {
		t.Fatal(err)
	}
	if overrides.InsecureSkipVerify != nil {
		t.Fatal("unexpected TLS verification override when parameter is absent")
	}

	for _, test := range []struct {
		value string
		want  bool
	}{
		{value: "true", want: true},
		{value: "false", want: false},
	} {
		t.Run(test.value, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/probe?insecure_skip_verify="+test.value, nil)
			overrides, err := ParseRequestOverrides(request.URL.Query())
			if err != nil {
				t.Fatal(err)
			}
			if overrides.InsecureSkipVerify == nil || *overrides.InsecureSkipVerify != test.want {
				t.Fatalf("override=%v, want %t", overrides.InsecureSkipVerify, test.want)
			}
		})
	}

	request := httptest.NewRequest(http.MethodGet, "/probe?insecure_skip_verify=1", nil)
	if _, err := ParseRequestOverrides(request.URL.Query()); err == nil || !strings.Contains(err.Error(), "insecure_skip_verify") {
		t.Fatalf("invalid override error=%v", err)
	}
}

// retry_attempts and retry_backoff are no probe parameters: a probe's
// caller cannot make a trip retry more than its collector says.
func TestRetryIsNoProbeParameter(t *testing.T) {
	if overriddenBySomeType("retry_attempts") || overriddenBySomeType("retry_backoff") {
		t.Fatal("a type takes a retry probe parameter")
	}
}

func TestFetchRejectsDisallowedSchemeAndOversizedResponse(t *testing.T) {
	c := model.Collector{Name: "scheme", Request: model.RequestConfig{Type: RequestTypeHTTP, AllowedSchemes: []string{"https"}}}
	if _, err := FetchOverHTTP(context.Background(), "http://example.com", &c, RequestOverrides{}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("scheme error=%v", err)
	}
	target := testutil.Serving(t, "", "123456789")
	c.Request.AllowedSchemes = []string{"http"}
	c.Limits.MaxResponseBytes = 4
	if _, err := FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{}); err == nil || !strings.Contains(err.Error(), "exceeds limit") {
		t.Fatalf("response-size error=%v", err)
	}
}

func TestFetchRetriesTransientResponsesAndAStaticTargetsRetry(t *testing.T) {
	var requests int
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("recovered"))
	}))
	defer target.Close()
	c := model.Collector{Name: "retry", Request: model.RequestConfig{Type: RequestTypeHTTP, AllowedSchemes: []string{"http"}, Retry: model.RetryConfig{Attempts: 1, Backoff: model.Duration(10 * time.Millisecond)}}, Limits: model.Limits{MaxResponseBytes: 1024}}
	started := time.Now()
	response, err := FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{})
	if err != nil || response.StatusCode != http.StatusOK || string(response.Body) != "recovered" {
		t.Fatalf("configured retry response=%#v error=%v", response, err)
	}
	// The wait is from half to all of the backoff.
	if requests != 2 || time.Since(started) < 5*time.Millisecond {
		t.Fatalf("configured retry requests=%d elapsed=%s", requests, time.Since(started))
	}

	requests = 0
	c.Request.Retry.Attempts = 0
	one := 1
	response, err = FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{Retry: &model.TargetRetryConfig{Attempts: &one}})
	if err != nil || response.StatusCode != http.StatusOK || requests != 2 {
		t.Fatalf("a static target's retry response=%#v error=%v requests=%d", response, err, requests)
	}
}

func TestFetchDoesNotRetryNonTransientHTTPStatus(t *testing.T) {
	requests := 0
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer target.Close()
	c := model.Collector{Name: "no_retry", Request: model.RequestConfig{Type: RequestTypeHTTP, AllowedSchemes: []string{"http"}, Retry: model.RetryConfig{Attempts: 3}}, Limits: model.Limits{MaxResponseBytes: 1024}}
	response, err := FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{})
	if err != nil || response.StatusCode != http.StatusBadRequest || requests != 1 {
		t.Fatalf("non-transient response=%#v error=%v requests=%d", response, err, requests)
	}
}

func TestFetchTLSVerificationCanBeConfiguredAndOverridden(t *testing.T) {
	target := testutil.TLSServing(t, "", "secure response")
	c := model.Collector{Name: "tls", Request: model.RequestConfig{Type: RequestTypeHTTP, AllowedSchemes: []string{"https"}}, Limits: model.Limits{MaxResponseBytes: 1024}}

	if _, err := FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{}); err == nil {
		t.Fatal("expected certificate verification to fail by default")
	}
	c.Request.TLS.InsecureSkipVerify = true
	response, err := FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{})
	if err != nil || string(response.Body) != "secure response" {
		t.Fatalf("configured insecure request failed: response=%#v error=%v", response, err)
	}

	verified := false
	if _, err := FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{InsecureSkipVerify: &verified}); err == nil {
		t.Fatal("expected query override false to restore certificate verification")
	}
	unsafe := true
	c.Request.TLS.InsecureSkipVerify = false
	response, err = FetchOverHTTP(context.Background(), target.URL, &c, RequestOverrides{InsecureSkipVerify: &unsafe})
	if err != nil || string(response.Body) != "secure response" {
		t.Fatalf("query override true failed: response=%#v error=%v", response, err)
	}
}

func TestSafeTargetRedactsCredentials(t *testing.T) {
	if got := safeTarget("https://user:password@example.com/status"); strings.Contains(got, "password") || !strings.Contains(got, "redacted") {
		t.Fatalf("safe target=%q", got)
	}
}

// limits.max_response_bytes applies, larger than the default too, and 10 MiB
// when it is not set.
func TestResponseLimit(t *testing.T) {
	for limit, want := range map[model.ByteSize]int64{0: 10 << 20, 1 << 20: 1 << 20, 50 << 20: 50 << 20} {
		c := model.Collector{Limits: model.Limits{MaxResponseBytes: limit}}
		if got := ResponseLimit(&c); got != want {
			t.Errorf("max_response_bytes %d: limit %d, want %d", limit, got, want)
		}
	}
}

// A metric label is persisted by Prometheus and handed to anything federating
// from it, so credentials and query strings must never reach one.
func TestRequestLabelDropsCredentialsAndQuery(t *testing.T) {
	tests := []struct {
		target string
		path   string
		query  map[string]string
		want   string
	}{
		{target: "http://api.example:8080", want: "http://api.example:8080"},
		{target: "http://user:secret@api.example:8080", want: "http://api.example:8080"},
		{target: "https://api.example", path: "/v1/status", want: "https://api.example/v1/status"},
		{target: "http://api.example?token=abc", want: "http://api.example"},
		{target: "http://api.example", query: map[string]string{"token": "abc"}, want: "http://api.example"},
		{target: "http://api.example/base", path: "/v1", query: map[string]string{"t": "1"}, want: "http://api.example/base/v1"},
		{target: "api.example", want: "http://api.example"},
	}
	for _, test := range tests {
		t.Run(test.target+test.path, func(t *testing.T) {
			c := testutil.PathCollector("")
			c.Request.Path = test.path
			c.Request.Query = test.query
			resolved, err := ResolveRequestURL(test.target, &c, RequestOverrides{})
			if err != nil {
				t.Fatal(err)
			}
			if got := requestLabelURL(resolved); got != test.want {
				t.Fatalf("label=%q, want %q", got, test.want)
			}
			for _, leaked := range []string{"secret", "token", "abc"} {
				if strings.Contains(requestLabelURL(resolved), leaked) {
					t.Fatalf("label %q leaked %q", requestLabelURL(resolved), leaked)
				}
			}
		})
	}
}

// A retry the deadline could not hold is not made, and the target's answer
// is kept: the 503 it gave, with its body, at once, rather than an error
// at the deadline that would only say that time ran out. The fetch runs on a
// clock of the test's own (onItsOwnClock), which stands still while the
// answer is read, so no time has passed when it returns.
func TestARetryTheDeadlineCannotHoldKeepsTheTargetsAnswer(t *testing.T) {
	var requests atomic.Int64
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		// A connection kept for the next request is one the client still
		// reads from, and the clock would stand still for as long as it did.
		w.Header().Set("Connection", "close")
		http.Error(w, "maintenance until noon", http.StatusServiceUnavailable)
	}))
	defer target.Close()
	c := model.Collector{Name: "retry", Request: model.RequestConfig{Type: RequestTypeHTTP, AllowedSchemes: []string{"http"}, Retry: model.RetryConfig{Attempts: 2, Backoff: model.Duration(time.Hour)}}, Limits: model.Limits{MaxResponseBytes: 1024}}
	onItsOwnClock(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		began := time.Now()
		response, err := FetchOverHTTP(ctx, target.URL, &c, RequestOverrides{})
		if err != nil {
			t.Fatalf("got error %v, want the target's answer", err)
		}
		if response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(response.Body), "maintenance until noon") {
			t.Fatalf("status=%d body=%q, want the 503 and its body", response.StatusCode, response.Body)
		}
		if took := time.Since(began); requests.Load() != 1 || took != 0 || !strings.Contains(response.NotRetried, "would not end within the 2s left") {
			t.Fatalf("requests=%d after %s, not retried: %q; want one request, answered at once for the wait the deadline would not hold", requests.Load(), took, response.NotRetried)
		}
	})
}

// A network error whose retry the deadline could not hold keeps its own
// error, and says why it was not retried.
func TestARetryTheDeadlineCannotHoldAfterANetworkErrorKeepsTheError(t *testing.T) {
	closed := testutil.OwnServer(t, http.NotFoundHandler())
	address := closed.URL
	closed.Close()
	// As above: the clock stands still while the connection is being
	// refused, and the hour's wait does not fit in the two seconds.
	c := model.Collector{Name: "retry", Request: model.RequestConfig{Type: RequestTypeHTTP, AllowedSchemes: []string{"http"}, Retry: model.RetryConfig{Attempts: 2, Backoff: model.Duration(time.Hour)}}, Limits: model.Limits{MaxResponseBytes: 1024}}
	onItsOwnClock(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		began := time.Now()
		_, err := FetchOverHTTP(ctx, address, &c, RequestOverrides{})
		if err == nil || !strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), "not retried: a wait of") {
			t.Fatalf("got %v, want the connection error and why it was not retried", err)
		}
		if took := time.Since(began); took != 0 {
			t.Fatalf("the fetch returned after %s, want at once", took)
		}
	})
}

// onItsOwnClock runs a test of a fetch's deadline on a clock of its own
// (testing/synctest). That clock moves only when every goroutine of the
// test waits for it or for another of them, and stands still while one of
// them is at work or waits for the network: a deadline on it passes when
// the fetch has got as far as it gets without the clock, in however long
// the machine takes over that, and not while a request is still on its way.
// The test's target is started outside, so that its goroutines, which wait
// for connections for as long as it runs, do not hold the clock; and the
// fetch has connection pools of its own, since a pool made on this clock
// would be kept with the clock's time on it.
func onItsOwnClock(t *testing.T, test func(t *testing.T)) {
	t.Helper()
	transports.reset()
	t.Cleanup(transports.reset)
	synctest.Test(t, test)
}
