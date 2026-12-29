//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A name whose DNS answer changes between the exporter's lookups (DNS
// rebinding), with a direct connection and with each request.proxy_resolve.

// changingNames makes a name's lookups answer addrs, one after another, the
// last for good, and counts them.
func changingNames(t *testing.T, addrs ...string) *atomic.Int64 {
	t.Helper()
	var lookups atomic.Int64
	t.Cleanup(HostLookup.Set(func(context.Context, string) ([]netip.Addr, error) {
		n := int(lookups.Add(1))
		return []netip.Addr{netip.MustParseAddr(addrs[min(n, len(addrs))-1])}, nil
	}))
	return &lookups
}

// countedTarget answers value=7 and counts the requests it gets.
func countedTarget(t *testing.T) (port string, requests *atomic.Int64) {
	t.Helper()
	requests = &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "value=7\n")
	}))
	t.Cleanup(server.Close)
	_, port, _ = net.SplitHostPort(server.Listener.Addr().String())
	return port, requests
}

// Without a proxy the address that counts is the one connected to: a name
// that every lookup of the exporter's own calls harmless, but that the
// connection resolves to a denied address, is refused, and the server there
// is sent no request.
func TestADirectConnectionIsHeldToTheAddressItIsMadeTo(t *testing.T) {
	port, requests := countedTarget(t)
	changingNames(t, "192.0.2.1")
	c := policyCollector(t, nil, []string{"127.0.0.0/8", "::1"}, false)
	err := fetchRefused(t, "http://localhost:"+port+"/", c)
	if !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "request.denied_targets") {
		t.Fatalf("err = %v, want the address connected to refused", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("the denied address got %d requests", requests.Load())
	}
	// The same target is reached by a collector that does not deny it, a
	// private address as it is.
	if _, err := FetchCollector(context.Background(), "http://localhost:"+port+"/", policyCollector(t, nil, nil, false), RequestOverrides{}, nil); err != nil || requests.Load() != 1 {
		t.Fatalf("a loopback target nothing denies: %v, %d requests", err, requests.Load())
	}
}

// With proxy_resolve: exporter one lookup is made for a request, and the
// proxy is asked for the address it gave: an answer that changes right after
// is not used. The next request looks the name up again, and is refused where
// it now leads to the metadata service, over IPv6 and through a NAT64 gateway
// alike, with the tunnel of the first still open.
func TestAnAnswerThatChangesIsNotUsedBehindAProxy(t *testing.T) {
	for _, rebound := range []string{"169.254.169.254", "fd00:ec2::254", "fd20:ce::254", "64:ff9b::a9fe:a9fe", "::ffff:169.254.169.254"} {
		proxyEnvironment(t)
		proxy := newTestProxy(t)
		port, requests := countedTarget(t)
		lookups := changingNames(t, "127.0.0.1", rebound)
		c := httpCollector(t, func(c *model.Collector) { c.Request.ProxyURL = proxy.URL })
		target := "http://rebound.example:" + port + "/"
		if _, err := FetchCollector(context.Background(), target, c, RequestOverrides{}, nil); err != nil {
			t.Fatal(err)
		}
		asked, _ := proxy.seen()
		if lookups.Load() != 1 || len(asked) != 1 || asked[0] != "CONNECT 127.0.0.1:"+port || requests.Load() != 1 {
			t.Fatalf("%d lookups, the proxy asked %q, %d requests; want one of each, to the address looked up", lookups.Load(), asked, requests.Load())
		}
		if err := fetchRefused(t, target, c); !errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "cloud metadata") {
			t.Errorf("a name that now resolves to %s: %v, want it refused", rebound, err)
		}
		if after, _ := proxy.seen(); len(after) != 1 || requests.Load() != 1 {
			t.Errorf("%s: the proxy was asked %q and the target got %d requests, want nothing more", rebound, after, requests.Load())
		}
	}
}

// With proxy_resolve: proxy the proxy is asked for the name, and which
// address that is there is the proxy's to say: a name the exporter resolves
// harmlessly, or not at all, is sent. The exporter still refuses what it can
// see: a denied name, a metadata service's name, one written as an address,
// one its own lookup finds there, and a redirect to any of them.
func TestWhatAProxyThatResolvesNamesIsNotAskedFor(t *testing.T) {
	proxyEnvironment(t)
	proxy := newTestProxy(t)
	proxy.forward = func(w http.ResponseWriter, r *http.Request) {
		if to := r.URL.Query().Get("to"); to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "value=7\n")
	}
	t.Cleanup(HostLookup.Set(func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "seen.example":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		case "ok.example":
			return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
		}
		return nil, &net.DNSError{Name: host, Err: "no such host", IsNotFound: true}
	}))
	c := httpCollector(t, func(c *model.Collector) {
		c.Request.ProxyURL, c.Request.ProxyResolve, c.Request.FollowRedirects = proxy.URL, model.ProxyResolveProxy, true
		c.Request.DeniedTargets = []string{"denied.example"}
	})
	for _, sent := range []string{"http://ok.example/", "http://known-to-the-proxy.example/"} {
		before, _ := proxy.seen()
		if _, err := FetchCollector(context.Background(), sent, c, RequestOverrides{}, nil); err != nil {
			t.Errorf("%s: %v", sent, err)
		}
		if after, _ := proxy.seen(); len(after) != len(before)+1 || after[len(before)] != "GET "+sent {
			t.Errorf("%s: the proxy was asked %q, want the name", sent, after[len(before):])
		}
	}
	for _, refused := range []string{
		"http://denied.example/", "http://metadata.google.internal/", "http://169.254.169.254/", "http://[fd20:ce::254]/",
		"http://[64:ff9b::a9fe:a9fe]/", "http://2852039166/", "http://seen.example/",
	} {
		before, _ := proxy.seen()
		if err := fetchRefused(t, refused, c); !errors.Is(err, ErrTargetRefused) {
			t.Errorf("%s: %v, want it refused", refused, err)
		}
		if after, _ := proxy.seen(); len(after) != len(before) {
			t.Errorf("%s: the proxy was asked %q", refused, after[len(before):])
		}
		if err := fetchRefused(t, "http://ok.example/?to="+refused, c); !errors.Is(err, ErrTargetRefused) {
			t.Errorf("a redirect to %s: %v, want it refused", refused, err)
		}
		if after, _ := proxy.seen(); len(after) != len(before)+1 {
			t.Errorf("a redirect to %s: the proxy was asked %q, want the first request alone", refused, after[len(before):])
		}
	}
}

// Private networks are what the exporter monitors: with no lists, or with
// denied_targets that name others, their addresses are taken over IPv4,
// IPv6 and NAT64 alike.
func TestPrivateNetworksAreNotRefused(t *testing.T) {
	for _, denied := range [][]string{nil, {"203.0.113.0/24"}} {
		policy, err := CompileTargetPolicy(nil, denied)
		if err != nil {
			t.Fatal(err)
		}
		for _, host := range []string{
			"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "100.64.0.1", "169.254.1.1", "168.63.129.16",
			"::1", "fd00::1", "fd00:ec2::1", "fd20:ce::1", "fe80::1%eth0", "64:ff9b::10.1.2.3", "64:ff9b:1::10.1.2.3",
		} {
			if _, err := policy.Check(context.Background(), host, false); err != nil {
				t.Errorf("denied %v: %s: %v", denied, host, err)
			}
		}
	}
}
