//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A request through a proxy is sent to the address the exporter checked
// (request.proxy_resolve: exporter, proxypin.go).

// pinnedNames makes api.example and localhost resolve to 127.0.0.1 here,
// evil.example to the cloud metadata address, and nothing else at all.
func pinnedNames(t *testing.T) {
	t.Helper()
	t.Cleanup(HostLookup.Set(SystemResolveHost))
	HostLookup.Set(func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "api.example", "localhost":
			return []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")}, nil
		case "evil.example":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		}
		return nil, &net.DNSError{Name: host, Err: "no such host", IsNotFound: true}
	})
}

// An http target and an https one are tunnelled to at the address, the
// http request carrying the name in its Host header and the https one's TLS
// naming and verifying it; a relative redirect is followed from the name.
// $remote_ip is that address. A name for a metadata address, a metadata
// service's name and a name that cannot be looked up are not sent, and a
// proxy's refusal of the tunnel names the opt-out.
func TestAProxyIsAskedForTheAddressTheExporterChecked(t *testing.T) {
	environment := proxyEnvironment(t)
	pinnedNames(t)
	proxy := newTestProxy(t)
	var mu sync.Mutex
	var hosts []string
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hosts = append(hosts, r.Host)
		mu.Unlock()
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/status", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "value=7\n")
	}))
	t.Cleanup(plain.Close)
	_, port, _ := net.SplitHostPort(plain.Listener.Addr().String())
	c := testutil.Collector("api", "text")
	c.Request.ProxyURL = proxy.URL
	c.Request.FollowRedirects = true
	if err := ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	response, err := FetchCollector(context.Background(), "http://api.example:"+port+"/start", &c, RequestOverrides{}, nil)
	if err != nil || string(response.Body) != "value=7\n" {
		t.Fatalf("an http target: %v", err)
	}
	asked, _ := proxy.seen()
	mu.Lock()
	if len(asked) == 0 || asked[0] != "CONNECT 127.0.0.1:"+port || strings.Join(hosts, "|") != "api.example:"+port+"|api.example:"+port {
		t.Fatalf("the proxy was asked %q, and the target sent the Host headers %q", asked, hosts)
	}
	mu.Unlock()
	if got := response.Trip.JQRemoteIP(); got != "127.0.0.1" {
		t.Errorf("$remote_ip %v, want the address the proxy was asked for", got)
	}

	targetURL, ca := identityServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) { _, _ = io.WriteString(w, "value=1\n") })
	c.Request.TLS = model.TLSConfig{CAFile: ca}
	if response, err = FetchCollector(context.Background(), targetURL+"/status", &c, RequestOverrides{}, nil); err != nil || string(response.Body) != "value=1\n" {
		t.Fatalf("an https target: %v", err)
	}
	asked, _ = proxy.seen()
	if want := "CONNECT 127.0.0.1:" + targetURL[strings.LastIndex(targetURL, ":")+1:]; asked[len(asked)-1] != want {
		t.Fatalf("the proxy was asked %q, want %q", asked[len(asked)-1], want)
	}

	for target, want := range map[string]string{
		"http://evil.example/":              "its address 169.254.169.254 is a cloud metadata service's",
		"http://metadata.google.internal/":  "it is a cloud metadata service's name",
		"http://nowhere.example/":           "with request.proxy_resolve: proxy the proxy looks the name up itself",
		"https://instance-data/latest/meta": "it is a cloud metadata service's name",
	} {
		before, _ := proxy.seen()
		_, err := FetchCollector(context.Background(), target, &c, RequestOverrides{}, nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", target, err, want)
		}
		if after, _ := proxy.seen(); len(after) != len(before) {
			t.Errorf("%s: the proxy was asked %q", target, after[len(before):])
		}
	}

	proxy.refusal = "403 Forbidden"
	transports.reset()
	_, err = FetchCollector(context.Background(), targetURL+"/status", &c, RequestOverrides{}, nil)
	var refusal *ProxyRefusedError
	if !errors.As(err, &refusal) || refusal.Name != "localhost" || !strings.Contains(err.Error(), "request.proxy_resolve: proxy") {
		t.Fatalf("a refused tunnel: %v", err)
	}
	if asked, _ := environment.seen(); len(asked) != 0 {
		t.Fatalf("the environment's proxy was asked %q", asked)
	}
}

// An https:// proxy, the collector's or the environment's, is greeted over
// TLS verified against the proxy's roots, without the target's client
// certificate, CA or server name, which are presented and used to the
// target through the tunnel, whether the proxy is asked for the target's
// address or its name. The environment's was greeted with the target's.
func TestAnHTTPSProxyIsGreetedWithoutTheTargetsTLSSettings(t *testing.T) {
	proxyCert, proxyKey := testutil.SelfSigned(t, "proxy", "localhost").Files(t)
	cert, err := tls.LoadX509KeyPair(proxyCert, proxyKey)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &testProxy{}
	var presented []string
	var mu sync.Mutex
	proxy.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		presented = append(presented, strconv.Itoa(len(r.TLS.PeerCertificates)))
		mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	proxy.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequestClientCert, MinVersion: tls.VersionTLS12}
	proxy.Config.ErrorLog = log.New(io.Discard, "", 0)
	proxy.StartTLS()
	t.Cleanup(proxy.Close)
	roots := x509.NewCertPool()
	pem, err := os.ReadFile(proxyCert)
	if err != nil {
		t.Fatal(err)
	}
	roots.AppendCertsFromPEM(pem)
	t.Cleanup(proxyTLSRoots.Set(roots))
	proxyURL := strings.Replace(proxy.URL, "127.0.0.1", "localhost", 1)

	targetURL, targetCA := identityServer(t, func(w http.ResponseWriter, _ *http.Request, presented string) {
		_, _ = io.WriteString(w, "value=1\npresented="+presented+"\n")
	})
	clientCert, clientKey := testutil.SelfSigned(t, "scraper").Files(t)
	for _, setup := range []string{"the collector's, asked for the address", "the collector's, asked for the name", "the environment's"} {
		proxyEnvironment(t)
		pinnedNames(t)
		var c *model.Collector
		target := targetURL
		switch setup {
		case "the environment's":
			// localhost never goes through the environment's proxy.
			target = strings.Replace(targetURL, "localhost", "api.example", 1)
			t.Setenv("HTTPS_PROXY", proxyURL)
			t.Setenv("https_proxy", proxyURL)
			collector := testutil.Collector("api", "text")
			c = &collector
		case "the collector's, asked for the address":
			c = proxiedCollector(t, "api", proxyURL)
			c.Request.ProxyResolve = ""
		default:
			c = proxiedCollector(t, "api", proxyURL)
		}
		c.Request.TLS = model.TLSConfig{CAFile: targetCA, CertFile: clientCert, KeyFile: clientKey, ServerName: "localhost"}
		mu.Lock()
		presented = nil
		mu.Unlock()
		response, err := FetchCollector(context.Background(), target+"/status", c, RequestOverrides{}, nil)
		if err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
		if !strings.Contains(string(response.Body), "presented=scraper") {
			t.Fatalf("%s: the target answered %q, want the client certificate presented to it", setup, response.Body)
		}
		mu.Lock()
		if strings.Join(presented, ",") != "0" {
			t.Fatalf("%s: the proxy saw client certificates %q, want none", setup, presented)
		}
		mu.Unlock()
	}
}

// A socks5:// proxy is asked to connect to the address the exporter checked,
// or with request.proxy_resolve: proxy to the name, for an http target and
// an https one, with the credentials its files hold.
func TestASOCKS5ProxyConnectsToTheCheckedAddress(t *testing.T) {
	proxyEnvironment(t)
	pinnedNames(t)
	plain := testutil.Serving(t, "", "value=2\n")
	secure := testutil.TLSServing(t, "", "value=3\n")
	socks, seen := socks5Proxy(t)
	for _, c := range []struct{ resolve, host, asked string }{
		{"", "api.example", "127.0.0.1"},
		// The proxy looks up nothing but localhost.
		{model.ProxyResolveProxy, "localhost", "localhost"},
	} {
		collector := proxiedCollector(t, "api", "socks5://"+socks)
		collector.Request.ProxyResolve = c.resolve
		collector.Request.ProxyBasicAuth = proxyCredentials(t, "scraper", "s3cret")
		collector.Request.TLS.InsecureSkipVerify = true
		if err := ValidateRequest(collector); err != nil {
			t.Fatal(err)
		}
		for _, server := range []*httptest.Server{plain, secure} {
			_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
			target := strings.Replace(server.URL, "127.0.0.1", c.host, 1)
			if _, err := FetchCollector(context.Background(), target+"/status", collector, RequestOverrides{}, nil); err != nil {
				t.Fatalf("proxy_resolve %q, %s: %v", c.resolve, target, err)
			}
			if got, want := seen(), "scraper:s3cret "+c.asked+":"+port; got != want {
				t.Fatalf("proxy_resolve %q, %s: the SOCKS proxy saw %q, want %q", c.resolve, target, got, want)
			}
		}
	}
}

// A request behind a proxy to a host the guard never checked is refused
// rather than sent to the proxy by name: every host it checks there has the
// address the proxy is asked for.
func TestAnUncheckedHostIsNotSentToTheProxy(t *testing.T) {
	environment := proxyEnvironment(t)
	pinnedNames(t)
	c := testutil.Collector("api", "text")
	if err := ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	client, err := HTTPClient(withProxy(TransportSettings{policy: PolicyOf(&c)}, &c), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	checked, _ := url.Parse("http://api.example/")
	ctx, err := withTargetPolicy(context.Background(), &c, checked, baseTransport(client.Transport).Proxy, false, "")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://other.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "its host was not checked") {
		t.Fatalf("err = %v, want the unchecked host refused", err)
	}
	if asked, _ := environment.seen(); len(asked) != 0 {
		t.Fatalf("the proxy was asked %q", asked)
	}
}

// A pinned tunnel carries the proxy's credentials from its files, as Go's
// own CONNECT would; a proxy that cannot be reached fails as a proxyconnect
// error; and a proxy that never answers the CONNECT is given up on when the
// request's time runs out.
func TestAPinnedTunnelsCredentialsAndFailures(t *testing.T) {
	proxyEnvironment(t)
	pinnedNames(t)
	target := testutil.Serving(t, "", "value=4\n")
	_, port, _ := net.SplitHostPort(target.Listener.Addr().String())
	targetURL := "http://api.example:" + port + "/status"

	proxy := newTestProxy(t)
	c := proxiedCollector(t, "api", proxy.URL)
	c.Request.ProxyResolve = ""
	c.Request.ProxyBasicAuth = proxyCredentials(t, "scraper", "s3cret")
	if err := ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	if _, err := FetchCollector(context.Background(), targetURL, c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	asked, auth := proxy.seen()
	if len(asked) != 1 || asked[0] != "CONNECT 127.0.0.1:"+port || auth[0] != "Basic c2NyYXBlcjpzM2NyZXQ=" {
		t.Fatalf("the proxy was asked %q with %q, want the address with the credentials", asked, auth)
	}

	refusing := proxiedCollector(t, "api", "http://"+testutil.RefusingAddress(t))
	refusing.Request.ProxyResolve = ""
	_, err := FetchCollector(context.Background(), targetURL, refusing, RequestOverrides{}, nil)
	var opErr *net.OpError
	if !errors.As(err, &opErr) || opErr.Op != "proxyconnect" {
		t.Fatalf("an unreachable proxy: %v, want a proxyconnect error", err)
	}

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	mute := proxiedCollector(t, "api", "http://"+silent.Addr().String())
	mute.Request.ProxyResolve = ""
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := FetchCollector(ctx, targetURL, mute, RequestOverrides{}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a proxy that never answers: %v, want the request's deadline", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a proxy that never answers the CONNECT held the request past its deadline")
	}
}
