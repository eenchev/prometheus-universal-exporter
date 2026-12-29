package fetch

import "github.com/eenchev/prometheus-universal-exporter/internal/model"

// HTTPParts are the parts of the http request type that graphite, jmx and
// gcpmonitoring, types of their own packages (internal/fetch/graphite,
// internal/fetch/jmx, internal/fetch/gcpmonitoring) whose requests are HTTP
// requests, build on: the checks of an HTTP request, its target and a
// static target's files, the ip_family parameter, and the logins of
// request.login. They are set in a build with http, graphite, jmx or
// gcpmonitoring (httprequest.go), the build whose files they are in, and
// are nil in any other, which has no type to read them.
type HTTPParts struct {
	// ValidateRequest checks an HTTP request when the configuration loads.
	ValidateRequest func(x *model.Collector) error
	// CheckTarget checks the target of an HTTP request.
	CheckTarget func(c *model.Collector, target string, static bool) error
	// CheckTargetTLS checks a static target's own tls block.
	CheckTargetTLS func(t *model.StaticTarget) error
	// CheckTargetLogin checks a static target against its collector's login.
	CheckTargetLogin func(c *model.Collector, t *model.StaticTarget) error
	// CheckFiles reads the files of a login and of a static target's tls
	// block (RequestType.CheckFiles).
	CheckFiles func(c *model.Collector, t *model.StaticTarget) []string
	// CodeGrant is how a user's sign-in gets a login's refresh token
	// (RequestType.CodeGrant).
	CodeGrant func(c *model.Collector) (*CodeGrant, error)
	// CheckIPFamilyOverride checks the ip_family probe parameter
	// (RequestType.CheckOverride).
	CheckIPFamilyOverride func(c *model.Collector, key string) error
	// FollowLogins, ResetLogins, Logins and LoginRefreshes are the logins
	// request.login keeps (RequestType.Follow, CloseConnections, Logins and
	// LoginRefreshes).
	FollowLogins   func(collectors []model.Collector, targets []model.StaticTarget)
	ResetLogins    func()
	Logins         func(collector string) (made, failed uint64)
	LoginRefreshes func(collector string) uint64
}

// HTTP is the build's HTTPParts.
var HTTP HTTPParts
