package fetch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// Every collector declares how it reaches its data with request.type. http
// asks a URL, localfile reads a file from the exporter's own filesystem,
// graphite asks a Graphite render API for series, grpc calls a unary gRPC
// method, sshfile reads a file from another host over SFTP, sql runs a
// statement on a database, dns resolves a name, tlscert reads the
// certificates of a TLS handshake, ntp asks an NTP server for the time,
// s3file reads an object from S3 or a store that speaks its API, kubernetes
// lists objects from a Kubernetes API server, redis reads INFO and read-only
// commands from a Redis or Valkey server, tcp sends a line to a text-protocol
// service over TCP and reads its answer, ldap searches an LDAP directory,
// sshexec runs a command on another host over SSH, icmp pings a host, and
// snmp reads an SNMP agent's objects and tables. Of the opt-in types, smtp
// holds a mail server's session without sending, modbus reads a device's
// registers, mqtt subscribes to a broker's topics, websocket reads an
// endpoint's messages, ftp reads a file from an FTP server, imap counts the
// mail of an account's mailboxes, pop3 counts that of a mailbox over POP3,
// radius authenticates an account against a RADIUS server, whois reads a
// domain's registration, sip asks a SIP server whether it answers, amqp asks
// an AMQP broker how deep its queues are, nats times a NATS server and
// reads its JetStream, kafka reads a Kafka cluster's brokers, partitions
// and consumer groups' lag, ipmi reads a server's sensors, chassis, event log
// and power draw from its BMC over IPMI 2.0, mongodb reads a MongoDB
// server's status, its replica set's and its databases' sizes, and jmx
// reads a JVM's MBeans through its Jolokia agent.
//
// The type is required rather than defaulted, so that no configuration means
// "http" by accident, and so that each type can own its rules:
//
//   - Fields and Config: the request keys it accepts, those of the common
//     part it takes and those of its own struct (requestkeys.go). A key
//     another type owns is an error for this one, so a configuration cannot
//     carry settings that are quietly ignored.
//   - Overrides: the /probe parameters it accepts. A parameter that belongs to
//     some other type is rejected with 400 rather than ignored.
//   - TargetFields: the keys a static target's request block may set.
//   - Requester: what every type does. Validate: the type's required
//     fields, defaults and cross-field rules. Fetch: how a scrape actually
//     gets its bytes; everything after it (decoding, transforms, limits,
//     caching) is shared by every type. What a target is: how it is
//     checked, how it appears in logs, and the url and http_method labels
//     of the per-request self-metrics.
//   - The optional hooks and settings: what only some types have, such as
//     a target a probe may leave out, connections kept across scrapes, or
//     files read at a request, and what the rest of the exporter knows of
//     the type, such as its self-metric families or its schema rule.

// The request types in the source tree.
const (
	RequestTypeHTTP          = "http"
	RequestTypeLocalFile     = "localfile"
	RequestTypeGraphite      = "graphite"
	RequestTypeGRPC          = "grpc"
	RequestTypeSSHFile       = "sshfile"
	RequestTypeSQL           = "sql"
	RequestTypeDNS           = "dns"
	RequestTypeTLSCert       = "tlscert"
	RequestTypeS3File        = "s3file"
	RequestTypeKubernetes    = "kubernetes"
	RequestTypeRedis         = "redis"
	RequestTypeTCP           = "tcp"
	RequestTypeLDAP          = "ldap"
	RequestTypeSSHExec       = "sshexec"
	RequestTypeNTP           = "ntp"
	RequestTypeICMP          = "icmp"
	RequestTypeSNMP          = "snmp"
	RequestTypeSMTP          = "smtp"
	RequestTypeModbus        = "modbus"
	RequestTypeMQTT          = "mqtt"
	RequestTypeWebSocket     = "websocket"
	RequestTypeFTP           = "ftp"
	RequestTypeIMAP          = "imap"
	RequestTypePOP3          = "pop3"
	RequestTypeRADIUS        = "radius"
	RequestTypeWhois         = "whois"
	RequestTypeSIP           = "sip"
	RequestTypeAMQP          = "amqp"
	RequestTypeNATS          = "nats"
	RequestTypeKafka         = "kafka"
	RequestTypeIPMI          = "ipmi"
	RequestTypeMongoDB       = "mongodb"
	RequestTypeJMX           = "jmx"
	RequestTypeGCPMonitoring = "gcpmonitoring"
	RequestTypeModbusRTU     = "modbusrtu"
	RequestTypeBACnet        = "bacnet"
	RequestTypeOPCUA         = "opcua"
	RequestTypeSolarmanV5    = "solarmanv5"
	RequestTypeChrony        = "chrony"
	RequestTypeGNMI          = "gnmi"
)

// UnixSocketPattern is the pattern that request.unix_socket of an http or tcp
// collector (unixsocketpath.go) must match in the configuration's JSON
// Schema: an absolute path, or "", which means the key is left out. Other
// requirements are left to the exporter to refuse.
const UnixSocketPattern = `^$|^/`

// KnownRequestTypes is every request type in the source tree, whether or not
// this binary was built with it, so a configuration that names a type the
// build left out is told that, rather than that the type does not exist. A
// test keeps it in step with the requesttype_<name>.go files.
var KnownRequestTypes = []string{RequestTypeHTTP, RequestTypeLocalFile, RequestTypeGraphite, RequestTypeGRPC, RequestTypeSSHFile, RequestTypeSQL, RequestTypeDNS, RequestTypeTLSCert, RequestTypeS3File, RequestTypeKubernetes, RequestTypeRedis, RequestTypeTCP, RequestTypeLDAP, RequestTypeSSHExec, RequestTypeNTP, RequestTypeICMP, RequestTypeSNMP, RequestTypeSMTP, RequestTypeModbus, RequestTypeMQTT, RequestTypeWebSocket, RequestTypeFTP, RequestTypeIMAP, RequestTypePOP3, RequestTypeRADIUS, RequestTypeWhois, RequestTypeSIP, RequestTypeAMQP, RequestTypeNATS, RequestTypeKafka, RequestTypeIPMI, RequestTypeMongoDB, RequestTypeJMX, RequestTypeGCPMonitoring, RequestTypeModbusRTU, RequestTypeBACnet, RequestTypeOPCUA, RequestTypeSolarmanV5, RequestTypeChrony, RequestTypeGNMI}

// optInRequestTypes are the types of KnownRequestTypes that a default build
// leaves out, as it leaves out the sql type's opt-in drivers. A type may be
// opt-in when it links into the binary what few deployments want. A build
// carries it only when asked, with its request_type_<name> tag, and its file
// is built under that tag alone (make new-request-type OPT_IN=1). A test
// keeps the list in step with the files' constraints.
var optInRequestTypes = []string{RequestTypeSMTP, RequestTypeModbus, RequestTypeMQTT, RequestTypeWebSocket, RequestTypeFTP, RequestTypeIMAP, RequestTypePOP3, RequestTypeRADIUS, RequestTypeWhois, RequestTypeSIP, RequestTypeAMQP, RequestTypeNATS, RequestTypeKafka, RequestTypeIPMI, RequestTypeMongoDB, RequestTypeJMX, RequestTypeGCPMonitoring, RequestTypeModbusRTU, RequestTypeBACnet, RequestTypeOPCUA, RequestTypeSolarmanV5, RequestTypeChrony, RequestTypeGNMI}

// Requester is what every request type does: each type's registration
// gives a small value implementing it (requesttype_<name>.go), whose
// methods are the type's own.
type Requester interface {
	// Validate checks a collector's request and fills in its defaults. Its
	// error says what is wrong, such as `request.unit 300 is not a unit id`
	// or `has no request.searches`; ValidateRequest puts the collector
	// before it.
	Validate(c *model.Collector) error
	// Fetch performs one request of a collector.
	Fetch(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded http.Header) (*HTTPResponse, error)
	// CheckTarget validates a target before anything is fetched. That is a
	// probe's target, answered with 400 when it fails, or a static target's, at
	// load; static tells the two apart. A target left out is refused before it
	// is asked, unless the type has OptionalTarget.
	CheckTarget(c *model.Collector, target string, static bool) error
	// Label and Method give the url and http_method labels of the per-request
	// self-metrics.
	Label(target string, c *model.Collector, overrides RequestOverrides) (string, error)
	Method(c *model.Collector, overrides RequestOverrides) string
	// Display renders a target for logs, error bodies and the target label
	// of a static target's health series.
	Display(target string) string
}

// URLTarget is the part of a Requester for a type whose target is a URL, as
// for http and graphite. The url label is the URL the request is made to,
// with its placeholders kept (requestLabel), and http_method is its method.
// The target is displayed without credentials (safeTarget). A type embeds it
// and overrides what differs.
type URLTarget struct{}

// Label is the URL a request is made to (requestLabel).
func (URLTarget) Label(target string, c *model.Collector, overrides RequestOverrides) (string, error) {
	return requestLabel(target, c, overrides)
}

// Method is the request's method (requestMethod).
func (URLTarget) Method(c *model.Collector, overrides RequestOverrides) string {
	return requestMethod(c, overrides)
}

// Display is the target without credentials (safeTarget).
func (URLTarget) Display(target string) string { return safeTarget(target) }

// RequestType is how one request.type reaches its data. Fields lists the
// keys of the common part it accepts, and Config holds its own keys.
// Overrides lists the probe parameters that may change them, and
// TargetFields the keys a static target may set. Its Requester validates a
// collector's request, performs one, and says what a target is. Each type
// registers itself in RequestTypes.
//
// What only some types have stays a separate field: a hook left nil, or a
// setting left zero, by the types without it. It is not a Requester method
// that every type would implement just to say it has nothing. The core asks
// about such an optional capability only of a type that has it.
type RequestType struct {
	Name string
	// Fields are the keys of model.RequestConfig's common part the type
	// accepts, those several types take; the keys only it takes are those
	// of Config.
	Fields []string
	// Config is the zero value of the struct that this type's own keys, the
	// ones only it takes, are read into. Each key is a field with its yaml
	// key, and a collector's request holds them in Own (requestkeys.go). Nil
	// for a type whose keys all belong to the common part.
	Config       any
	Overrides    []string // a name ending in "_" is a prefix, such as header_
	TargetFields []string
	Requester

	// OptionalTarget lets a probe or a static target leave target out.
	OptionalTarget bool
	// Stage names the fetch stage in logs and error bodies. Unset, "http".
	Stage string
	// CheckOverride lets a collector refuse a probe parameter, or a static
	// target's request key, that its type accepts but its configuration has
	// no use for, such as path for a localfile collector reading a directory.
	// Unset, everything the type accepts is accepted.
	CheckOverride func(c *model.Collector, key string) error
	// Query adds the query parameters the type builds itself to the URL of a
	// request made over HTTP, such as graphite's repeated target, which
	// request.query (one value per name) cannot hold. They belong to the type
	// alone: a pair of the target's own query that names one is dropped
	// (withoutQueryKeys). Unset, it adds none.
	Query func(c *model.Collector, overrides RequestOverrides) (url.Values, error)
	// ShownQuery is given a query pair the type sets itself on a request, with
	// its name and value as a server reads them. It says whether the pair was
	// set from the collector's configuration as its file writes it
	// (WrittenAsSent), or is the exporter's own, such as graphite's
	// format=json, so that a debug report shows its value (ConfiguredQuery).
	// Unset, the type sets none, or none that is shown.
	ShownQuery func(c *model.Collector, name, value string) bool
	// CheckTargetRequest checks the values of a static target's request
	// block, where CheckOverride sees only its keys. Unset, any value of an
	// accepted key is accepted.
	CheckTargetRequest func(c *model.Collector, t *model.StaticTarget) error
	// CheckPath checks the value of the path probe parameter, which is
	// refused with what it returns, before anything is sent. Unset, the
	// value is checked when the request is made.
	CheckPath func(what, path string) error
	// CheckFiles reads the files a collector's request names, or a static
	// target's when t is set, as a request would read them. It says what a
	// request would find wrong with them, for --dry-run. It checks the files
	// read at a request, which loading the configuration does not read. Unset,
	// nothing is read.
	CheckFiles func(c *model.Collector, t *model.StaticTarget) []string
	// CodeGrant is how a user's sign-in in a browser gets the refresh token
	// of c's login (authorize.go), or an error when the login takes none.
	// Unset, no login of the type does.
	CodeGrant func(c *model.Collector) (*CodeGrant, error)
	// DefaultApplies says whether a request key of a defaults block that the
	// type takes, by its top name, applies to c given c's own keys. For
	// example, dns takes tls only for transport tls. Unset, every key it takes
	// applies.
	DefaultApplies func(c *model.Collector, key string) bool
	// URLPath says the type's path is a URL path, joined onto the target,
	// which can hold no query or fragment; localfile's is a file's.
	URLPath bool
	// StatusCodes says the type's answers carry gRPC status codes. The type
	// retries by them, so request.retry takes codes and not non_idempotent,
	// which is about HTTP methods. Its collectors report the last one
	// (GRPCStatusCode). Unset, it is the other way round.
	StatusCodes bool
	// RetriesConnecting says the type's request.retry retries only the
	// connections a trip makes, those that could not be made or were closed
	// while they were (ConnectRetried): it takes attempts, backoff,
	// max_backoff and attempt_timeout, and none of the keys about answers.
	RetriesConnecting bool
	// RetryOn says what the request.retry of a type that retries no answer
	// by status or code, and not its connections, retries, as dns retries
	// a question; it takes the keys RetriesConnecting's does.
	RetryOn string
	// OwnSession says, for a collector whose scrapes share what the target
	// keeps for them, that a debug run has one of its own (OwnConnection),
	// as the run's report tells it, and "" for any other collector. Unset,
	// no collector's do.
	OwnSession func(c *model.Collector) string
	// NamedFiles lists the files a collector's request names that checking it
	// reads when the configuration loads, such as grpc's descriptor files. The
	// configuration watch stamps them (NamedFiles). Unset, it names none.
	NamedFiles func(c *model.Collector) []string
	// ReadFiles lists the paths on disk that checking a collector's request
	// looked at: the files the request names and those that reading them led
	// to. It also gives a mark of that reading (ReadFiles). Unset, checking a
	// request reads no file but those it names.
	ReadFiles func(c *model.Collector) (paths []string, read string)
	// Follow is given the collectors and static targets in force whenever the
	// per-collector state follows a configuration (FollowConfiguration). A
	// type that keeps connections across scrapes then closes those that
	// nothing in force uses any more, as one that keeps tokens drops them.
	// Unset, the type keeps none.
	Follow func(collectors []model.Collector, targets []model.StaticTarget)
	// CloseConnections closes every connection the type keeps, at shutdown,
	// and forgets its tokens.
	// Unset, it keeps none.
	CloseConnections func()
	// Connections reports, of a collector, the connections the type keeps
	// open for it now and how many it has made, for the type's own
	// self-metrics, http_exporter_<type>_connections and
	// http_exporter_<type>_connects_total. Unset, the type keeps none.
	Connections func(collector string) (open int, made uint64)
	// ConnectsCounted says one of the type's Counters counts every connection
	// it makes, kept or not, so it has no http_exporter_<type>_connects_total.
	ConnectsCounted bool
	// ConnectionLimit reports, of a collector with a limit on its
	// connections, how many of its scrapes waited for room at the limit and
	// how many failed there, for http_exporter_<type>_limit_waits_total and
	// http_exporter_<type>_limit_failures_total. Unset, the type has no such
	// limit.
	ConnectionLimit func(collector string) (waited, failed uint64)
	// ConnectionPools reports, of a collector, what the type's pools of
	// connections hold now (PoolStats). Unset, the type keeps no pools.
	ConnectionPools func(collector string) PoolStats
	// Status gives the type's own section of the status page, from the
	// collectors in force: nil when it has nothing to show, as without a
	// collector of the type. Unset, the type has no section.
	Status func(collectors []model.Collector, now time.Time) *StatusSection
	// StatusTitle is the title of that section, which its link has.
	StatusTitle string
	// Counts reports, of a collector, a count of a self-metric family the
	// type lists in Families that none of the hooks above gives, such as
	// gcpmonitoring's calls and series returned. Unset, the type has none.
	Counts func(collector, family string) float64
	// ReadsInParts says a scrape of the type may succeed without all it was
	// to read (HTTPResponse.Partial), so its static targets have
	// http_exporter_target_partial.
	ReadsInParts bool
	// ReadItem is for a type whose scrape reads several things, and whose
	// debug run may read one of them alone (RequestOverrides.ReadOnly). It
	// says what one is called for a collector, and shows one, as a form asks
	// for it. Unset, a scrape is read whole.
	ReadItem func(c *model.Collector) (label, hint string)
	// Reads says whether a scrape of target by c reads item, one of what
	// ReadItem names, from the configuration alone: nothing is asked of the
	// target. params are the target's parameters, and part, when it is set,
	// narrows the question to a part of the item, such as a monitored
	// project. The type gives it with ReadItem.
	Reads func(c *model.Collector, target string, params map[string]string, item, part string) ReadAnswer
	// ReadsNamed is Reads for a type that names its answer's series after
	// what it read, as gcpmonitoring's stackdriver_exporter format does:
	// whether a scrape of target by c reads what gives series named name in
	// the answer. ok is false when the name says nothing of it. The type
	// gives it with ReadItem.
	ReadsNamed func(c *model.Collector, target string, params map[string]string, name, part string) (answer ReadAnswer, ok bool)
	// ReadPart names what part is of a collector's items and shows one, both
	// "" when nothing narrows them.
	ReadPart func(c *model.Collector) (label, hint string)
	// Policy gives what a collector's request lets through, and how it
	// pages, that only some types have, as --dry-run shows it beside what
	// every type's does (RequestPolicy). Unset, nothing.
	Policy func(c *model.Collector) RequestPolicy
	// MethodBody gives the method and body of a collector's request made over
	// HTTP, as its configuration writes them. The shared request of http and
	// graphite sends them (fetch). Unset, there are none: the method is the
	// one the overrides carry, or GET when they carry none, and there is no
	// body.
	MethodBody func(c *model.Collector) (method, body string)
	// Logins reports how many logins a collector's request.login made and
	// how many of them failed (login.go). Unset, the type does not log in.
	Logins func(collector string) (made, failed uint64)
	// LoginRefreshes reports how many of those logins a steps login's
	// refresh_steps made.
	LoginRefreshes func(collector string) uint64

	// What the rest of the exporter knows of the type, which it reads from
	// here rather than naming the type, so a new type says it in its own
	// registration and nothing outside its files lists it.

	// Families are the per-collector self-metric families that only this
	// type's collectors have, beyond those its other settings give it:
	//   - the families of its connections with Connections and
	//     ConnectionLimit, which registering the type adds here when
	//     it lists none of them;
	//   - http_exporter_targets_refused_total with the target lists
	//     (Takes("allowed_targets"));
	//   - the pagination families with request.pagination;
	//   - the login families with Logins;
	//   - the rate limit families with request.rate_limit;
	//   - http_exporter_scrape_grpc_status_code with StatusCodes.
	Families []string
	// Counters are the counter families of the type's own that its trips
	// count in (CountType), http_exporter_<type>_<suffix>, a series of each
	// of a counter's label values for each collector of the type.
	Counters []TypeCounter
	// Revalidates says an expired cached response of the type may be
	// revalidated with a conditional request (Revalidable).
	Revalidates bool
	// TargetHint names what a target of the type's collectors is and shows the
	// forms it takes, for the Collectors page to ask for one. Examples: "URL" and "https://host:port", or "Name to resolve" and
	// "the name to resolve, such as example.com". Each type gives its own, so a
	// form never asks another type for an http target, and a type left out of a
	// build takes its words with it. Required unless NoTarget is set
	// (RegisterRequestType).
	TargetHint func(c *model.Collector) (label, hint string)
	// NoTarget says the type takes no target at all: it reads what its
	// configuration names, and the Collectors page says so in place of asking for one.
	NoTarget bool
	// DiscoverySample is the target a discovered_targets entry of the
	// type's collectors without a target_template is checked with, in place
	// of a discovered address, for a type whose targets are names and no
	// host and port: whois's domains, which a file_sd or http_sd source
	// lists. Empty for a type that takes the sample address.
	DiscoverySample string
	// AnswerHint says what a response of the type pasted on the Collectors page
	// is, as the body's field there asks for it: what the target answers,
	// for http; the rows as JSON, for sql. Required.
	AnswerHint string
	// JSONAnswer says the exporter makes the type's answer, a JSON document,
	// so its decoder is json and its transform one that reads JSON.
	JSONAnswer bool
	// JSONDocument is for a type whose answer is a JSON document the exporter
	// makes only for some collectors. When a collector's answer is one, it says
	// what that document is, as named when another decoder or transform is
	// refused; otherwise it returns "". An example is a tcp collector with
	// request.document or request.connect_only. Such a collector is held to
	// json and to the transforms that read it, like one of a JSONAnswer type.
	JSONDocument func(c *model.Collector) string
	// PromTextAnswer is for a type whose answer is Prometheus text the
	// exporter makes, with its Content-Type, for some collectors. When a
	// collector's answer is that, it says what makes it, as named when a
	// transform left to decode it with auto cannot read it; otherwise "".
	// An example is a jmx collector with request.format jmx_exporter.
	PromTextAnswer func(c *model.Collector) string
	// Decoder is the decoder a collector of the type uses when its
	// decoder.type is left out, rather than one chosen for each response.
	Decoder string
	// Rows says the type's answer is rows its driver read, value by value,
	// with no body to decode.
	Rows bool
	// FileExtensions says the type reads files, whose extension, rather
	// than a Content-Type, chooses the decoder of one left to choose.
	FileExtensions bool
	// Article is the article the type's name is read with in messages.
	// Unset, "an" before a vowel and "a" otherwise.
	Article string
	// KeyRules is what the configuration schema says of the type's own keys
	// and of what a common part's key, such as starttls, may be for the type,
	// beyond their Go types, keyed by each key's path under the request block,
	// such as send or commands[].name. It holds their descriptions and any
	// pattern, bound or required key, written as the configuration schema's
	// rules are. Unset, nothing.
	KeyRules func() map[string]map[string]any
	// SchemaRule is what the configuration schema holds a collector of the
	// type to beyond its keys: its required keys and the rules between
	// them, as Validate holds them. Unset, nothing more.
	SchemaRule func() map[string]any
	// UnusedParams words the refusal of probe parameters that nothing of a
	// collector uses (CheckPathParams). It names the places where a
	// placeholder of the type can stand (UnusedParamsIn). Unset, they are
	// http's: the path, the body, and the header and query values.
	UnusedParams func(c *model.Collector, overrides RequestOverrides, unused string) error
	// Templates lists the templated parts of a collector's request that are
	// the type's own, beyond the body, header and query values every type
	// may hold (RequestTemplates). Unset, it has none.
	Templates func(c *model.Collector, overrides RequestOverrides) []TemplateField
}

// Takes reports whether the type accepts the request key.
func (rt *RequestType) Takes(key string) bool {
	return slices.Contains(rt.Fields, key) || slices.Contains(rt.OwnKeys(), key)
}

// TypeArticle is the article the name of the request type is read with in
// messages (RequestType.Article).
func TypeArticle(name string) string {
	if rt := RequestTypes[name]; rt != nil && rt.Article != "" {
		return rt.Article
	}
	if strings.ContainsAny(name[:min(len(name), 1)], "aeiou") {
		return "an"
	}
	return "a"
}

// CollectorLoginRefreshes reports how many logins of a collector of
// requestType refresh_steps made (RequestType.LoginRefreshes); zero for a
// type that does not log in.
func CollectorLoginRefreshes(requestType, collector string) uint64 {
	if rt := RequestTypes[requestType]; rt != nil && rt.LoginRefreshes != nil {
		return rt.LoginRefreshes(collector)
	}
	return 0
}

// CollectorLogins reports how many logins a collector of requestType made
// and how many failed (RequestType.Logins); zero for a type that does not
// log in.
func CollectorLogins(requestType, collector string) (made, failed uint64) {
	if rt := RequestTypes[requestType]; rt != nil && rt.Logins != nil {
		return rt.Logins(collector)
	}
	return 0, 0
}

// RequestPolicy is what a collector's request lets through, how it pages and
// where it is sent, for the settings only some request types have
// (RequestType.Policy). It holds the gRPC status codes, other than OK, whose
// calls are answers; the pagination of a paginated answer, with its defaults
// filled in once validated; and the Unix socket an http collector's requests
// go to.
type RequestPolicy struct {
	AcceptCodes []string
	Pagination  *model.PaginationConfig
	// UnixSocket is the http type's request.unix_socket, the socket every
	// request of the collector is sent over (unixsocket.go), "" for none.
	UnixSocket string
	// Chain is the http type's request.then, nil for a collector that makes
	// one request (chain.go), and ChainReads the names of the values its
	// first request reads (request.extract).
	Chain      []model.ChainStep
	ChainReads []string
}

// CollectorPolicy is what the request of c lets through that only its type
// has (RequestType.Policy); nothing for a type without it.
func CollectorPolicy(c *model.Collector) RequestPolicy {
	if rt := RequestTypeOf(c); rt != nil && rt.Policy != nil {
		return rt.Policy(c)
	}
	return RequestPolicy{}
}

// OwnSession is what the report of a debug run of c says of the session the
// run has of its own (RequestType.OwnSession); "" when it needs none.
func OwnSession(c *model.Collector) string {
	if rt := RequestTypeOf(c); rt != nil && rt.OwnSession != nil {
		return rt.OwnSession(c)
	}
	return ""
}

// methodBody is the method and the body of a collector's request made over
// HTTP, as its configuration writes them (RequestType.MethodBody).
func methodBody(c *model.Collector) (method, body string) {
	if rt := RequestTypeOf(c); rt != nil && rt.MethodBody != nil {
		return rt.MethodBody(c)
	}
	return "", ""
}

// ConfiguredMethod is the method of a collector's request as its
// configuration writes it, with its default filled in once validated. A
// static target or a probe may replace it. It is "" for a type whose request
// has no method of its own (RequestType.MethodBody).
func ConfiguredMethod(c *model.Collector) string {
	method, _ := methodBody(c)
	return method
}

// PoolStats is what a collector's connection pools hold: the connections
// idle in them, how many targets they are open to, how many keepalive checks
// of a connection failed, and the rows the last statement returned. Rows is
// set only once a statement has returned rows (a sql collector's,
// internal/fetch/sql).
type PoolStats struct {
	Idle              int
	Targets           int
	KeepaliveFailures uint64
	Rows              *int
}

// CollectorPools reports what the pools of a collector of requestType hold
// (RequestType.ConnectionPools); nothing for a type that keeps none.
func CollectorPools(requestType, collector string) PoolStats {
	if rt := RequestTypes[requestType]; rt != nil && rt.ConnectionPools != nil {
		return rt.ConnectionPools(collector)
	}
	return PoolStats{}
}

// DefaultKeyApplies says whether a request key of a defaults block, by its
// top name, applies to c, whose request type takes it
// (RequestType.DefaultApplies).
func DefaultKeyApplies(c *model.Collector, key string) bool {
	if rt := RequestTypeOf(c); rt != nil && rt.DefaultApplies != nil {
		return rt.DefaultApplies(c, key)
	}
	return true
}

// FileWarnings reads the files the request of c names, or of the static
// target t when it is set, as a request would. It says what a request would
// find wrong with them (RequestType.CheckFiles). It returns none for a type
// that reads no file at a request.
func FileWarnings(c *model.Collector, t *model.StaticTarget) []string {
	if rt := RequestTypeOf(c); rt != nil && rt.CheckFiles != nil {
		return rt.CheckFiles(c, t)
	}
	return nil
}

// FollowConfiguration tells every built type that keeps connections across
// scrapes which collectors and static targets are in force now
// (RequestType.Follow).
func FollowConfiguration(collectors []model.Collector, targets []model.StaticTarget) {
	staticTargetCount.Store(int64(len(targets)))
	rateLimits.follow(collectors)
	followPolicies(collectors)
	for _, name := range BuiltRequestTypes() {
		if rt := RequestTypes[name]; rt.Follow != nil {
			rt.Follow(collectors, targets)
		}
	}
}

// CloseConnections closes every connection a built type keeps across
// scrapes, for the exporter's shutdown, and forgets the rate limits' buckets
// and counts with them.
func CloseConnections() {
	staticTargetCount.Store(0)
	rateLimits.reset()
	resetHostRateLimits()
	for _, name := range BuiltRequestTypes() {
		if rt := RequestTypes[name]; rt.CloseConnections != nil {
			rt.CloseConnections()
		}
	}
}

// ReadAnswer is whether a scrape reads an item (RequestType.Reads): By is
// what of the collector's request reads it, such as an entry of a list, and
// Note what the configuration alone cannot settle, "" for nothing. Unsure
// says that is whether the target reads the item at all. Err is why the
// question cannot be answered of the target.
type ReadAnswer struct {
	Reads  bool
	Unsure bool
	By     string
	Note   string
	Err    string
}

// ReadsInParts reports whether a scrape of c may succeed without all it was
// to read (RequestType.ReadsInParts).
func ReadsInParts(c *model.Collector) bool {
	rt := RequestTypeOf(c)
	return rt != nil && rt.ReadsInParts
}

// ReadItemOf is what one of the things a scrape of c reads is called, and an
// example of one (RequestType.ReadItem); "" for a collector whose scrape is
// read whole.
func ReadItemOf(c *model.Collector) (label, hint string) {
	if rt := RequestTypeOf(c); rt != nil && rt.ReadItem != nil {
		return rt.ReadItem(c)
	}
	return "", ""
}

// ReadPartOf is what narrows the items of c, and an example of one
// (RequestType.ReadPart); "" for nothing.
func ReadPartOf(c *model.Collector) (label, hint string) {
	if rt := RequestTypeOf(c); rt != nil && rt.ReadPart != nil {
		return rt.ReadPart(c)
	}
	return "", ""
}

// TargetReads says whether a scrape of target by c reads item
// (RequestType.Reads).
func TargetReads(c *model.Collector, target string, params map[string]string, item, part string) ReadAnswer {
	if rt := RequestTypeOf(c); rt != nil && rt.Reads != nil {
		return rt.Reads(c, target, params, item, part)
	}
	return ReadAnswer{}
}

// TargetReadsNamed says whether a scrape of target by c reads what gives
// series named name in the answer (RequestType.ReadsNamed); ok is false when
// the type cannot tell.
func TargetReadsNamed(c *model.Collector, target string, params map[string]string, name, part string) (answer ReadAnswer, ok bool) {
	if rt := RequestTypeOf(c); rt != nil && rt.ReadsNamed != nil {
		return rt.ReadsNamed(c, target, params, name, part)
	}
	return ReadAnswer{}, false
}

// StatusSection is a request type's own section of the status page: its
// title, the id it is linked by, a sentence on what it shows, which the
// page has behind the title's ⓘ, and its tables (RequestType.Status).
type StatusSection struct {
	Type   string        `json:"type"`
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	About  string        `json:"about"`
	Tables []StatusTable `json:"tables"`
}

// StatusTable is a table of a StatusSection: a name, which its JSON is
// keyed by, its title, a caption that explains it, which the page has
// behind the title's ⓘ, the columns' headings, and its rows, a cell for
// each column.
type StatusTable struct {
	Name    string         `json:"name"`
	Title   string         `json:"title"`
	Caption string         `json:"caption"`
	Columns []string       `json:"columns"`
	Rows    [][]StatusCell `json:"rows"`
	// More says what the rows leave out of a table too long to show whole.
	More string `json:"more,omitempty"`
	// Tab is the title of the tab the page has the table under, by
	// default its own title; tables next to each other may share one.
	Tab string `json:"-"`
	// Empty is what the page says when the table has no row.
	Empty string `json:"-"`
	// Filter is the label of a box that filters the rows by their text, for
	// a table that may be long, whose headings then sort it too. Noun is
	// what its rows are, in the plural. "" for a table without them.
	Filter string `json:"-"`
	Noun   string `json:"-"`
	// Compare orders the rows, for the Target Allocator's page to put those
	// of several exporters together. Sum says that there the rows with the
	// same first cell are one, their other cells, whole numbers, added up;
	// otherwise each row names its exporter.
	Compare func(a, b []StatusCell) int `json:"-"`
	Sum     bool                        `json:"-"`
	// Key are the columns that say what a row is of. There, of the rows of
	// one key that several exporters have, the exporter with the latest,
	// by their first cell that is a time, shows its own. Without columns
	// every exporter's show.
	Key []int `json:"-"`
}

// StatusCell is a cell: its text, and a note under it in muted text. Bad
// shows the text as a failure, Warn as what a scrape that succeeded with the
// rest could not do, and Long as text the page may shorten with
// Show all, such as an error. At is a text that is a time in RFC 3339, and
// Wide one that may break anywhere, such as a metric's name. Num is the
// number a table that sorts orders the cell by, where its text does not
// sort as one, such as a duration; every cell of a column has one or none.
type StatusCell struct {
	Text string   `json:"text"`
	Note string   `json:"note,omitempty"`
	Bad  bool     `json:"bad,omitempty"`
	Warn bool     `json:"warn,omitempty"`
	Long bool     `json:"-"`
	At   bool     `json:"-"`
	Wide bool     `json:"-"`
	Num  *float64 `json:"-"`
}

// Match is the text a row of a table with a Filter is matched by.
func (StatusTable) Match(row []StatusCell) string {
	parts := make([]string, 0, len(row))
	for _, cell := range row {
		parts = append(parts, cell.Text)
		if cell.Note != "" {
			parts = append(parts, cell.Note)
		}
	}
	return strings.Join(parts, "\n")
}

// StatusTab is a tab of a section's page: its title and its tables.
type StatusTab struct {
	Title  string
	Tables []StatusTable
}

// Tabs are the section's tables by tab, in their order.
func (s *StatusSection) Tabs() []StatusTab {
	var tabs []StatusTab
	for _, table := range s.Tables {
		title := cmp.Or(table.Tab, table.Title)
		if n := len(tabs); n == 0 || tabs[n-1].Title != title {
			tabs = append(tabs, StatusTab{Title: title})
		}
		tab := &tabs[len(tabs)-1]
		tab.Tables = append(tab.Tables, table)
	}
	return tabs
}

// StatusSections are the sections of the built types that have one, in
// the order of their names.
func StatusSections(collectors []model.Collector, now time.Time) []StatusSection {
	var out []StatusSection
	for _, name := range BuiltRequestTypes() {
		if rt := RequestTypes[name]; rt.Status != nil {
			if section := rt.Status(collectors, now); section != nil {
				out = append(out, *section)
			}
		}
	}
	return out
}

// StatusView is a page of its own that a kind of collector has: its name, as
// ?view= takes it, and its title.
type StatusView struct{ Name, Title string }

// StatusViews are the views collectors have: that of the chained ones, and
// that of each built type with a section.
func StatusViews(collectors []model.Collector) []StatusView {
	chained, types := false, map[string]bool{}
	for i := range collectors {
		types[collectors[i].Request.Type] = true
		chained = chained || CollectorPolicy(&collectors[i]).Chain != nil
	}
	var views []StatusView
	if chained {
		views = append(views, StatusView{statusviews.ChainsView, statusviews.ChainsTitle})
	}
	for _, name := range BuiltRequestTypes() {
		if title := RequestTypes[name].StatusTitle; title != "" && types[name] {
			views = append(views, StatusView{name, title})
		}
	}
	return views
}

// CollectorCount reports a count of a family of a collector of requestType
// that its type's Counts gives; 0 for a type without it.
func CollectorCount(requestType, collector, family string) float64 {
	if rt := RequestTypes[requestType]; rt != nil && rt.Counts != nil {
		return rt.Counts(collector, family)
	}
	return 0
}

// CollectorConnections reports the connections a collector of requestType
// has open now and how many it has made (RequestType.Connections); zero for
// a type that keeps none.
func CollectorConnections(requestType, collector string) (open int, made uint64) {
	if rt := RequestTypes[requestType]; rt != nil && rt.Connections != nil {
		return rt.Connections(collector)
	}
	return 0, 0
}

// CollectorConnectionLimit reports how many scrapes of a collector of
// requestType waited for room at its limit on connections, and how many
// failed there (RequestType.ConnectionLimit); zero for a type without one.
func CollectorConnectionLimit(requestType, collector string) (waited, failed uint64) {
	if rt := RequestTypes[requestType]; rt != nil && rt.ConnectionLimit != nil {
		return rt.ConnectionLimit(collector)
	}
	return 0, 0
}

// NamedFiles returns the files a collector's request names that checking it
// reads when the configuration loads (RequestType.NamedFiles). For a grpc
// collector, these are its request.protoset_file and request.proto_files,
// which its method and message are checked against. The collector need not
// have been validated: its request.type is taken as ReadFiles takes it.
//
// The files of a protobuf decoder, its decoder.protobuf.protoset_file and
// proto_files, are named as well, since its message is looked up in them.
func NamedFiles(c *model.Collector) []string {
	var files []string
	if rt := RequestTypes[c.Request.Type]; rt != nil && rt.NamedFiles != nil {
		files = rt.NamedFiles(c)
	}
	return append(files, protobufDecoderNamedFiles(c)...)
}

// ReadFiles returns the paths that checking a collector's request looked at
// on disk when the files the request names lead to others. For a grpc
// collector with descriptors: proto, these are its .proto files, the files
// those import, and the places an imported file was looked for and not found.
// The configuration watch stamps them in two cases. While a reload is
// refused, a reload refused for an imported file is retried when that file
// changes or appears, just like one refused for a file the configuration
// names. While the configuration is in force, a change to one is checked
// against the configuration at the next tick.
//
// The files are read now if they were never read or have changed since. read
// is a mark of the reading the paths come from: the same mark from a later
// call means nothing the reading looked at changed between the reading and
// that call.
//
// The collector need not have been validated: the watch asks before the
// configuration is validated, to stamp the files before the validation reads
// them. Its request.type is taken as written, as ValidateRequest takes it, so
// a collector written `type: GRPC`, which the validation refuses, has none.
//
// The .proto files of a protobuf decoder are read the same way, and what
// compiling them looked at is returned with the request's.
func ReadFiles(c *model.Collector) (paths []string, read string) {
	if rt := RequestTypes[c.Request.Type]; rt != nil && rt.ReadFiles != nil {
		paths, read = rt.ReadFiles(c)
	}
	decoderPaths, decoderRead := protobufDecoderReadFiles(c)
	if len(decoderPaths) == 0 && decoderRead == "" {
		return paths, read
	}
	return append(paths, decoderPaths...), read + "\x00" + decoderRead
}

// RequestTypes is the registry of the types built into this binary. Each type
// registers itself from its own requesttype_<name>.go file, whose build
// constraint decides whether the type is included:
//
//	//go:build !select_request_types || request_type_<name>
//
// A default build carries every type but the opt-in ones (optInRequestTypes),
// whose files are built under their own tag alone:
//
//	//go:build request_type_<name>
//
// so that -tags request_type_<name> is a default build with that type
// added. Building
// with -tags select_request_types,request_type_http carries only the listed
// ones; the others, and everything only they import, are left out of the
// binary.
//
// The map is a variable, rather than being built once, only so a test can
// register a fixture type to exercise the per-type rules with more than one
// type.
var RequestTypes = map[string]*RequestType{}

// RegisterRequestType adds a type to the registry. It is called from the
// init function of the type's file, so a duplicate is a programming error.
func RegisterRequestType(rt *RequestType) {
	if _, exists := RequestTypes[rt.Name]; exists {
		panic(fmt.Sprintf("request type %q registered twice", rt.Name))
	}
	if rt.Requester == nil {
		panic(fmt.Sprintf("request type %q registered without its Requester", rt.Name))
	}
	if !rt.NoTarget && rt.TargetHint == nil {
		panic(fmt.Sprintf("request type %q registered without saying what its target is (TargetHint), nor that it takes none (NoTarget)", rt.Name))
	}
	if rt.AnswerHint == "" {
		panic(fmt.Sprintf("request type %q registered without saying what a pasted response of it is (AnswerHint)", rt.Name))
	}
	if rt.Config != nil && reflect.TypeOf(rt.Config).Kind() != reflect.Struct {
		panic(fmt.Sprintf("request type %q registered with a Config that is no struct", rt.Name))
	}
	for _, key := range rt.OwnKeys() {
		if slices.ContainsFunc(yamlKeysOf(reflect.TypeFor[model.RequestConfig]()), func(field yamlField) bool { return field.key == key }) {
			panic(fmt.Sprintf("request type %q has its own request.%s, which is a key of the common part", rt.Name, key))
		}
		// Two types may have a key of the same name, which a request block
		// reads into the same Go type whichever its type is.
		for _, other := range registered {
			if theirs, ours := other.ownKeyType(key), rt.ownKeyType(key); theirs != nil && theirs != ours {
				panic(fmt.Sprintf("request.%s is read into %s for request type %q and into %s for %q; two types may share a key's name only with the same Go type", key, theirs, other.Name, ours, rt.Name))
			}
		}
	}
	for _, family := range connectionFamilies(rt) {
		if !slices.Contains(rt.Families, family) {
			rt.Families = append(rt.Families, family)
		}
	}
	RequestTypes[rt.Name] = rt
	registered[rt.Name] = rt
}

// connectionFamilies are the self-metric families a type has for the
// connections it keeps, as its hooks report them.
func connectionFamilies(rt *RequestType) []string {
	var suffixes []string
	if rt.Connections != nil {
		suffixes = append(suffixes, "connections")
		if !rt.ConnectsCounted {
			suffixes = append(suffixes, "connects_total")
		}
	}
	if rt.ConnectionLimit != nil {
		suffixes = append(suffixes, "limit_waits_total", "limit_failures_total")
	}
	for i, suffix := range suffixes {
		suffixes[i] = "http_exporter_" + rt.Name + "_" + suffix
	}
	return suffixes
}

// BuiltRequestTypes lists the types this binary was built with, sorted.
func BuiltRequestTypes() []string {
	names := model.SortedKeys(RequestTypes)
	return names
}

// supportedRequestTypes lists the built types for error messages.
func supportedRequestTypes() string {
	return strings.Join(BuiltRequestTypes(), ", ")
}

// suggestedRequestType is the type the message for a missing request.type
// shows: http, the one most collectors want, or, in a build that left http
// out, the first of the types it does carry, so that what the message says
// to write is never a type this build goes on to refuse.
func suggestedRequestType() string {
	built := BuiltRequestTypes()
	if len(built) == 0 || slices.Contains(built, RequestTypeHTTP) {
		return RequestTypeHTTP
	}
	return built[0]
}

// unbuiltTypeError is the refusal of a collector's type when the build leaves
// it out (UnbuiltTypeError); nil for a type the tree does not know.
func unbuiltTypeError(requestType string, optIn []string) error {
	return unbuiltError(fmt.Sprintf("uses request.type %q", requestType), requestType, optIn)
}

// UnbuiltTypeError is the refusal of what, which needs requestType, a type
// of the source tree this build leaves out: for an opt-in type, how to
// build with it, and for any other, that the default build has it; nil for
// a type the build has, or one the tree does not know.
func UnbuiltTypeError(what, requestType string) error {
	if RequestTypes[requestType] != nil {
		return nil
	}
	return unbuiltError(what, requestType, optInRequestTypes)
}

// unbuiltError is UnbuiltTypeError of a type of optIn, the opt-in types.
func unbuiltError(what, requestType string, optIn []string) error {
	if slices.Contains(optIn, requestType) {
		return fmt.Errorf("%s, which this build of the exporter does not include; it was built with: %s. %s is an opt-in type, which the default build and the published image leave out: build with OPT_IN_REQUEST_TYPES=%s (make build, or the Dockerfile's build argument), which adds the tag request_type_%s", what, supportedRequestTypes(), requestType, requestType, requestType)
	}
	if slices.Contains(KnownRequestTypes, requestType) {
		return fmt.Errorf("%s, which this build of the exporter does not include; it was built with: %s. Use a build that includes it: the default build includes every type, and a build with -tags select_request_types needs request_type_%s in its tags too", what, supportedRequestTypes(), requestType)
	}
	return nil
}

// ValidateRequest checks a collector's request block: the type is present and
// known, every key set belongs to that type, and the type's own rules hold.
// The keys are checked before the type validates, so a default the type fills
// in, such as method GET, is never mistaken for something the author wrote.
//
// The type is taken as written, in lower case and without blanks around it,
// the one spelling the schemas take; one written otherwise is refused,
// saying how the type it names is written.
//
// This is where the collector is named, once, before what is wrong with its
// request: the checks it calls, a type's Validate among them, say what is
// wrong alone, as the checks of a static target's request do for
// CheckTargetRequest.
func ValidateRequest(c *model.Collector) error {
	if err := validateRequest(c); err != nil {
		return fmt.Errorf("collector %q %w", c.Name, err)
	}
	return nil
}

func validateRequest(c *model.Collector) error {
	if c.Request.Type == "" {
		return fmt.Errorf("has no request.type; it is required, and the supported types are: %s (add `type: %s` to its request block)", supportedRequestTypes(), suggestedRequestType())
	}
	rt, ok := RequestTypes[c.Request.Type]
	if !ok {
		if err := unbuiltTypeError(c.Request.Type, optInRequestTypes); err != nil {
			return err
		}
	}
	if lower := strings.ToLower(strings.TrimSpace(c.Request.Type)); !ok && lower != c.Request.Type && (RequestTypes[lower] != nil || slices.Contains(KnownRequestTypes, lower)) {
		return fmt.Errorf("has unsupported request.type %q; a type is written in lower case and without blanks around it: %s", c.Request.Type, lower)
	}
	if !ok {
		return fmt.Errorf("has unsupported request.type %q; the supported types are: %s", c.Request.Type, supportedRequestTypes())
	}
	// The keys of other types' own are refused as the common part's keys
	// the type does not take are, the first in the file first; a key of
	// retry that does not apply to the type is refused where retry is.
	retryKeys := retryKeysSet(reflect.ValueOf(c.Request.Retry))
	for _, key := range model.InFileOrder(append(setKeys(reflect.ValueOf(c.Request), "type"), c.Request.Foreign...), c.Request.Order) {
		if !rt.Takes(key) {
			return fmt.Errorf("sets request.%s, which does not apply to request.type %q", key, rt.Name)
		}
		if key == "retry" && slices.Contains(c.Request.Order, key) {
			if err := checkRetryKeys(rt, retryKeys, c.Request.Order); err != nil {
				return err
			}
			retryKeys = nil
		}
	}
	// Own keys of another type, as a collector built in code may hold, are
	// refused as the keys of another type a request block sets are.
	if own := c.Request.Own; own != nil && (rt.Config == nil || reflect.TypeOf(own) != reflect.TypeOf(rt.Config)) {
		if set := setKeys(reflect.ValueOf(own)); len(set) > 0 {
			return fmt.Errorf("sets request.%s, which does not apply to request.type %q", set[0], rt.Name)
		}
		c.Request.Own = nil
	}
	// A collector built in code, rather than read, has no Own until here.
	if rt.Config != nil && c.Request.Own == nil {
		c.Request.Own = rt.Config
	}
	if err := checkRetryKeys(rt, retryKeys, c.Request.Order); err != nil {
		return err
	}
	if c.Limits.MaxResponseBytes < 0 {
		return errors.New("limits.max_response_bytes must not be negative")
	}
	if err := validateTargetPolicy(c); err != nil {
		return err
	}
	if err := CheckProxyResolve(c.Request.ProxyResolve); err != nil {
		return err
	}
	if err := validateAcceptStatus(c); err != nil {
		return err
	}
	if err := CheckRetry(c.Request.Retry); err != nil {
		return err
	}
	if err := validateRetryStatuses(c); err != nil {
		return err
	}
	if err := validateRateLimit(c); err != nil {
		return err
	}
	if err := rt.Validate(c); err != nil {
		return err
	}
	// An account's name of blanks alone names none, and "" is the key left
	// out, as the schema has it for every type. A type that requires the
	// account has said so already.
	if c.Request.Username != "" && strings.TrimSpace(c.Request.Username) == "" {
		return errors.New("request.username is written with blanks alone; name the account, or leave the key out")
	}
	// What the request holds of clock placeholders is found once, for its
	// trips (clockplaceholders.go).
	c.Clock = ClockUseOf(c)
	c.RetryBudget = &retryBudget{}
	return nil
}

// checkRetryKeys refuses a retry key, among those set (retryKeysSet, by
// their paths), that does not apply to the type. It names the first such key
// in file order, the request block's Order. codes, the gRPC status codes a
// grpc request retries, does not apply to the other types. statuses,
// non_idempotent and retry_after, about HTTP answers and methods, do not
// apply to grpc. None of the four applies to a type that retries only its
// connections.
func checkRetryKeys(rt *RequestType, set, order []string) error {
	for _, key := range model.InFileOrder(set, order) {
		if err := retryKeyRefusal(rt, strings.TrimPrefix(key, "retry.")); err != nil {
			return err
		}
	}
	return nil
}

// retryKeys are the keys of retry that apply to some types alone, in the
// order checkRetryKeys looks at them in where the file does not say.
var retryKeys = []string{"codes", "statuses", "non_idempotent", "retry_after"}

// retryKeysSet are the paths of the keys of retryKeys that a collector's or
// a static target's retry sets, in retryKeys' order.
func retryKeysSet(retry reflect.Value) []string {
	if retry.Kind() == reflect.Pointer {
		if retry.IsNil() {
			return nil
		}
		retry = retry.Elem()
	}
	set := setKeys(retry)
	var out []string
	for _, key := range retryKeys {
		if slices.Contains(set, key) {
			out = append(out, "retry."+key)
		}
	}
	return out
}

// retryKeyRefusal is why a key of retry does not apply to the type, nil
// when it does.
func retryKeyRefusal(rt *RequestType, key string) error {
	switch {
	case rt.retriesOnly() != "" && slices.Contains(retryKeys, key):
		return fmt.Errorf("sets request.retry.%s, which does not apply to request.type %q; a %s request retries only %s, by retry.attempts, backoff, max_backoff, attempt_timeout and budget", key, rt.Name, rt.Name, rt.retriesOnly())
	case key == "codes" && !rt.StatusCodes:
		return fmt.Errorf("sets request.retry.codes, which applies only to request.type grpc; a %s request is retried on a failed connection and on the HTTP statuses retry.statuses lists, 408, 425, 429 and 5xx when it is left out", rt.Name)
	case key == "statuses" && rt.StatusCodes:
		return fmt.Errorf("sets request.retry.statuses, which does not apply to request.type %q; retry.codes says which gRPC status codes are retried", rt.Name)
	case key == "non_idempotent" && rt.StatusCodes:
		return fmt.Errorf("sets request.retry.non_idempotent, which does not apply to request.type %q; retry.codes says which gRPC status codes are retried", rt.Name)
	case key == "retry_after" && rt.StatusCodes:
		return fmt.Errorf("sets request.retry.retry_after, which does not apply to request.type %q; a gRPC status carries no Retry-After header, and retry.backoff is the wait between its retries", rt.Name)
	}
	return nil
}

// retriesOnly is what the type's request.retry retries when it takes none
// of the keys about answers, "" for a type that retries answers by status
// or code.
func (rt *RequestType) retriesOnly() string {
	switch {
	case rt.RetryOn != "":
		return rt.RetryOn
	case rt.RetriesConnecting:
		return "a connection that could not be made, or was closed while it was made"
	}
	return ""
}

// RequestTypeOf returns the registered type of a validated collector.
func RequestTypeOf(c *model.Collector) *RequestType {
	return RequestTypes[c.Request.Type]
}

// overriddenBySomeType reports whether key is a /probe parameter some request
// type accepts. A parameter no type accepts is not an override at all and is
// ignored, as it always was, since a monitor may carry parameters of its own.
// But one that some type accepts and the collector's type does not is a
// mistake worth a 400.
//
// The types are searched directly instead of a list of every type's
// parameters, which used to be built afresh on every probe just for this
// question. So nothing is allocated, and a type a test registers, or takes
// out, is seen as soon as it is.
func overriddenBySomeType(key string) bool {
	for _, rt := range RequestTypes {
		if matchesOverride(rt.Overrides, key) {
			return true
		}
	}
	return false
}

// CheckOverrideParams rejects probe parameters that belong to a different
// request type than the collector's.
func CheckOverrideParams(c *model.Collector, values url.Values) error {
	rt := RequestTypeOf(c)
	if rt == nil {
		return fmt.Errorf("collector %q has no registered request type", c.Name)
	}
	var rejected []string
	for key := range values {
		if key == "target" || key == "collector" {
			continue
		}
		if !matchesOverride(rt.Overrides, key) && overriddenBySomeType(key) {
			rejected = append(rejected, key)
			continue
		}
		if rt.CheckOverride != nil && matchesOverride(rt.Overrides, key) {
			if err := rt.CheckOverride(c, key); err != nil {
				return fmt.Errorf("probe parameter %s: %w", key, err)
			}
		}
		if key == "path" && rt.URLPath {
			if err := checkURLPath(values.Get(key)); err != nil {
				return fmt.Errorf("probe parameter path %w", err)
			}
		}
		if key == "path" && rt.CheckPath != nil {
			if err := rt.CheckPath("probe parameter path", values.Get(key)); err != nil {
				return err
			}
		}
	}
	if len(rejected) == 0 {
		return nil
	}
	sort.Strings(rejected)
	return fmt.Errorf("probe parameters %s do not apply to collector %q, whose request.type is %q", strings.Join(rejected, ", "), c.Name, rt.Name)
}

// CheckTargetRequest rejects a static target request block that sets keys
// its collector's request type does not accept. It writes nothing into the
// target, which may be in force and read by a scrape (NormalizeTargetRequest).
func CheckTargetRequest(t *model.StaticTarget, c *model.Collector) error {
	rt := RequestTypeOf(c)
	if rt == nil {
		return fmt.Errorf("target %q uses collector %q, which has no registered request type", t.Name, c.Name)
	}
	keys := setKeys(reflect.ValueOf(&t.Request).Elem())
	if t.Request.PathSet && !slices.Contains(keys, "path") {
		keys = append(keys, "path")
	}
	if t.Request.BodySet && !slices.Contains(keys, "body") {
		keys = append(keys, "body")
	}
	// The first key in the file is refused first, and a key of retry
	// where retry is.
	order := t.Request.Order
	retryKeys := retryKeysSet(reflect.ValueOf(t.Request.Retry))
	for _, key := range model.InFileOrder(keys, order) {
		if !slices.Contains(rt.TargetFields, key) {
			return fmt.Errorf("target %q sets request.%s, which does not apply to collector %q, whose request.type is %q", t.Name, key, c.Name, rt.Name)
		}
		if rt.CheckOverride != nil {
			if err := rt.CheckOverride(c, key); err != nil {
				return fmt.Errorf("target %q sets request.%s: %w", t.Name, key, err)
			}
		}
		if key == "retry" && slices.Contains(order, key) {
			if err := checkRetryKeys(rt, retryKeys, order); err != nil {
				return fmt.Errorf("target %q %w", t.Name, err)
			}
			retryKeys = nil
		}
	}
	if err := checkRetryKeys(rt, retryKeys, order); err != nil {
		return fmt.Errorf("target %q %w", t.Name, err)
	}
	if err := checkAcceptStatus(t.Request.AcceptStatus); err != nil {
		return fmt.Errorf("target %q request.accept_status %w", t.Name, err)
	}
	if t.Request.IPFamily != nil {
		if family := *t.Request.IPFamily; family == "" || CheckIPFamily(family) != nil {
			return fmt.Errorf("target %q request.ip_family %q is not ip4, ip6, prefer_ip4 or prefer_ip6", t.Name, family)
		}
	}
	if err := checkTargetRetryStatuses(t, c); err != nil {
		return fmt.Errorf("target %q %w", t.Name, err)
	}
	if t.Request.RateLimit != nil {
		if err := checkRateLimit(t.Request.RateLimit); err != nil {
			return fmt.Errorf("target %q request.rate_limit%w", t.Name, err)
		}
	}
	if rt.URLPath && t.Request.PathSet {
		if err := checkURLPath(t.Request.Path); err != nil {
			return fmt.Errorf("target %q request.path %w", t.Name, err)
		}
	}
	if err := CheckHeaderNames(t.Request.Headers); err != nil {
		return fmt.Errorf("target %q request.headers %w", t.Name, err)
	}
	for _, name := range model.SortedKeys(t.Request.Headers) {
		if err := CheckHeaderValue(t.Request.Headers[name]); err != nil {
			return fmt.Errorf("target %q request.headers %s %w", t.Name, name, err)
		}
	}
	if err := checkInlineCredentials(t.Request.BearerToken, t.Request.BasicAuth); err != nil {
		return fmt.Errorf("target %q %w", t.Name, err)
	}
	if rt.CheckTargetRequest != nil {
		if err := rt.CheckTargetRequest(c, t); err != nil {
			return fmt.Errorf("target %q: %w", t.Name, err)
		}
	}
	return nil
}

// FetchCollector gets a scrape's bytes the way the collector's type does.
func FetchCollector(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded http.Header) (*HTTPResponse, error) {
	rt := RequestTypeOf(c)
	if rt == nil {
		return nil, fmt.Errorf("collector %q has no registered request type", c.Name)
	}
	if c.Request.KeepConnection && OwnConnection(ctx) {
		alone := *c
		alone.Request.KeepConnection = false
		c = &alone
	}
	c = withTargetConnections(c, overrides.Connections)
	// Every clock placeholder of the trip, and of the target's parameter
	// values, is filled from one reading of the clock (clockplaceholders.go).
	if c.Clock.Any || overrides.targetClock {
		clock := scrapeClockFrom(ctx)
		params := overrides.Params
		if overrides.targetClock {
			var err error
			if params, err = renderTargetParams(params, clock); err != nil {
				return nil, err
			}
			overrides.targetClock = false
		}
		overrides.Params = withScrapeClock(params, clock)
	}
	// The trip's retries share its deadline and the collector's retry
	// budget, and a type that retries only its connections retries them
	// where they are made (ConnectRetried).
	ctx = withTripRetries(ctx, rt, c, overrides)
	response, err := rt.Fetch(ctx, target, c, overrides, forwarded)
	// A panic of a goroutine the fetch started comes back as its error, and
	// is the trip's own from here (goroutinepanic.go).
	raiseGoroutinePanic(err)
	// However a type's fetch failed, the error goes to logs, probe answers and
	// debug reports without the credentials a URL in it carries. A URL as long
	// as a scraper or a redirect made it is shown by its start
	// (shortURLErrors). The error is the same failure to the log whichever
	// connection it happened on. A probe's caller is told it without the
	// addresses of the exporter's side of the network (transportwithheld.go).
	return response, withTransportWithheld(SameFetchFailure(shortURLErrors(redact.URLErrors(err))))
}

// ErrMissingTarget is CheckTarget's answer to a target left out by a type
// that needs one; each caller words it for its own audience.
var ErrMissingTarget = errors.New("target is required")

// CheckTarget validates a probe's or a static target's target for the
// collector's type.
func CheckTarget(c *model.Collector, target string, static bool) error {
	rt := RequestTypeOf(c)
	if rt == nil {
		return fmt.Errorf("collector %q has no registered request type", c.Name)
	}
	if strings.TrimSpace(target) == "" && !rt.OptionalTarget {
		return ErrMissingTarget
	}
	return rt.CheckTarget(c, target, static)
}

// RequestLabelFor is the url label of a request, by the collector's type.
func RequestLabelFor(target string, c *model.Collector, overrides RequestOverrides) (string, error) {
	if rt := RequestTypeOf(c); rt != nil {
		return rt.Label(target, c, overrides)
	}
	return requestLabel(target, c, overrides)
}

// RequestMethodFor is the http_method label of a request, by the collector's
// type.
func RequestMethodFor(c *model.Collector, overrides RequestOverrides) string {
	if rt := RequestTypeOf(c); rt != nil {
		return rt.Method(c, overrides)
	}
	return requestMethod(c, overrides)
}

// DisplayTarget renders a target for logs and labels, by the collector's type.
func DisplayTarget(c *model.Collector, target string) string {
	if rt := RequestTypeOf(c); rt != nil {
		return rt.Display(target)
	}
	return safeTarget(target)
}

// FetchStage names the stage a failed fetch is reported under.
func FetchStage(c *model.Collector) string {
	if rt := RequestTypeOf(c); rt != nil && rt.Stage != "" {
		return rt.Stage
	}
	return "http"
}

// TargetPrompt is how a form asks for the target of a collector: Label and
// Hint as its type says them (RequestType.TargetHint), or None
// for a type that takes no target.
type TargetPrompt struct {
	Label, Hint string
	None        bool
}

// TargetPromptOf is how a form asks for the target of c; nothing for a
// type this build lacks.
func TargetPromptOf(c *model.Collector) TargetPrompt {
	rt := RequestTypeOf(c)
	switch {
	case rt == nil:
		return TargetPrompt{}
	case rt.NoTarget:
		return TargetPrompt{None: true}
	}
	label, hint := rt.TargetHint(c)
	return TargetPrompt{Label: label, Hint: hint}
}

// AnswerHintOf says what a response of c pasted on the Collectors page is
// (RequestType.AnswerHint); "" for a type this build lacks.
func AnswerHintOf(c *model.Collector) string {
	if rt := RequestTypeOf(c); rt != nil {
		return rt.AnswerHint
	}
	return ""
}

// AnswersHTTP reports whether the answers of c are HTTP responses with their
// own status and headers. That holds for a type whose stage is http's
// (FetchStage): http and graphite. Another type's answer, such as a file,
// rows or a document the exporter makes, has neither.
func AnswersHTTP(c *model.Collector) bool {
	rt := RequestTypeOf(c)
	return rt != nil && rt.Stage == ""
}

// setKeys returns the yaml keys of a struct's fields that hold a non-zero
// value, skipping the keys named in skip and fields that are not read from
// YAML at all.
func setKeys(v reflect.Value, skip ...string) []string {
	var keys []string
	for _, field := range yamlKeysOf(v.Type()) {
		if slices.Contains(skip, field.key) {
			continue
		}
		if !v.Field(field.index).IsZero() {
			keys = append(keys, field.key)
		}
	}
	return keys
}

// Which field of a struct has which yaml key depends only on the struct's
// type. Reading it from the fields' tags cost more than half of checking a
// static target file against the configuration, which asks for every target
// (CheckTargetRequest). So a type's keys are read once, the first time the
// type is asked about, and kept for the type. What is set is still looked at
// in each value.

// yamlField is a struct field read from YAML: its index and its yaml key.
type yamlField struct {
	index int
	key   string
}

// yamlKeysByType holds the yamlFields of each struct type setKeys was asked
// about, by its reflect.Type: in field order, without the fields that have
// no yaml key or the key "-".
var yamlKeysByType sync.Map

// yamlKeysReadHook, set by tests, is called whenever the yaml keys of a
// struct type are read from its tags (yamlKeysOf), so a test can see that
// it is once for a type, not once for each value.
var yamlKeysReadHook = hook.New(func() {})

// yamlKeysOf is the fields of the struct type t that are read from YAML,
// with their keys.
func yamlKeysOf(t reflect.Type) []yamlField {
	if known, ok := yamlKeysByType.Load(t); ok {
		return known.([]yamlField)
	}
	yamlKeysReadHook.Get()()
	var fields []yamlField
	for i := 0; i < t.NumField(); i++ {
		key, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if key == "" || key == "-" {
			continue
		}
		fields = append(fields, yamlField{index: i, key: key})
	}
	known, _ := yamlKeysByType.LoadOrStore(t, fields)
	return known.([]yamlField)
}

func matchesOverride(overrides []string, key string) bool {
	for _, name := range overrides {
		if strings.HasSuffix(name, "_") {
			if strings.HasPrefix(key, name) {
				return true
			}
			continue
		}
		if key == name {
			return true
		}
	}
	return false
}
