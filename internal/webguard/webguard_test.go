package webguard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Without Sec-Fetch-Site, which a browser sends only to https and
// localhost, the Origin decides; with it, it does.
func TestCrossSiteFallsBackToTheOriginOverPlainHTTP(t *testing.T) {
	for _, c := range []struct {
		name, host, site, origin string
		forwarded                []string
		cross                    bool
	}{
		{name: "no header at all, as Prometheus and curl", host: "10.0.0.5:8080"},
		{name: "Sec-Fetch-Site cross-site", host: "localhost:8080", site: "cross-site", cross: true},
		{name: "Sec-Fetch-Site same-site", host: "localhost:8080", site: "Same-Site", cross: true},
		{name: "Sec-Fetch-Site same-origin wins over an Origin", host: "a:8080", site: "same-origin", origin: "http://b:8080"},
		{name: "Sec-Fetch-Site none", host: "a:8080", site: "none"},
		{name: "another site's origin over plain HTTP", host: "10.0.0.5:8080", origin: "http://attacker.example", cross: true},
		{name: "the same host on another port", host: "10.0.0.5:8080", origin: "http://10.0.0.5:9090", cross: true},
		{name: "the exporter's own origin", host: "10.0.0.5:8080", origin: "http://10.0.0.5:8080"},
		{name: "letter case of the name", host: "PUE.example:8080", origin: "http://pue.EXAMPLE:8080"},
		{name: "a Host without a port takes the scheme's", host: "pue.example", origin: "https://pue.example"},
		{name: "a Host without a port is port 80 over http", host: "pue.example", origin: "http://pue.example"},
		{name: "a Host without a port and an Origin naming 80", host: "pue.example", origin: "http://pue.example:80"},
		{name: "another port of a Host without a port", host: "pue.example", origin: "http://pue.example:8081", cross: true},
		{name: "another port of a Host without a port, over https", host: "pue.example", origin: "https://pue.example:8443", cross: true},
		{name: "port 80 of an https Host without a port", host: "pue.example", origin: "https://pue.example:80", cross: true},
		{name: "another port of a proxy's host without a port", host: "10.0.0.5:8080", origin: "http://pue.example:8081", forwarded: []string{"pue.example"}, cross: true},
		{name: "a proxy's host without a port, over https", host: "10.0.0.5:8080", origin: "https://pue.example", forwarded: []string{"pue.example"}},
		{name: "a proxy's host with the Origin's port", host: "10.0.0.5:8080", origin: "http://pue.example:8081", forwarded: []string{"pue.example:8081"}},
		{name: "an IPv6 address", host: "[fd00::1]:8080", origin: "http://[fd00::1]:8080"},
		{name: "a proxy that rewrites the Host", host: "10.0.0.5:8080", origin: "https://pue.example", forwarded: []string{"other.example, pue.example"}},
		{name: "a proxy's host that is not the origin", host: "10.0.0.5:8080", origin: "https://attacker.example", forwarded: []string{"pue.example"}, cross: true},
		{name: "the null origin of a sandboxed frame", host: "10.0.0.5:8080", origin: "null", cross: true},
		{name: "an origin of another scheme", host: "10.0.0.5:8080", origin: "file://", cross: true},
	} {
		r := httptest.NewRequest(http.MethodPost, "/-/reload", nil)
		r.Host = c.host
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		for _, f := range c.forwarded {
			r.Header.Add("X-Forwarded-Host", f)
		}
		why, cross := CrossSite(r)
		if cross != c.cross || (cross && why == "") {
			t.Errorf("%s: cross %v (%q), want %v", c.name, cross, why, c.cross)
		}
	}
}

// Only a name that an attacker could answer for is refused: one under a
// public suffix, unless listed.
func TestHostsRefuseOnlyNamesAnAttackerCouldAnswerFor(t *testing.T) {
	hosts, err := ParseHosts(" pue.example.com , *.corp.example.org.,")
	if err != nil {
		t.Fatal(err)
	}
	for host, allowed := range map[string]bool{
		"":                                  true,
		"10.0.0.5:8080":                     true,
		"[fd00::1]:8080":                    true,
		"localhost:8080":                    true,
		"app.localhost":                     true,
		"pue:8080":                          true,
		"pue.monitoring.svc:8080":           true,
		"pue.monitoring.svc.cluster.local.": true,
		"printer.local":                     true,
		"pue.internal":                      true,
		"router.home.arpa":                  true,
		"pue.example.com:8080":              true,
		"PUE.Example.Com.":                  true,
		"a.b.corp.example.org":              true,
		"corp.example.org":                  false,
		"rebind.attacker.example:8080":      false,
		"localhost.attacker.example":        false,
		"127.0.0.1.nip.io":                  false,
		"svc.attacker.example":              false,
		"other.example.com":                 false,
		"pue.example.com.attacker.example":  false,
		"internal.attacker.example:18080":   false,
	} {
		err := hosts.Allow(host)
		if (err == nil) != allowed {
			t.Errorf("Allow(%q) = %v, want allowed %v", host, err, allowed)
		}
		if err != nil && !errors.Is(err, ErrRebindable) {
			t.Errorf("Allow(%q) = %v, which is not ErrRebindable", host, err)
		}
	}
	var none *Hosts
	if err := none.Allow("pue.example.com"); err == nil {
		t.Error("no list allowed a public name")
	}
}

func TestParseHostsRefusesWhatIsNoName(t *testing.T) {
	for _, raw := range []string{"http://pue.example", "pue.example:8080", "pue.example/x", "*", "*.", "a..b", "pü.example", "*.*.example"} {
		if _, err := ParseHosts(raw); err == nil {
			t.Errorf("ParseHosts(%q) took it", raw)
		}
	}
}
