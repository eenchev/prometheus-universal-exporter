//go:build select_request_types && (request_type_jmx || request_type_gcpmonitoring) && !request_type_http && !request_type_graphite

package fetch

import (
	"fmt"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// jmx's and gcpmonitoring's requests are HTTP requests (httprequest.go)
// that take no request.login, so a build of either without http and
// graphite has the checks of a login that is never there, and keeps none
// (login_none.go): it links nothing login.go links for logins.

func validateCollectorLogin(*model.Collector) error { return nil }

func checkTargetLogin(*model.Collector, *model.StaticTarget) error { return nil }

func loginCodeGrant(c *model.Collector) (*CodeGrant, error) {
	return nil, fmt.Errorf("collector %q has a request type without request.login", c.Name)
}

func checkLoginFiles(*model.Collector, *model.StaticTarget) []string { return nil }

// loginCache keeps no login in this build.
type loginCache struct{}

var logins loginCache

func (loginCache) follow([]model.Collector, []model.StaticTarget) {}

func (loginCache) reset() {}

func (loginCache) counts(string) (made, failed uint64) { return 0, 0 }

func (loginCache) refreshes(string) uint64 { return 0 }
