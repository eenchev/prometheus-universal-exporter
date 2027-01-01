package exporter

import (
	"fmt"
	"net/http"

	"github.com/eenchev/prometheus-universal-exporter/internal/webguard"
)

// DNS rebinding lets a page of another site reach an exporter that the
// visitor's browser can reach, at localhost or on an intranet, as if the page
// were one of the exporter's own: the page's name is pointed at the
// exporter's address, its requests are same-origin, and no header tells them
// apart (webguard). With Basic Auth the browser holds no credential for the
// page's name, and the exporter refuses them. Without it, every endpoint but
// /health and /ready refuses, with 403, a request whose Host is a name that
// an attacker could answer for, unless --web.allowed-hosts lists it. Such a
// page could otherwise run probes and read their answers, open the Collectors
// page and, with web.ui.debug: dangerous, run code on the exporter's machine.
//
// An IP address, localhost, a name of one label, and names under the
// suffixes kept for private networks (Kubernetes' svc and cluster.local
// among them) are always answered: Prometheus reaches the exporter by a
// pod's address or its Service's name, and a browser by a port-forward to
// localhost or an address.

// SetAllowedHosts sets --web.allowed-hosts and turns the guard on, as main
// always does; h nil turns it off. A Server it is not set on, as in tests
// that ask by httptest's example.com, answers every Host.
func (s *Server) SetAllowedHosts(h *webguard.Hosts) { s.allowedHosts = h }

// hostGuard refuses a request whose Host could be the name of a page that
// DNS rebinding pointed at the exporter, while the exporter has no Basic
// Auth.
func (s *Server) hostGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Until an allocator's bundle arrives, basicAuthMiddleware answers 503.
		if s.allowedHosts != nil && !s.manager.Awaiting() {
			if auth := s.manager.Get().Web.BasicAuth; auth == nil || !auth.Enabled {
				if err := s.allowedHosts.Allow(r.Host); err != nil {
					http.Error(w, fmt.Sprintf("the exporter has no Basic Auth (web.basic_auth), and this request reached it by the name %q, which a page of another site could point at it (DNS rebinding); reach it by its address, by localhost or by an internal name, list the name in --web.allowed-hosts, or turn on web.basic_auth", r.Host), http.StatusForbidden)
					return
				}
			}
		}
		next(w, r)
	}
}
