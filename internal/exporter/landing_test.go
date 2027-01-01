//go:build !select_request_types || request_type_http

package exporter

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The HTML pages: the landing page at / (landing.go) and the collectors page
// at /collectors (collectorspage.go).

func weatherConfig() *model.Config {
	return &model.Config{Collectors: []model.Collector{testutil.Collector("weather", "text")}}
}

// The landing page names the build and links the endpoints and the
// collectors page; the probe forms are on that page, not this one.
func TestTheLandingPageLinksTheEndpointsAndTheCollectorsPage(t *testing.T) {
	server := landingServer(t, weatherConfig())
	server.SetSelfMetricsPath("/self-metrics")
	page := getPage(t, server, "/")
	requireContains(t, page,
		"<title>Overview · Prometheus Universal Exporter</title>",
		"Version "+BuildVersion().Version,
		`<a class="tile link" href="collectors" title="Probe a target through a collector"><span class="label">Collectors</span><span class="value">1</span><span class="sub">loaded</span></a>`,
		`href="collectors"`,
	)
	if strings.Contains(page, "What the endpoints do</") {
		t.Error("the landing page still lists the endpoints, which the endpoints page under Help has")
	}
	endpoints := getPage(t, server, "/endpoints")
	requireContains(t, endpoints,
		"<title>Endpoints · Prometheus Universal Exporter</title>",
		"<h1>What the endpoints do</h1>",
		`<a href="collectors">/collectors</a>`, `href="self-metrics"`, `href="health"`, `href="ready"`,
		`<a href="endpoints" aria-current="page">Endpoints</a>`,
	)
	if strings.Contains(endpoints, "/-/reload") || strings.Contains(endpoints, `href="debug"`) {
		t.Error("the endpoints page offers /-/reload without --web.enable-lifecycle, or /debug with web.ui.debug off")
	}
	for _, p := range []string{page, endpoints} {
		if strings.Contains(p, `<a class="btn" href="`+landingDocs+`">Documentation</a>`) {
			t.Error("the top bar still links the documentation, which is under Help")
		}
	}
	if strings.Contains(page, "<form") {
		t.Error("the landing page carries a probe form; they belong on /collectors")
	}
	if strings.Contains(page, `href="metrics"`) {
		t.Error("the page links /metrics, which serves nothing unless it is the self-metrics path")
	}
	if strings.Contains(page, "/-/reload") {
		t.Error("the page offers /-/reload without --web.enable-lifecycle")
	}
}

// The landing page shows, read-only, which groups of the self-metrics are
// published, each as the configuration writes it or by its default, and
// that the OTLP export sends them too when it is on.
func TestTheLandingPageShowsTheSelfMetricGroups(t *testing.T) {
	on, off := true, false
	cfg := weatherConfig()
	cfg.Web.SelfMetrics.Groups = model.SelfMetricGroups{Details: &on, Runtime: &off, Integrations: model.SelfMetricIntegrations{Debug: &off}, Types: map[string]bool{"http": false}}
	cfg.OTLP = model.OTLPConfig{Enabled: true, Endpoint: "http://127.0.0.1:4318/v1/metrics", Interval: model.Duration(15 * time.Second)}
	server := landingServer(t, cfg)
	server.SetSelfMetricsPath("/self-metrics")
	page := getPage(t, server, "/")
	requireContains(t, page,
		`<section class="card" id="self-metrics">`,
		"8 of 14 groups published at",
		"Read only: this card shows",
		`and over OTLP every 15s.`,
		`<details class="sec" id="self-metrics-groups">`,
		`<a class="tile link" id="otlp" href="static-targets/status#otlp" title="How the OTLP exports are going"><span class="label">OTLP export</span><span class="value"><span class="dot ok" aria-hidden="true"></span> On</span><span class="sub">every 15s</span></a>`,
		`<li><code>core</code><span class="pill ok">on</span><span class="how">always</span></li>`,
		`<li><code>errors</code><span class="pill ok">on</span></li>`,
		`<li><code>details</code><span class="pill ok">on</span><span class="how">set</span></li>`,
		`<li><code>runtime</code><span class="pill disabled">off</span><span class="how">set</span></li>`,
		`<li><code>answers</code><span class="pill disabled">off</span></li>`,
		`<li><code>debug</code><span class="pill disabled">off</span><span class="how">set</span></li>`,
		"off (<code>http</code>), the others on.",
	)
	if strings.Contains(page[strings.Index(page, `id="self-metrics"`):strings.Index(page, `id="configuration"`)], "<form") {
		t.Error("the self-metrics card has a form; it only shows the configuration")
	}
}

// In allocator mode the Target Allocator asks the discovery sources and
// sends the targets they make, so the exporter publishes no discovery
// integration, whatever the configuration says, and the self-metrics card
// leaves it out. On its own the exporter has no allocator, and the card
// leaves the allocator integration out instead.
func TestTheSelfMetricsCardLeavesDiscoveryOutInAllocatorMode(t *testing.T) {
	on := true
	cfg := weatherConfig()
	cfg.Web.SelfMetrics.Groups.Integrations.Discovery = &on
	server := landingServer(t, cfg)
	discovery := `<li><code>discovery</code>`
	alone := getPage(t, server, "/")
	requireContains(t, alone, discovery, "9 of 14 groups published at")
	if card := alone[strings.Index(alone, `id="self-metrics"`):strings.Index(alone, `id="configuration"`)]; strings.Contains(card, `<li><code>allocator</code>`) {
		t.Error("on its own the self-metrics card shows the allocator integration")
	}
	if !server.selfMetricGroupOn(model.SelfMetricsDiscovery) {
		t.Error("on its own the exporter does not publish the discovery integration the configuration sets")
	}
	server.SetAllocatorStatus(func() AllocatorStatus {
		return AllocatorStatus{SyncErrors: map[string]uint64{}, URL: "http://pue-allocator:9116/", Member: "pod-0"}
	})
	page := getPage(t, server, "/")
	card := page[strings.Index(page, `id="self-metrics"`):strings.Index(page, `id="configuration"`)]
	if strings.Contains(card, discovery) {
		t.Error("in allocator mode the self-metrics card shows the discovery integration")
	}
	requireContains(t, card, "9 of 14 groups published at", `<li><code>allocator</code>`)
	if server.selfMetricGroupOn(model.SelfMetricsDiscovery) {
		t.Error("in allocator mode the exporter publishes the discovery integration")
	}
	if !server.selfMetricGroupOn(model.SelfMetricsAllocator) {
		t.Error("in allocator mode the exporter does not publish the allocator integration")
	}
}

// Only / is the landing page: another unknown path is still not found, and a
// method other than GET or HEAD is refused.
func TestTheLandingPageIsOnlyAtTheRoot(t *testing.T) {
	server := landingServer(t, weatherConfig())
	if code := getPath(server, http.MethodGet, "/nothing-here").Code; code != http.StatusNotFound {
		t.Errorf("an unknown path answered %d, want 404", code)
	}
	for _, path := range []string{"/", "/collectors"} {
		if code := getPath(server, http.MethodHead, path).Code; code != http.StatusOK {
			t.Errorf("HEAD %s answered %d, want 200", path, code)
		}
		if code := getPath(server, http.MethodPost, path).Code; code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s answered %d, want 405", path, code)
		}
	}
}

// With the exporter's Basic Auth on, both pages are protected like /probe:
// they list the collectors.
func TestThePagesAreProtectedByBasicAuth(t *testing.T) {
	cfg := weatherConfig()
	cfg.Web = model.WebConfig{BasicAuth: &model.ExporterBasicAuth{Enabled: true, Username: "u", Password: "p"}}
	server := landingServer(t, cfg)
	for _, path := range []string{"/", "/collectors"} {
		if code := getPath(server, http.MethodGet, path).Code; code != http.StatusUnauthorized {
			t.Fatalf("an unauthenticated %s answered %d, want 401", path, code)
		}
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.SetBasicAuth("u", "p")
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("an authenticated %s answered %d", path, recorder.Code)
		}
	}
}

// The page opens on the list of every collector, its name, type and
// transform, each a link to the page opened on it, which the list stays
// beside; an unknown name is said to be, over the list.
func TestTheCollectorsPageListsEveryCollector(t *testing.T) {
	server := landingServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("weather", "text"), testutil.Collector("tides", "text")}})
	page := getPage(t, server, "/collectors")
	requireContains(t, page, `href="./"`, `data-view="list"`, `<input id="list-filter" type="search"`,
		`<a class="open" id="collector-weather" href="collectors?collector=weather" data-collector="weather"><code>weather</code><span class="kind">http · regex</span></a>`,
		`<a class="open" id="collector-tides" href="collectors?collector=tides" data-collector="tides"><code>tides</code>`)
	requireContains(t, getPage(t, server, "/collectors?collector=tides"), `data-view="detail"`, `data-collector="tides" aria-current="true"`, `data-collector="weather"><code>`,
		`<h2 id="detail-name" tabindex="-1"><code>tides</code></h2>`, `<p class="kind" id="detail-kind">http · regex</p>`)
	requireContains(t, getPage(t, server, "/collectors?collector=nobody"), `data-view="list"`, `No collector is named <code>nobody</code>.`)
	// The playground is a debug tool.
	requireContains(t, getPage(t, server, "/collectors?playground=1"), `data-view="list"`)
}

// A collector opened has a form probing through it, with the target it
// needs, and without the script a plain one.
func TestTheCollectorsPageHasAProbeForm(t *testing.T) {
	server := landingServer(t, weatherConfig())
	page := getPage(t, server, "/collectors?collector=weather")
	requireContains(t, page,
		`<label for="target" id="target-label">URL</label>`,
		`id="probe" title="Probe (Ctrl+Enter, from anywhere on the page)"`,
		`new URL("probe?" + query.toString(), document.baseURI)`,
		`<form class="card" action="probe" method="get" autocomplete="off">`,
		`<input type="hidden" name="collector" value="weather">`,
		`<label for="plain-target">URL</label>`,
		`name="target" placeholder="https://host:port" required>`,
		`<div id="params-part" role="group" aria-labelledby="params-title">`,
		`<div id="auth-part" role="group" aria-labelledby="auth-title" hidden>`, `<p class="note" id="sends-note" hidden></p>`,
	)
}

// A collector's own parameters are rows, a name and a value, made by the
// script of the collector's form: whether a probe must give each, and its
// default, which is shown greyed. The other parameters the type takes are
// offered as names. Without the script each is a field.
func TestTheCollectorsPageAsksForRequestParameters(t *testing.T) {
	c := testutil.Collector("tenants", "text")
	c.Request.Path = "/api/{{param_tenant}}/v{{param_version:2}}/status"
	c.Request.Query = map[string]string{"region": "{{param_region:eu}}"}
	server := landingServer(t, &model.Config{Collectors: []model.Collector{c}})
	requireContains(t, getPage(t, server, "/collectors?collector=tenants"),
		`{"name":"param_tenant","default":"","required":true}`, `{"name":"param_version","default":"2"}`, `{"name":"param_region","default":"eu"}`,
		`(name) => paramsRequired.includes(name) ? "Value (required)" : paramDefaults.get(name) || "Value", "params-names");`,
		`throw new Error("The collector needs " + required + ".");`,
		`name="param_tenant" required>`,
		`name="param_version" placeholder="default: 2">`,
		`name="param_region" placeholder="default: eu">`,
	)
}

// Forwarded headers are offered as header_<name> probe parameters, each
// once whatever case it is listed in (the ones never forwarded are refused
// when the configuration loads); a forwarded Authorization is a credential
// the script sends as a header, so its fields have no name and never reach
// the URL, and the plain form has none.
func TestTheCollectorsPageAsksForWhatTheTargetNeeds(t *testing.T) {
	c := testutil.Collector("tenant_status", "text")
	c.Request.ForwardAuthorization = true
	c.Request.ForwardHeaders = []string{"x-tenant", "X-Tenant"}
	server := landingServer(t, &model.Config{Collectors: []model.Collector{c}})
	page := getPage(t, server, "/collectors?collector=tenant_status")
	requireContains(t, page,
		`"header_X-Tenant"]`, `name="header_X-Tenant"`,
		`<div id="auth-part" role="group" aria-labelledby="auth-title">`, `data-auth="scheme"`, `data-auth="token"`, `data-auth="username"`, `data-auth="password"`,
		`return "Bearer " + field("token").value;`, `headers.Authorization = credential;`,
	)
	if strings.Count(page, `name="header_`) != 1 {
		t.Errorf("want one forwarded header field, X-Tenant, once:\n%s", page)
	}
	fields := regexp.MustCompile(`<(?:input|select)[^>]*data-auth="[a-z]+"[^>]*>`).FindAllString(page, -1)
	if len(fields) != 4 {
		t.Fatalf("want the scheme, token, username and password fields, got %q", fields)
	}
	for _, field := range fields {
		if strings.Contains(field, "name=") {
			t.Errorf("a credential field has a name, so a plain form submission would put it in the URL: %s", field)
		}
	}
}

// A credential the configuration holds is the exporter's to send: the page
// says it is there, never what it is.
func TestTheCollectorsPageNeverShowsAConfiguredCredential(t *testing.T) {
	basic := testutil.Collector("basic", "text")
	basic.Request.BasicAuth = &model.BasicAuth{Username: "svc-user", Password: "s3cret-password"}
	bearer := testutil.Collector("bearer", "text")
	bearer.Request.BearerToken = "s3cret-token"
	server := landingServer(t, &model.Config{Collectors: []model.Collector{basic, bearer}})
	page := getPage(t, server, "/collectors?collector=basic") + getPage(t, server, "/collectors?collector=bearer")
	requireContains(t, page,
		"The exporter sends the target basic auth from the configuration; nothing to enter here.",
		"The exporter sends the target a bearer token from the configuration; nothing to enter here.")
	for _, secret := range []string{"svc-user", "s3cret-password", "s3cret-token"} {
		if strings.Contains(page, secret) {
			t.Errorf("the page shows %q", secret)
		}
	}
	if strings.Count(page, `aria-labelledby="auth-title" hidden>`) != 2 {
		t.Error("a collector that does not forward Authorization asks for a credential")
	}
}

// The form starts with a timeout the page's script sends as Prometheus's
// scrape timeout header, so a probe from the page cannot hang; the field has
// no name, since it is a header, not a probe parameter.
func TestTheCollectorsPageSendsATimeout(t *testing.T) {
	page := getPage(t, landingServer(t, weatherConfig()), "/collectors")
	requireContains(t, page,
		`type="number" data-timeout min="1" max="300" step="any" value="10" title="At most 300 seconds, --probe.max-timeout">`,
		`"X-Prometheus-Scrape-Timeout-Seconds": String(timeout)`,
		`AbortSignal.timeout(`,
	)
	field := regexp.MustCompile(`<input[^>]*data-timeout[^>]*>`).FindString(page)
	if field == "" || strings.Contains(field, "name=") {
		t.Fatalf("the timeout field is missing or named: %q", field)
	}
}

// Basic auth with both fields blank sends no credential, as a blank bearer
// token does.
func TestABlankTargetCredentialIsNotSent(t *testing.T) {
	c := testutil.Collector("tenant_status", "text")
	c.Request.ForwardAuthorization = true
	page := getPage(t, landingServer(t, &model.Config{Collectors: []model.Collector{c}}), "/collectors")
	requireContains(t, page,
		`scheme.value === "bearer" && field("token").value !== ""`,
		`scheme.value === "basic" && (field("username").value !== "" || field("password").value !== "")`,
	)
}

// The pages link relatively, so they keep working behind a reverse proxy that
// serves the exporter under a path of its own: every link, form and request
// the pages make, resolved from where the page is under a prefix, stays under
// it and reaches the endpoint it names.
func TestThePagesWorkUnderAPathPrefix(t *testing.T) {
	server := landingServer(t, weatherConfig())
	server.SetSelfMetricsPath("/internal/self-metrics")
	server.SetStaticTargetsPath("/static/targets")
	absolute := regexp.MustCompile(`(?:href|action|src)="/|fetch\("/|"/probe\?`)
	link := regexp.MustCompile(`(?:href|action)="([^"]+)"|new URL\("([^"?]+)`)
	for path, base := range map[string]string{"/": "https://proxy.example/exporter/", "/collectors": "https://proxy.example/exporter/collectors"} {
		page := getPage(t, server, path)
		if found := absolute.FindString(page); found != "" {
			t.Errorf("%s links absolutely: %s", path, found)
		}
		from, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range link.FindAllStringSubmatch(page, -1) {
			ref := match[1] + match[2]
			if strings.HasPrefix(ref, "https://") {
				continue // the documentation
			}
			if strings.HasPrefix(ref, "data:") {
				continue // the icon, in the page itself
			}
			target, err := from.Parse(html.UnescapeString(ref))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(target.Path, "/exporter/") {
				t.Errorf("%s: %q resolves to %s, outside the prefix", path, ref, target)
				continue
			}
			// Without the prefix, it is an endpoint the exporter answers.
			local := strings.TrimPrefix(target.Path, "/exporter")
			if code := getPath(server, http.MethodGet, local).Code; code == http.StatusNotFound {
				t.Errorf("%s: %q resolves to %s, which the exporter does not serve", path, ref, local)
			}
		}
	}
}

// A collector opened has Probe alone with debugging off; at edit it also
// has its YAML and a response to paste, and at full Debug beside Probe. The
// page asks /probe for no debug report, and says nothing of debugging being
// on.
func TestTheCollectorsPageHasTheToolsOfEachDebugLevel(t *testing.T) {
	server := landingServer(t, weatherConfig())
	page := getPage(t, server, "/collectors?collector=weather")
	requireContains(t, page, `<h2>Probe</h2>`, `<div data-mode="fetch">`, "With <code>web.ui.debug: edit</code> this page also shows")
	server.SetDebug(DebugEdit)
	page = getPage(t, server, "/collectors?collector=weather")
	requireContains(t, page, `id="collector-panel"`, `value="paste">`, `id="mode-fetch" checked>`, `id="run" hidden>Debug</button>`, "full =  false ;")
	server.SetDebug(DebugFull)
	page = getPage(t, server, "/collectors?collector=weather")
	requireContains(t, page, `class="secondary" id="run">Debug</button>`, `id="mode-static"`, "full =  true ;")
	if strings.Contains(page, `name="debug"`) || strings.Contains(page, "Debugging is on") {
		t.Error("a form asks /probe for a debug report, or the page says debugging is on")
	}
}

// In allocator mode the overview and the collectors page say that the
// configuration, the collectors with it, came from the Target Allocator:
// for which member, in which bundle, with a link to the allocator's view
// of the member; outside it neither says so.
func TestThePagesSayTheConfigurationCameFromTheAllocator(t *testing.T) {
	server := landingServer(t, weatherConfig())
	for _, path := range []string{"/", "/collectors"} {
		if page := getPage(t, server, path); strings.Contains(page, "from-allocator") || strings.Contains(page, "From the allocator") {
			t.Errorf("%s says the configuration came from the allocator outside allocator mode", path)
		}
	}
	server.manager.SetGeneration("g7")
	server.SetAllocatorStatus(func() AllocatorStatus {
		return AllocatorStatus{SyncErrors: map[string]uint64{}, URL: "http://pue-allocator:9116/", Member: "pod-0"}
	})
	requireContains(t, getPage(t, server, "/"),
		`<span class="value"><span class="dot ok" role="img" aria-label="Reloading" title="The latest bundle is in force"></span> From the allocator</span><span class="sub">member pod-0, bundle <code title="g7">g7</code></span>`,
		`<a class="tile link" href="http://pue-allocator:9116/?member=pod-0" title="This exporter's targets on the Target Allocator"><span class="label">Configuration</span>`,
		`<p id="from-allocator" class="facts-line"><span class="pill">from the Target Allocator</span> <code>http://pue-allocator:9116/</code> · member <strong>pod-0</strong> (<a href="http://pue-allocator:9116/?member=pod-0">its view</a>) · bundle <code title="g7">g7</code></p>`)
	requireContains(t, getPage(t, server, "/collectors"),
		`<p id="from-allocator" data-help>These collectors come from the Target Allocator at <code>http://pue-allocator:9116/</code>, in the bundle <code>g7</code> for the member <strong>pod-0</strong> (<a href="http://pue-allocator:9116/?member=pod-0">its view</a>), not from a configuration file of this exporter.</p>`,
		`<span class="kind">http · regex</span></a>`, `<p class="note" id="list-source"><span class="pill">from the allocator</span></p>`)
	// A refused bundle turns the tile's dot red, and its tooltip says why.
	server.SetAllocatorStatus(func() AllocatorStatus {
		return AllocatorStatus{SyncErrors: map[string]uint64{}, URL: "http://pue-allocator:9116/", Member: "pod-0", ReloadError: "bundle g8 refused: no collectors"}
	})
	requireContains(t, getPage(t, server, "/"),
		`<span class="value"><span class="dot error" role="img" aria-label="Not reloading" title="Not reloading: bundle g8 refused: no collectors"></span> From the allocator</span>`)
}
