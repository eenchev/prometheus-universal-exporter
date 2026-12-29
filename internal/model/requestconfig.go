package model

import (
	"cmp"
	"fmt"
	"reflect"
	"regexp"

	"gopkg.in/yaml.v3"
)

// WrittenBlock is a folded block scalar as its file writes it: Header, its
// indicator and chomping (>-), and Lines, its lines without the block's
// indentation, a more indented line keeping what it has beyond it.
type WrittenBlock struct {
	Header string
	Lines  []string
}

// RequestConfig is a collector's request block: how the target is reached.
// Which keys apply depends on Type. Its fields are the common part, type and
// the keys several request types take; a key only one type takes is a field
// of that type's own struct, which Own holds (requestkeys.go).
type RequestConfig struct {
	// Type selects how the collector reaches its data. It is required; see
	// fetch/requesttype.go for the types and the keys each accepts.
	Type                 string            `yaml:"type"`
	Path                 string            `yaml:"path"`
	Query                map[string]string `yaml:"query"`
	Headers              map[string]string `yaml:"headers"`
	BasicAuth            *BasicAuth        `yaml:"basic_auth"`
	BearerToken          string            `yaml:"bearer_token"`
	BearerTokenFile      string            `yaml:"bearer_token_file"`
	ForwardAuthorization bool              `yaml:"forward_authorization"`
	ForwardHeaders       []string          `yaml:"forward_headers"`
	TLS                  TLSConfig         `yaml:"tls"`
	Retry                RetryConfig       `yaml:"retry"`
	FollowRedirects      bool              `yaml:"follow_redirects"`
	EnableHTTP2          bool              `yaml:"enable_http2"`
	NewConnection        bool              `yaml:"new_connection"`
	AllowedSchemes       []string          `yaml:"allowed_schemes"`
	// Format is what the answer of a type that makes its own is: jmx's
	// document or jmx_exporter, gcpmonitoring's document or
	// stackdriver_exporter, or with promql document or prometheus. Each
	// type holds it to its own values.
	Format string `yaml:"format"`
	// IPFamily is the address family the requests connect over: ip4 or
	// ip6 alone, prefer_ip4 or prefer_ip6 first, and "" for Go's own
	// choice, both families raced (fetch/ipfamily.go).
	IPFamily string `yaml:"ip_family"`
	// UnixSocket is the absolute path of the Unix domain socket that
	// requests use instead of connecting to the target's host: every
	// request of an http collector (fetch/unixsocket.go) and a tcp
	// collector's exchange. Set only in the configuration: no probe
	// parameter, static target or defaults block sets it.
	UnixSocket string `yaml:"unix_socket"`
	// RedirectTrustedHosts are the hosts, besides the origin the request is
	// made to, that a followed redirect may carry the request's headers,
	// credentials and body to: host names, globs of them and IP addresses
	// (fetch/redirecttrust.go).
	RedirectTrustedHosts []string `yaml:"redirect_trusted_hosts"`
	// AllowedTargets and DeniedTargets are the hosts, host globs, addresses
	// and networks the collector's requests may, and may not, reach.
	AllowedTargets []string `yaml:"allowed_targets"`
	DeniedTargets  []string `yaml:"denied_targets"`
	// AcceptStatus is the HTTP statuses whose answers are decoded, such as
	// [200, 503] or ["2xx", 503]; every 2xx when empty.
	AcceptStatus []string `yaml:"accept_status"`
	// Root and MaxAge belong to the types that read files, localfile,
	// sshfile and s3file: the directory they may read under, and how old a
	// file may be before a scrape refuses it as stale.
	Root   string   `yaml:"root"`
	MaxAge Duration `yaml:"max_age"`
	// Files, MaxFiles and MaxTotalBytes turn such a collector into a
	// directory reader: every file of the directory whose name matches one of
	// the patterns is read and checked on its own (fetch/filesource/directory.go).
	Files         []string `yaml:"files"`
	MaxFiles      int      `yaml:"max_files"`
	MaxTotalBytes ByteSize `yaml:"max_total_bytes"`
	// Username and the credential files belong to the types that log in as
	// an account: sshfile and sshexec (the remote account, with its private
	// key or password), and sql, redis and ldap
	// (fetch/requesttype_<name>.go).
	Username       string `yaml:"username"`
	PrivateKeyFile string `yaml:"private_key_file"`
	PasswordFile   string `yaml:"password_file"`
	// The other SSH keys belong to sshfile and sshexec, which share how they
	// connect (fetch/sshclient/conn.go): the file of the private key's passphrase;
	// the known_hosts file for the host key; the keepalive settings and idle
	// timeout of the connection kept to a host (nil for the default, 0 to
	// switch each off); and the maximum number of connections the collector
	// holds open at once (0 for no limit).
	PassphraseFile     string    `yaml:"passphrase_file"`
	KnownHostsFile     string    `yaml:"known_hosts_file"`
	KeepaliveInterval  *Duration `yaml:"keepalive_interval"`
	KeepaliveCountMax  *int      `yaml:"keepalive_count_max"`
	IdleTimeout        *Duration `yaml:"idle_timeout"`
	MaxOpenConnections int       `yaml:"max_open_connections"`
	// KeepConnection keeps the connection of a scrape for the next ones, of
	// the types that otherwise make one for each scrape (fetch/keptconns.go,
	// and mqtt its own way). IdleTimeout then applies to it too.
	KeepConnection bool `yaml:"keep_connection,omitempty"`
	// Connections is how many connections a sql collector, or one with
	// KeepConnection but mqtt's, holds to a target, and how sql keeps them.
	Connections *Connections `yaml:"connections,omitempty"`
	// Unit and Read belong to modbus, modbusrtu and solarmanv5, which carry
	// the same requests: the unit asked, and the reads of a scrape, one request each
	// (fetch/modbusregs). Both are omitted from YAML when unset.
	Unit *int         `yaml:"unit,omitempty"`
	Read []ModbusRead `yaml:"read,omitempty"`
	// StartTLS belongs to the types that begin TLS on a plaintext
	// connection. For tcp and tlscert it is the protocol, one of
	// StartTLSProtocols, whose own request for TLS is spoken after the
	// server's greeting, none when empty (fetch/starttls.go). smtp and ldap
	// speak one protocol: for them it is whether TLS is begun, one of
	// StartTLSModes, auto being smtp's alone.
	StartTLS string `yaml:"starttls"`
	// Auth and XOAuth2 belong to smtp, imap and pop3: the login mechanism
	// (plain, login, cram-md5, xoauth2 or oauthbearer, plus user and apop
	// for pop3; empty for the type's own choice), and the source of the
	// OAuth 2.0 access token for xoauth2 and oauthbearer
	// (fetch/mailauth/xoauth2.go). Both are omitted from YAML when unset.
	Auth    string         `yaml:"auth,omitempty"`
	XOAuth2 *XOAuth2Config `yaml:"xoauth2,omitempty"`
	// AllowPlaintext belongs to imap, pop3 and gnmi: log in over a connection
	// that is not TLS, to a server that has none.
	AllowPlaintext bool `yaml:"allow_plaintext,omitempty"`
	// Login belongs to the http and graphite types: a login the exporter
	// makes before it asks the target, whose token it sends on the
	// request (fetch/login.go). Left out of a collector written as YAML
	// when unset.
	Login *LoginConfig `yaml:"login,omitempty"`
	// RateLimit belongs to http and graphite: how many requests per second
	// the collector sends to one origin of a target, however many probes,
	// static targets, retries or pages ask at once (fetch/ratelimit.go).
	// Omitted from YAML when unset.
	RateLimit *RateLimitConfig `yaml:"rate_limit,omitempty"`
	// ProxyURL belongs to http and graphite: the proxy that every request
	// of the collector, including its login, goes through instead of the
	// environment's, or ProxyDirect for none; "" keeps the environment's
	// (fetch/proxy.go). ProxyBasicAuth is the files of the credentials
	// sent to that proxy, which its URL may not carry. Both are omitted
	// from YAML when unset.
	ProxyURL       string          `yaml:"proxy_url,omitempty"`
	ProxyBasicAuth *ProxyBasicAuth `yaml:"proxy_basic_auth,omitempty"`
	// ProxyResolve belongs to http, graphite and the other types that
	// reach their targets through a proxy: who looks a target's name up
	// behind one. ProxyResolveExporter, or "", has the exporter look it
	// up, check the address and ask the proxy for that address;
	// ProxyResolveProxy leaves the name to the proxy (fetch/proxypin.go).
	ProxyResolve string `yaml:"proxy_resolve,omitempty"`

	// Own holds the keys that only the collector's request type takes, in
	// a value of the struct that its registration declares
	// (fetch.RequestType.Config; requestkeys.go); nil for a type that takes
	// none or that the build left out. Its keys are written flat beside the
	// ones above.
	Own any `yaml:"-"`
	// Foreign are the keys of other request types' own that the request
	// block sets, which the validation refuses: a collector it accepts has
	// none.
	Foreign []string `yaml:"-"`
	// Order is the keys the request block sets, and those of each mapping
	// it holds directly as retry.codes, in the order the file has them
	// (keyorder.go), so that of several keys the validation refuses it
	// names the first in the file; nil for a block built in code.
	Order []string `yaml:"-"`
}

// XOAuth2Config is request.xoauth2: the source of the OAuth 2.0 access token
// of a mail collector's XOAUTH2 or OAUTHBEARER login. It is either a file
// holding a token that something else keeps current, or a grant at
// token_url: the refresh token grant (RFC 6749 § 6), named by GrantType or the
// default, or the client credentials grant (§ 4.4), with which a service
// account logs in to mailboxes.
type XOAuth2Config struct {
	TokenFile        string   `yaml:"token_file,omitempty"`
	GrantType        string   `yaml:"grant_type,omitempty"`
	TokenURL         string   `yaml:"token_url,omitempty"`
	ClientID         string   `yaml:"client_id,omitempty"`
	ClientIDFile     string   `yaml:"client_id_file,omitempty"`
	ClientSecretFile string   `yaml:"client_secret_file,omitempty"`
	RefreshTokenFile string   `yaml:"refresh_token_file,omitempty"`
	Scopes           []string `yaml:"scopes,omitempty"`
	// KeepFile is where the refresh token the endpoint answers in place of
	// the file's is written, to be read after a restart.
	KeepFile string `yaml:"keep_file,omitempty"`
}

// RateLimitConfig is request.rate_limit: the requests a second a collector
// sends to one origin, and how many it may send at once after a pause. Its
// JSON names are its keys', for --dry-run, which shows it.
type RateLimitConfig struct {
	RequestsPerSecond float64 `yaml:"requests_per_second" json:"requests_per_second"`
	// Burst is nil until the load fills in its default, 1.
	Burst *int `yaml:"burst" json:"burst,omitempty"`
}

// HostRateLimit is an entry of rate_limits: a rate limit, as
// request.rate_limit writes one, that every http and graphite request to one
// of Hosts takes a turn under, whichever collector, probe or static target
// sends it. Name labels its self-metrics.
type HostRateLimit struct {
	Name      string          `yaml:"name"`
	Hosts     []string        `yaml:"hosts"`
	RateLimit RateLimitConfig `yaml:"rate_limit"`
	// Share is cluster when the rate is the whole cluster's, which an
	// exporter in allocator mode takes its share of; "" or instance when
	// it is each instance's.
	Share string `yaml:"share"`
}

// LoginConfig is request.login: how the exporter obtains the token that it
// sends to an http or graphite target.
//   - json posts a JSON object of Fields and FieldFiles to URL and reads the
//     token from the answer's body (Token, a jq expression), a header
//     (TokenHeader) or a cookie (TokenCookie).
//   - steps makes a list of requests, each reading values from its answer,
//     one of which is the token.
//   - oauth2 requests a token from URL with the client credentials grant
//     (RFC 6749 § 4.4) or, with GrantType refresh_token, with the refresh
//     token of RefreshTokenFile (§ 6).
//
// A secret is read from a file at each login, never written in the
// configuration.
type LoginConfig struct {
	Type string `yaml:"type" json:"type"`
	// URL is where the login is sent: absolute, or relative to the target.
	URL string `yaml:"url" json:"url"`
	// Fields and FieldFiles are the members of a json login's body: each
	// of Fields as written, each of FieldFiles read from its file.
	Fields     map[string]string `yaml:"fields" json:"fields,omitempty"`
	FieldFiles map[string]string `yaml:"field_files" json:"field_files,omitempty"`
	// Token, TokenHeader and TokenCookie say where a json login's answer
	// holds the token; ExpiresIn is the jq expression of its lifetime in
	// seconds.
	Token       string `yaml:"token" json:"token,omitempty"`
	TokenHeader string `yaml:"token_header" json:"token_header,omitempty"`
	TokenCookie string `yaml:"token_cookie" json:"token_cookie,omitempty"`
	ExpiresIn   string `yaml:"expires_in" json:"expires_in,omitempty"`
	// ClientID, ClientIDFile, ClientSecretFile, Scopes, EndpointParams
	// and AuthStyle are an oauth2 login's.
	ClientID         string `yaml:"client_id" json:"client_id,omitempty"`
	ClientIDFile     string `yaml:"client_id_file" json:"client_id_file,omitempty"`
	ClientSecretFile string `yaml:"client_secret_file" json:"client_secret_file,omitempty"`
	// GrantType is an oauth2 login's grant_type: client_credentials when
	// empty, or refresh_token, which sends the refresh token held in
	// RefreshTokenFile, a user's consent given once, for an API that acts
	// on a user's account, such as Gmail's.
	GrantType        string            `yaml:"grant_type" json:"grant_type,omitempty"`
	RefreshTokenFile string            `yaml:"refresh_token_file" json:"refresh_token_file,omitempty"`
	Scopes           []string          `yaml:"scopes" json:"scopes,omitempty"`
	EndpointParams   map[string]string `yaml:"endpoint_params" json:"endpoint_params,omitempty"`
	AuthStyle        string            `yaml:"auth_style" json:"auth_style,omitempty"`
	// SigningKeyFile, Issuer, Subject, Audience, KeyID, Claims, Lifetime
	// and Exchange belong to a jwt login (fetch/loginjwt.go): the JWT's
	// signing key, its iss, sub and aud claims, its header's kid, further
	// claims, its validity, and how it is exchanged for a token (form, as
	// the RFC 7523 assertion, or bearer, as the request's credential).
	SigningKeyFile string            `yaml:"signing_key_file" json:"signing_key_file,omitempty"`
	Issuer         string            `yaml:"issuer" json:"issuer,omitempty"`
	Subject        string            `yaml:"subject" json:"subject,omitempty"`
	Audience       string            `yaml:"audience" json:"audience,omitempty"`
	KeyID          string            `yaml:"key_id" json:"key_id,omitempty"`
	Claims         map[string]string `yaml:"claims" json:"claims,omitempty"`
	Lifetime       Duration          `yaml:"lifetime" json:"lifetime,omitempty"`
	Exchange       string            `yaml:"exchange" json:"exchange,omitempty"`
	// TTL is how long a token is used when the answer does not say how
	// long it lasts; unset, until the target answers 401.
	TTL Duration `yaml:"ttl" json:"ttl,omitempty"`
	// Header and Prefix are how the token is sent: Authorization and
	// "Bearer " when unset, and, with TokenCookie, as the cookie it was.
	Header string  `yaml:"header" json:"header,omitempty"`
	Prefix *string `yaml:"prefix" json:"prefix,omitempty"`
	// TLS is the login's own tls block, for a login server the target's
	// does not fit; unset, the collector's request.tls.
	TLS *TLSConfig `yaml:"tls" json:"tls,omitempty"`
	// ReloginOn are the statuses of a target's answer that drop the token
	// it was sent and send the request again with a new login's: 401 when
	// unset. Any type of login.
	ReloginOn []int `yaml:"relogin_on" json:"relogin_on,omitempty"`
	// Steps, RefreshSteps, Values, SecretFiles, ExpiresAt, Keep and
	// KeepFile belong to a steps login (fetch/loginsteps.go):
	//   - Steps: the requests of a full login, in order, each reading values
	//     from its answer for the following steps and the token;
	//   - RefreshSteps: the requests that make a new token from the values
	//     kept from a full login;
	//   - Values and SecretFiles: values written in the configuration and
	//     values read from files;
	//   - ExpiresAt: the value holding the token's expiry (ExpiresIn holds
	//     its lifetime);
	//   - Keep: the values kept for RefreshSteps, each with a duration;
	//   - KeepFile: where the token and kept values are written, to be read
	//     after a restart. An oauth2 login of the refresh token grant takes
	//     it too, for the refresh token that replaced the file's.
	// Token and ExpiresIn, a json login's jq expressions, name values in a
	// steps login.
	Steps        []LoginStep         `yaml:"steps" json:"steps,omitempty"`
	RefreshSteps []LoginStep         `yaml:"refresh_steps" json:"refresh_steps,omitempty"`
	Values       map[string]string   `yaml:"values" json:"values,omitempty"`
	SecretFiles  map[string]string   `yaml:"secret_files" json:"secret_files,omitempty"`
	ExpiresAt    string              `yaml:"expires_at" json:"expires_at,omitempty"`
	Keep         map[string]Duration `yaml:"keep" json:"keep,omitempty"`
	KeepFile     string              `yaml:"keep_file" json:"keep_file,omitempty"`
}

// LoginStep is one request of a steps login: where it goes and how, what
// it sends, the statuses it is answered with when it succeeds, and the
// values it reads from the answer. Its query, header, form, json and oauth1
// values may hold {{login.<name>}}, a value of the login's.
type LoginStep struct {
	URL     string                  `yaml:"url" json:"url"`
	Method  string                  `yaml:"method" json:"method,omitempty"`
	Query   map[string]string       `yaml:"query" json:"query,omitempty"`
	Headers map[string]string       `yaml:"headers" json:"headers,omitempty"`
	Form    map[string]string       `yaml:"form" json:"form,omitempty"`
	JSON    map[string]string       `yaml:"json" json:"json,omitempty"`
	OAuth1  *LoginOAuth1            `yaml:"oauth1" json:"oauth1,omitempty"`
	Status  []int                   `yaml:"status" json:"status,omitempty"`
	Extract map[string]LoginExtract `yaml:"extract" json:"extract,omitempty"`
}

// LoginOAuth1 signs a step's request with OAuth 1.0a's HMAC-SHA1 (RFC
// 5849): the consumer's key and secret, and, when the step has one, the
// token and its secret, each a value or text holding {{login.<name>}}.
type LoginOAuth1 struct {
	ConsumerKey    string `yaml:"consumer_key" json:"consumer_key"`
	ConsumerSecret string `yaml:"consumer_secret" json:"consumer_secret"`
	Token          string `yaml:"token" json:"token,omitempty"`
	TokenSecret    string `yaml:"token_secret" json:"token_secret,omitempty"`
}

// LoginExtract is where a step's answer holds a value, exactly one of: a
// regular expression on the body, its first group or the whole match; a jq
// expression on the body read as JSON; a field of the body read as a form;
// a header; or a cookie the answer sets.
type LoginExtract struct {
	Regex  string `yaml:"regex" json:"regex,omitempty"`
	JSON   string `yaml:"json" json:"json,omitempty"`
	Form   string `yaml:"form" json:"form,omitempty"`
	Header string `yaml:"header" json:"header,omitempty"`
	Cookie string `yaml:"cookie" json:"cookie,omitempty"`
}

// The values of request.login.type and request.login.auth_style.
var (
	LoginTypes = []string{"json", "oauth2", "jwt", "steps"}
	// LoginExchanges are how a jwt login hands its JWT in.
	LoginExchanges  = []string{"form", "bearer"}
	LoginAuthStyles = []string{"header", "params"}
	// LoginGrantTypes are request.login.grant_type's of an oauth2 login.
	LoginGrantTypes = []string{"client_credentials", "refresh_token"}
)

// Connections is a collector's request.connections, and a static target's:
// how many connections the collector holds to a target, and, for sql, how
// long and how they are kept alive. The types with request.keep_connection
// take MaxPerTarget and MaxIdlePerTarget. A key left out is nil, the
// default, or, in a static target's block, the collector's.
type Connections struct {
	MaxPerTarget     *int          `yaml:"max_per_target"`
	MaxIdlePerTarget *int          `yaml:"max_idle_per_target"`
	MaxTargets       *int          `yaml:"max_targets"`
	IdleTimeout      *Duration     `yaml:"idle_timeout"`
	MaxLifetime      *Duration     `yaml:"max_lifetime"`
	Keepalive        *SQLKeepalive `yaml:"keepalive"`
}

// SQLKeepalive is request.connections.keepalive: how often a kept
// connection is checked, 0 for never, and how: tcp, by TCP keepalives, or
// ping, by asking the database.
type SQLKeepalive struct {
	Interval *Duration `yaml:"interval"`
	Check    string    `yaml:"check"`
}

// PaginationConfig is an http collector's request.pagination: how the next
// page of an answer is found, where each page holds its items, and how many
// pages one trip fetches at most.
type PaginationConfig struct {
	// Type is how the next page is found: link, the Link header's
	// rel="next"; next_url, a URL Next reads from the page; cursor, a value
	// Next reads from the page, sent as the query parameter Param; page, a
	// page number in Param counting from Start; offset, an offset in Param
	// from Start, moved on by the items received or by Size.
	Type string `yaml:"type" json:"type,omitempty"`
	// Items is the jq path of the array each page holds its items in, such
	// as .items, or . for a page that is an array.
	Items string `yaml:"items" json:"items,omitempty"`
	// Next is the jq expression of the next page's URL (next_url) or cursor
	// (cursor); null, false or "" ends the pagination.
	Next  string `yaml:"next" json:"next,omitempty"`
	Param string `yaml:"param" json:"param,omitempty"`
	// Start is the first page's number (page, 1 when unset) or offset
	// (offset, 0 when unset).
	Start *int `yaml:"start" json:"start,omitempty"`
	// Size is how far the offset moves from one page to the next; unset,
	// by the number of items the page held.
	Size int `yaml:"size" json:"size,omitempty"`
	// MaxPages is the most pages one trip fetches, the first included;
	// DefaultMaxPages when unset, at most MaxMaxPages.
	MaxPages int `yaml:"max_pages" json:"max_pages,omitempty"`
}

// The pagination types, the default of request.pagination.max_pages and its
// largest value.
const (
	PaginationLink    = "link"
	PaginationNextURL = "next_url"
	PaginationCursor  = "cursor"
	PaginationPage    = "page"
	PaginationOffset  = "offset"
	DefaultMaxPages   = 10
	MaxMaxPages       = 1000
)

// PaginationTypes are the values of request.pagination.type.
var PaginationTypes = []string{PaginationLink, PaginationNextURL, PaginationCursor, PaginationPage, PaginationOffset}

// StartTLSProtocols are the values of request.starttls, in the order an
// error lists them. They are here, not beside the code that speaks them
// (fetch/starttls.go), because the configuration schema, the same in every
// build, names them even in a build without the types that take the key.
var StartTLSProtocols = []string{"smtp", "imap", "pop3", "ftp"}

// StartTLSModes are the values of request.starttls of the types that speak one
// protocol, smtp and ldap.
var StartTLSModes = []string{"auto", "required", "never"}

// GRPCCodeNames are the gRPC status codes by number, as a configuration
// names them in request.retry.codes and accept_codes, in any case. They
// are here, apart from the grpc request type, for the schemas of every
// build to name them.
var GRPCCodeNames = []string{
	"OK", "CANCELLED", "UNKNOWN", "INVALID_ARGUMENT", "DEADLINE_EXCEEDED",
	"NOT_FOUND", "ALREADY_EXISTS", "PERMISSION_DENIED", "RESOURCE_EXHAUSTED",
	"FAILED_PRECONDITION", "ABORTED", "OUT_OF_RANGE", "UNIMPLEMENTED",
	"INTERNAL", "UNAVAILABLE", "DATA_LOSS", "UNAUTHENTICATED",
}

// RetryConfig is request.retry: how often a failed request is tried again,
// and how long to wait before each attempt.
type RetryConfig struct {
	Attempts int `yaml:"attempts"`
	// Backoff is the most the wait before the first retry may be. Each
	// retry after it may wait up to twice as long as the one before, up
	// to MaxBackoff, and waits a random time up to that.
	Backoff Duration `yaml:"backoff"`
	// MaxBackoff bounds the wait before a retry; 0 leaves it to the
	// probe's time.
	MaxBackoff Duration `yaml:"max_backoff"`
	// AttemptTimeout is the most time one attempt may take, so a retry is
	// left time when one hangs; 0 lets an attempt take what the probe has
	// left.
	AttemptTimeout Duration `yaml:"attempt_timeout"`
	// Budget bounds the collector's retries by its requests (RetryBudget).
	Budget *RetryBudget `yaml:"budget"`
	// NonIdempotent lets a request whose method is not idempotent, such as
	// POST, be retried. Unset, only GET, HEAD, OPTIONS, TRACE, PUT and DELETE
	// are: sending a POST again may repeat what it did.
	NonIdempotent bool `yaml:"non_idempotent"`
	// Codes are the gRPC status codes a grpc request retries, by name;
	// UNAVAILABLE alone when unset. Only for the grpc type.
	Codes []string `yaml:"codes"`
	// Statuses are the HTTP statuses that an http or graphite request
	// retries, written like accept_status: 408, 425, 429 and 5xx when
	// unset. A list replaces that set; an empty one retries no status, but
	// a failed connection is still retried. Not for grpc, which retries by
	// Codes.
	Statuses []string `yaml:"statuses"`
	// RetryAfter makes the wait before retrying an answer of Statuses the
	// one its Retry-After header asks for, in place of Backoff. Off, the
	// header is not read: a target is waited for only as the collector
	// says. Not for the grpc type.
	RetryAfter bool `yaml:"retry_after"`
	// Set says the block was written, even with no key: retry: {} is a
	// retry asked for with none of its settings, which a type that retries
	// unless told otherwise (gcpmonitoring) takes for no retry.
	Set bool `yaml:"-" json:"-"`
}

// RetryBudget is request.retry.budget: over the last 10 seconds, a
// collector's retries may be at most Ratio of its requests, those that may
// be retried, and MinPerSecond more for each of the seconds, whatever its
// requests. Unset, Ratio is
// DefaultRetryBudgetRatio and MinPerSecond DefaultRetryBudgetMinPerSecond.
type RetryBudget struct {
	Ratio        *float64 `yaml:"ratio"`
	MinPerSecond *float64 `yaml:"min_per_second"`
}

// The retry budget of a collector that sets none: a fifth of its requests
// may be retried, and one retry a second whatever its requests.
const (
	DefaultRetryBudgetRatio        = 0.2
	DefaultRetryBudgetMinPerSecond = 1.0
)

// Limits are the budget's ratio and least retries a second, each defaulted
// when left out, b being nil included.
func (b *RetryBudget) Limits() (ratio, minPerSecond float64) {
	ratio, minPerSecond = DefaultRetryBudgetRatio, DefaultRetryBudgetMinPerSecond
	if b != nil && b.Ratio != nil {
		ratio = *b.Ratio
	}
	if b != nil && b.MinPerSecond != nil {
		minPerSecond = *b.MinPerSecond
	}
	return ratio, minPerSecond
}

// UnmarshalYAML reads a retry block and marks it written (Set).
func (r *RetryConfig) UnmarshalYAML(n *yaml.Node) error {
	type plain RetryConfig
	var out plain
	if err := decodeWrittenBlock(n, &out, "model.RetryConfig"); err != nil {
		return err
	}
	*r = RetryConfig(out)
	r.Set = true
	return nil
}

// MarshalYAML writes Set as written: true (writtenBlockYAML).
func (r RetryConfig) MarshalYAML() (any, error) {
	type plain RetryConfig
	return writtenBlockYAML(plain(r), r.Set), nil
}

// decodeWrittenBlock decodes n, a block whose writing is a setting of its
// own (WholeBlocks), into out, whose Go type name says. A mapping a merge
// key (<<) or an alias supplies is written like one spelt out, since the
// decoder reads it the same way. Node.Decode does not refuse unknown keys
// the way the file's decoder does, so they are checked here, or a misspelt
// key would be ignored; the values are decoded all the same, so a value of
// the wrong kind is said beside them (decodeBlock).
func decodeWrittenBlock[P any](n *yaml.Node, out *P, name string) error {
	n = resolveAlias(n)
	if n.Kind != yaml.MappingNode {
		return notAMapping(n, name)
	}
	problems, err := decodeBlock(n, out, unknownKeys(n, reflect.TypeOf(*out), name))
	if err != nil || len(problems) > 0 {
		return cmp.Or(err, keyProblemsError(problems))
	}
	return nil
}

// writtenBlockYAML is how a block of WholeBlocks is written: its keys, and
// written: true when it was written (set). So the YAML of a collector, which
// a reload compares to tell a changed collector (config.encodedDefinition)
// and the exporter's cache key is made from (collectorFingerprint), differs
// between tls: {} or retry: {} and no block, which scrape differently.
func writtenBlockYAML[P any](plain P, set bool) any {
	if !set {
		return plain
	}
	return struct {
		Settings P    `yaml:",inline"`
		Written  bool `yaml:"written"`
	}{plain, true}
}

// BasicAuth is request.basic_auth: a username and a password, each written
// in the configuration or read from a file. The files are read on every
// request, so a rotated secret is picked up.
type BasicAuth struct {
	Username     string `yaml:"username"`
	UsernameFile string `yaml:"username_file"`
	Password     string `yaml:"password"`
	PasswordFile string `yaml:"password_file"`
}

// ProxyBasicAuth is request.proxy_basic_auth: the files holding the username
// and the password a collector's request.proxy_url is sent, read on every
// request so a rotated secret is picked up. Its JSON names are its keys',
// for --dry-run.
type ProxyBasicAuth struct {
	UsernameFile string `yaml:"username_file" json:"username_file"`
	PasswordFile string `yaml:"password_file" json:"password_file"`
}

// ProxyDirect is the request.proxy_url that sends a collector's requests to
// their targets directly, whatever proxy the environment names.
const ProxyDirect = "direct"

// The values of request.proxy_resolve: the exporter looks a proxied
// target's name up and asks the proxy for the address it checked, the
// default, or the proxy is asked for the name and looks it up itself.
const (
	ProxyResolveExporter = "exporter"
	ProxyResolveProxy    = "proxy"
)

// TLSConfig is a tls block: the CA to verify the server with, a client
// certificate and key, and whether verification is skipped.
//
// Its JSON names are its keys', for --dry-run, which shows a login's.
type TLSConfig struct {
	CAFile             string `yaml:"ca_file" json:"ca_file,omitempty"`
	CertFile           string `yaml:"cert_file" json:"cert_file,omitempty"`
	KeyFile            string `yaml:"key_file" json:"key_file,omitempty"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify" json:"insecure_skip_verify,omitempty"`
	// ServerName is the name the server's certificate is checked against,
	// and sent as SNI, when the target is addressed by something else, such
	// as an IP address.
	ServerName string `yaml:"server_name" json:"server_name,omitempty"`
	// Set says the tls key was written, even as an empty mapping: a type
	// that may or may not use TLS (tcp, ldap, redis, grpc, sql) uses it when
	// the block is written, so tls: {} requests TLS verified with the system
	// roots and never leaves a scrape in plaintext. It is part of the value,
	// so a written block differs from TLSConfig{}. UnmarshalYAML sets it.
	Set bool `yaml:"-" json:"-"`
}

// UnmarshalYAML reads a tls block, recording that it was written (Set).
func (t *TLSConfig) UnmarshalYAML(n *yaml.Node) error {
	type plain TLSConfig
	var out plain
	if err := decodeWrittenBlock(n, &out, "model.TLSConfig"); err != nil {
		return err
	}
	*t = TLSConfig(out)
	t.Set = true
	return nil
}

// MarshalYAML writes Set as written: true (writtenBlockYAML).
func (t TLSConfig) MarshalYAML() (any, error) {
	type plain TLSConfig
	return writtenBlockYAML(plain(t), t.Set), nil
}

// ModbusMaxReads bounds request.read.
const ModbusMaxReads = 64

// DocumentName is what the name of a value is in a document a request type
// makes of what it read: a modbus read's, a bacnet point's, an opcua
// node's.
var DocumentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// DocumentErrors is the key of such a document that lists the values the
// device refused, so no value's name.
const DocumentErrors = "errors"

// CheckDocumentName refuses name, the name at where of one of what, when it
// is no DocumentName, is DocumentErrors or seen holds it already; it adds
// it to seen.
func CheckDocumentName(where, name, what string, seen map[string]bool) error {
	if !DocumentName.MatchString(name) {
		return fmt.Errorf("%s.name %q is not a name: letters, digits and _, not starting with a digit", where, name)
	}
	if name == DocumentErrors {
		return fmt.Errorf("%s.name %q is the document's list of what could not be read; choose another name", where, name)
	}
	if seen[name] {
		return fmt.Errorf("%s.name %q is another %s's too", where, name, what)
	}
	seen[name] = true
	return nil
}

// ModbusRead is one read of a modbus, modbusrtu or solarmanv5 collector: the table and
// address it starts at, what its values are, how many, and the order of
// their bytes (fetch/modbusregs).
type ModbusRead struct {
	Name    string `yaml:"name"`
	Table   string `yaml:"table,omitempty"`
	Address int    `yaml:"address"`
	Type    string `yaml:"type,omitempty"`
	Count   int    `yaml:"count,omitempty"`
	Order   string `yaml:"order,omitempty"`
}
