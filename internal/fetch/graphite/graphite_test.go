package graphite

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"gopkg.in/yaml.v3"
)

// graphiteCollector asks the render API for the given expressions.
func graphiteCollector(targets ...string) model.Collector {
	return model.Collector{
		Name:      "graphite",
		Request:   model.RequestConfig{Type: fetch.RequestTypeGraphite, Own: GraphiteConfig{Targets: targets}},
		Transform: model.TransformConfig{Type: "jq"},
	}
}

func graphiteURL(t *testing.T, c *model.Collector, overrides fetch.RequestOverrides) *url.URL {
	t.Helper()
	u, err := fetch.ResolveRequestURL("graphite.example:8080", c, overrides)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A graphite request is a GET of /render with every expression as a target,
// the window and format=json; request.query adds to it.
func TestGraphiteRequestURL(t *testing.T) {
	c := graphiteCollector("app.*.requests.count", "sumSeries(app.*.errors)")
	c.Request.Query = map[string]string{"maxDataPoints": "10"}
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	if c.Request.Path != "/render" || graphiteRequest(&c).From != "-15min" || graphiteRequest(&c).Until != "now" || fetch.RequestMethodFor(&c, fetch.RequestOverrides{}) != http.MethodGet {
		t.Fatalf("defaults: %+v", c.Request)
	}
	u := graphiteURL(t, &c, fetch.RequestOverrides{})
	if u.Scheme != "http" || u.Host != "graphite.example:8080" || u.Path != "/render" {
		t.Fatalf("url=%s", u)
	}
	want := url.Values{
		"target": {"app.*.requests.count", "sumSeries(app.*.errors)"},
		"from":   {"-15min"}, "until": {"now"}, "format": {"json"}, "maxDataPoints": {"10"},
	}
	if got := u.Query(); !reflect.DeepEqual(got, want) {
		t.Fatalf("query %v, want %v", got, want)
	}
	// The verbose url label is the render URL without its query.
	if label, err := fetch.RequestLabelFor("graphite.example:8080", &c, fetch.RequestOverrides{}); err != nil || label != "http://graphite.example:8080/render" {
		t.Fatalf("label %q, %v", label, err)
	}

	c = graphiteCollector("a.b")
	c.Request.Path = "/graphite/render"
	testutil.EditCollectorOwn(&c, func(r *GraphiteConfig) { r.From, r.Until = " -1h ", "-5min" })
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	u = graphiteURL(t, &c, fetch.RequestOverrides{})
	if u.Path != "/graphite/render" || u.Query().Get("from") != "-1h" || u.Query().Get("until") != "-5min" {
		t.Fatalf("url=%s", u)
	}
}

// Placeholders in a target are filled from the probe, with only what a path
// node or tag value is made of, so a value cannot rewrite the expression.
func TestGraphiteTargetPlaceholders(t *testing.T) {
	c := graphiteCollector("seriesByTag('name=cpu.load', 'env={{param_env:prod}}')", "app.{{param_host}}.requests")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	u := graphiteURL(t, &c, fetch.RequestOverrides{Params: map[string]string{"param_host": "web-01"}})
	if got := u.Query()["target"]; !reflect.DeepEqual(got, []string{"seriesByTag('name=cpu.load', 'env=prod')", "app.web-01.requests"}) {
		t.Fatalf("targets %q", got)
	}
	u = graphiteURL(t, &c, fetch.RequestOverrides{Params: map[string]string{"param_host": "web-01", "param_env": "staging"}})
	if got := u.Query()["target"][0]; got != "seriesByTag('name=cpu.load', 'env=staging')" {
		t.Fatalf("target %q", got)
	}
	if _, err := fetch.ResolveRequestURL("graphite:8080", &c, fetch.RequestOverrides{}); err == nil || !strings.Contains(err.Error(), "request.targets[1] needs param_host") {
		t.Fatalf("a missing parameter: err=%v", err)
	}
	for _, value := range []string{"x')", "a,b", "*", "a b", "x'"} {
		_, err := fetch.ResolveRequestURL("graphite:8080", &c, fetch.RequestOverrides{Params: map[string]string{"param_host": value}})
		if err == nil || !strings.Contains(err.Error(), "lands inside a Graphite expression") {
			t.Errorf("%q: err=%v", value, err)
		}
	}
	// A probe parameter no placeholder uses is still a mistake.
	if unused, err := fetch.CheckRequestParams(&c, fetch.RequestOverrides{Params: map[string]string{"param_host": "a", "param_hots": "b"}}); err != nil || !reflect.DeepEqual(unused, []string{"param_hots"}) {
		t.Fatalf("unused=%v err=%v", unused, err)
	}
	if params := fetch.RequestParams(&c); len(params) != 2 || params[0].Name != "param_env" || params[0].Default != "prod" || params[1].Name != "param_host" || !params[1].Required {
		t.Fatalf("params %+v", params)
	}
}

// The request goes over http's transport, credentials and all.
func TestGraphiteFetch(t *testing.T) {
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"target":"a.b","datapoints":[[1,1727000000]]}]`))
	}))
	defer server.Close()
	c := graphiteCollector("a.b")
	c.Request.BearerToken = "secret"
	c.Request.Headers = map[string]string{"X-Grafana-Org-Id": "1"}
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	resp, err := fetch.FetchCollector(context.Background(), server.URL, &c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), `"a.b"`) {
		t.Fatalf("resp=%+v", resp)
	}
	if got.Method != http.MethodGet || got.URL.Path != "/render" || got.URL.Query().Get("target") != "a.b" || got.URL.Query().Get("format") != "json" {
		t.Fatalf("request %s %s", got.Method, got.URL)
	}
	if got.Header.Get("Authorization") != "Bearer secret" || got.Header.Get("X-Grafana-Org-Id") != "1" {
		t.Fatalf("headers %v", got.Header)
	}
	if err := fetch.CheckTarget(&c, "", false); !errors.Is(err, fetch.ErrMissingTarget) {
		t.Fatalf("a probe without a target: err=%v", err)
	}
	if err := fetch.CheckTarget(&c, "graphite:8080", true); err == nil {
		t.Fatal("a static target's address must be an absolute URL")
	}
}

// Inside quotes a backslash escapes the next character, as in Graphite's
// grammar, so an escaped quote does not end the string.
func TestGraphiteEscapedQuotes(t *testing.T) {
	for _, expression := range []string{`aliasSub(a.b, 'it\'s', 'x')`, `alias(a.b, "say \"hi\"")`, `alias(a.b, 'ends in \\')`, `alias(a.b, '(')`, `disk.o\'neil.used`, `scale(disk.C\(x.used, 2)`} {
		if err := checkGraphiteExpression(expression); err != nil {
			t.Errorf("%s: %v", expression, err)
		}
	}
	for expression, want := range map[string]string{`alias(a.b, 'x\')`: "has a ' that is never closed", `alias(a.b, "x\")`: `has a " that is never closed`, `disk.o'neil.used`: "has a ' that is never closed"} {
		if err := checkGraphiteExpression(expression); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err=%v, want %q", expression, err, want)
		}
	}
}

// An expression listed twice asks for every one of its series twice.
func TestGraphiteRepeatedExpressions(t *testing.T) {
	c := graphiteCollector("a.b", "c.d", " a.b ")
	if err := fetch.ValidateRequest(&c); err == nil || !strings.Contains(err.Error(), `collector "graphite" request.targets[2] repeats request.targets[0], "a.b"; list each expression once`) {
		t.Fatalf("err=%v", err)
	}
	c = graphiteCollector("a.b")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	target := &model.StaticTarget{Name: "t", Request: model.TargetRequestConfig{Targets: []string{"x.y", "x.y"}}}
	if err := fetch.CheckTargetRequest(target, &c); err == nil || !strings.Contains(err.Error(), `target "t": request.targets[1] repeats request.targets[0]`) {
		t.Fatalf("err=%v", err)
	}
}

// Expressions too long for a URL go as a form with POST, which is retried
// like a GET, since it only reads; the http_method label says POST.
func TestLongGraphiteRequestsArePosted(t *testing.T) {
	var got []*http.Request
	var forms []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = append(got, r)
		forms = append(forms, r.PostForm)
		if len(got) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()
	var long []string
	for i := range 60 {
		long = append(long, "servers.web"+strings.Repeat("x", 30)+string(rune('a'+i%26))+strconv.Itoa(i)+".cpu.user")
	}
	c := graphiteCollector(long...)
	c.Request.Query = map[string]string{"maxDataPoints": "5"}
	c.Request.Retry = model.RetryConfig{Attempts: 1}
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	if method := fetch.RequestMethodFor(&c, fetch.RequestOverrides{}); method != http.MethodPost {
		t.Fatalf("method %s", method)
	}
	if _, err := fetch.FetchCollector(context.Background(), server.URL, &c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d requests; a POST to the render API is retried", len(got))
	}
	last := got[1]
	if last.Method != http.MethodPost || last.URL.RawQuery != "" || last.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatalf("%s %s %v", last.Method, last.URL, last.Header)
	}
	if form := forms[1]; len(form["target"]) != 60 || form.Get("format") != "json" || form.Get("from") != "-15min" || form.Get("maxDataPoints") != "5" {
		t.Fatalf("form %v", form)
	}
	// A static target's own short targets are a GET again.
	if method := fetch.RequestMethodFor(&c, fetch.RequestOverrides{Targets: []string{"a.b"}}); method != http.MethodGet {
		t.Fatalf("method %s", method)
	}
}

// What a graphite collector's request must be: expressions that are whole,
// a window without spaces, and none of another type's keys.
// TestAGraphiteCollectorRefusesAProbeParameterOfHTTPs and
// TestTheKeysOfOtherTypesDoNotApplyToHTTP have what needs http in the build.
func TestGraphiteRequestValidation(t *testing.T) {
	for name, test := range map[string]struct {
		edit func(*model.Collector)
		want string
	}{
		"no targets": {func(c *model.Collector) { testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = nil }) }, "has no request.targets"},
		"an empty target": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"a.b", " "} })
		}, `request.targets[1] " ": is empty`},
		"an open bracket": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"sumSeries(a.b"} })
		}, "has a ( that is never closed"},
		"a stray bracket": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"a.b)"} })
		}, "has a ) that closes nothing"},
		"crossed brackets": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"f(a.{b,c)}"} })
		}, "has a ) that closes nothing"},
		"an open quote": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"alias(a.b, 'x)"} })
		}, "has a ' that is never closed"},
		"a line break": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"a.b\nc.d"} })
		}, "control character"},
		"a bad placeholder": {func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.Targets = []string{"a.{{param_}}"} })
		}, "is not a path parameter"},
		"its own query":   {func(c *model.Collector) { c.Request.Query = map[string]string{"Target": "x"} }, "sets request.query Target, which a graphite collector sets itself"},
		"format":          {func(c *model.Collector) { c.Request.Query = map[string]string{"format": "csv"} }, "format always json"},
		"a spaced window": {func(c *model.Collector) { testutil.EditCollectorOwn(c, func(r *GraphiteConfig) { r.From = "-5 min" }) }, `request.from: "-5 min" has a space in it`},
		"an http key":     {func(c *model.Collector) { c.Request.Foreign = []string{"method"} }, `request.method, which does not apply to request.type "graphite"`},
		"a body":          {func(c *model.Collector) { c.Request.Foreign = []string{"body"} }, `request.body, which does not apply`},
		"a localfile key": {func(c *model.Collector) { c.Request.Root = "/tmp" }, `request.root, which does not apply`},
		"basic and bearer": {func(c *model.Collector) {
			c.Request.BearerToken = "t"
			c.Request.BasicAuth = &model.BasicAuth{Username: "u"}
		}, "cannot configure basic and bearer authentication together"},
		"a negative retry":   {func(c *model.Collector) { c.Request.Retry.Attempts = -1 }, "retry.attempts must be from 0 to 10"},
		"a bad header param": {func(c *model.Collector) { c.Request.Headers = map[string]string{"X": "{{param_}}"} }, "is not a path parameter"},
	} {
		t.Run(name, func(t *testing.T) {
			c := graphiteCollector("a.b")
			test.edit(&c)
			if err := fetch.ValidateRequest(&c); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err=%v, want %q", err, test.want)
			}
		})
	}
	// Quoted brackets, globs and nested functions are Graphite's own.
	c := graphiteCollector(`aliasSub(sumSeries(app.{web,api}[0-9].x), '(\w+)', "\1")`, "seriesByTag('name=a', 'env=~(prod|staging)')")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	// timeout and path are probe parameters of a graphite collector's.
	if err := fetch.CheckOverrideParams(&c, url.Values{"timeout": {"1s"}, "path": {"/x"}}); err != nil {
		t.Fatal(err)
	}
}

// A static target may bring its own expressions and window, written out.
func TestGraphiteStaticTargetRequest(t *testing.T) {
	c := graphiteCollector("app.{{param_host:web}}.x")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	target := &model.StaticTarget{Name: "t", Collector: c.Name, Target: "http://graphite:8080", Request: model.TargetRequestConfig{Targets: []string{"db.*.x", "db.*.y"}, From: "-1h", Until: "-1min"}}
	if err := fetch.CheckTargetRequest(target, &c); err != nil {
		t.Fatal(err)
	}
	u := graphiteURL(t, &c, fetch.TargetOverrides(target))
	if got := u.Query(); !reflect.DeepEqual(got["target"], []string{"db.*.x", "db.*.y"}) || got.Get("from") != "-1h" || got.Get("until") != "-1min" {
		t.Fatalf("query %v", got)
	}
	// Its own targets replace the collector's placeholders too.
	if unused, err := fetch.CheckRequestParams(&c, fetch.TargetOverrides(target)); err != nil || len(unused) != 0 {
		t.Fatalf("unused=%v err=%v", unused, err)
	}
	for request, want := range map[*model.TargetRequestConfig]string{
		{Targets: []string{"f(a"}}: `target "t": request.targets[0] "f(a": has a ( that is never closed`,
		{Until: "now - 1h"}:        `target "t": request.until: "now - 1h" has a space in it`,
		{Method: "POST"}:           `sets request.method, which does not apply to collector "graphite"`,
		{Body: "x", BodySet: true}: `sets request.body, which does not apply`,
	} {
		target.Request = *request
		if err := fetch.CheckTargetRequest(target, &c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%+v: err=%v, want %q", request, err, want)
		}
	}
}

// from and until are probe parameters too, checked as the configuration's
// are. TestGraphiteWindowProbeParametersAreRefusedForAnHTTPCollector has a
// collector of another type, which refuses them.
func TestGraphiteWindowProbeParameters(t *testing.T) {
	c := graphiteCollector("a.b")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	values := url.Values{"from": {" -1h "}, "until": {"-10min"}}
	if err := fetch.CheckOverrideParams(&c, values); err != nil {
		t.Fatal(err)
	}
	overrides, err := fetch.ParseRequestOverrides(values)
	if err != nil {
		t.Fatal(err)
	}
	if q := graphiteURL(t, &c, overrides).Query(); q.Get("from") != "-1h" || q.Get("until") != "-10min" {
		t.Fatalf("query %v", q)
	}
	for _, bad := range []url.Values{{"from": {""}}, {"until": {"now - 1h"}}} {
		if _, err := fetch.ParseRequestOverrides(bad); err == nil || !strings.Contains(err.Error(), "want a Graphite time") {
			t.Errorf("%v: err=%v", bad, err)
		}
	}
}

// A negative limits.max_response_bytes is refused for a graphite collector
// as it is for an http one (TestANegativeMaxResponseBytesIsRefused).
func TestANegativeMaxResponseBytesIsRefusedForAGraphiteCollector(t *testing.T) {
	negative := model.Collector{Name: "n", Request: model.RequestConfig{Type: fetch.RequestTypeGraphite}, Limits: model.Limits{MaxResponseBytes: -1}}
	testutil.EditCollectorOwn(&negative, func(r *GraphiteConfig) { r.Targets = []string{"a.b"} })
	if err := fetch.ValidateRequest(&negative); err == nil || !strings.Contains(err.Error(), "max_response_bytes must not be negative") {
		t.Errorf("%s: %v", fetch.RequestTypeGraphite, err)
	}
}

// A graphite request is retried as an http one is, on the statuses
// retry.statuses lists in place of the default set.
func TestGraphiteRetriesTheStatusesRetryStatusesLists(t *testing.T) {
	for status, want := range map[int]int{http.StatusNotFound: 2, http.StatusInternalServerError: 1} {
		hits := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits++
			w.WriteHeader(status)
		}))
		c := graphiteCollector("a.b")
		c.Request.Retry = model.RetryConfig{Attempts: 1, Statuses: []string{"404", "503"}}
		if err := fetch.ValidateRequest(&c); err != nil {
			t.Fatal(err)
		}
		_, err := fetch.FetchCollector(context.Background(), server.URL, &c, fetch.RequestOverrides{}, nil)
		server.Close()
		if err != nil || hits != want {
			t.Errorf("a %d answer was sent %d times, want %d: %v", status, hits, want, err)
		}
	}
}

// A debug report shows the values of the query pairs a graphite collector
// sets from its configuration as its file writes it (ConfiguredQuery):
// format=json, the expressions without placeholders and the window, the
// defaults among it; a window a probe parameter gives, an expression a
// placeholder was filled in, a window a ${NAME} reference expanded to and
// the target's own query stay masked.
func TestADebugReportShowsAGraphiteCollectorsOwnQuery(t *testing.T) {
	c := graphiteCollector("app.*.requests.count", "app.{{param_host}}.cpu")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	overrides := fetch.RequestOverrides{Params: map[string]string{"param_host": "web1"}}
	u := graphiteURL(t, &c, overrides)
	u.RawQuery = "own=1&" + u.RawQuery
	got := redact.RequestURL(u.String(), fetch.ConfiguredQuery(&c))
	if want := "http://graphite.example:8080/render?own=<redacted>&format=json&from=-15min&target=app.%2A.requests.count&target=<redacted>&until=now"; got != want {
		t.Errorf("shown\n%s\nwant\n%s", got, want)
	}
	overrides.From = "-2h"
	if got := redact.RequestURL(graphiteURL(t, &c, overrides).String(), fetch.ConfiguredQuery(&c)); !strings.Contains(got, "from=<redacted>") || !strings.Contains(got, "until=now") {
		t.Errorf("a window of the probe's is shown: %s", got)
	}
	// Written from: ${GRAPHITE_FROM}, which expanded to -5min.
	testutil.EditCollectorOwn(&c, func(g *GraphiteConfig) { g.From = "-5min" })
	c.Written = &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "request"}, {Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "from"}, {Kind: yaml.ScalarNode, Value: "${GRAPHITE_FROM}"},
		}},
	}}
	if got := redact.RequestURL(graphiteURL(t, &c, fetch.RequestOverrides{Params: overrides.Params}).String(), fetch.ConfiguredQuery(&c)); !strings.Contains(got, "from=<redacted>") || !strings.Contains(got, "target=app.%2A.requests.count") {
		t.Errorf("a window the environment gave is shown: %s", got)
	}
}

// A static target's blank from and until are none of its own: the
// collector's window is asked for.
func TestABlankGraphiteWindowIsTheCollectors(t *testing.T) {
	c := graphiteCollector("a.b")
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	query := graphiteURL(t, &c, fetch.RequestOverrides{From: " ", Until: " "}).Query()
	if query.Get("from") != "-15min" || query.Get("until") != "now" {
		t.Fatalf("query %v", query)
	}
}
