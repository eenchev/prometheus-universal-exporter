package gnmi

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// The gnmi request type reads the state of a network device with the Get
// RPC of gNMI, the gRPC Network Management Interface of OpenConfig, as
// routers and switches of Arista, Cisco, Juniper, Nokia and SONiC serve it:
// one GetRequest of the paths a collector names, and the notifications the
// device answers, flattened into a JSON document of leaves (answer.go) for
// the transforms.
//
//	request:
//	  type: gnmi
//	  paths: [/interfaces/interface/state/counters]
//	  encoding: json_ietf      # json, bytes, proto, ascii or json_ietf, the default
//	  data_type: state         # all, the default, config, state or operational
//	  username: monitor
//	  password_file: /etc/exporter/gnmi-password
//
// The probe's target is the device, host, host:port, grpc://host:port or
// grpcs://host:port, port 9339, gNMI's, when it is left out. It is plaintext
// unless grpcs:// or a tls block asks for TLS.
//
// A scrape makes a connection of its own through the target policy
// (fetch.NetDial), within its deadline and under retry's connection
// attempts, and the call on it, or, with request.keep_connection, makes the
// call on the connection of an earlier scrape. The username and the password go as the gRPC metadata
// username and password, as gNMI servers read them. The messages are
// encoded and decoded by hand (wire.go), so the type needs no generated
// code and no dependency beyond grpc-go and protowire, which the grpc type
// uses too.

// Defaults and bounds.
const (
	gnmiTimeout     = 10 * time.Second
	gnmiPort        = 9339
	maxPaths        = 100
	defaultEncoding = "json_ietf"
	defaultDataType = "all"
	getMethod       = "/gnmi.gNMI/Get"
)

// gnmiPorts are the schemes of a target and the port each defaults to.
var gnmiPorts = map[string]int{"": gnmiPort, "grpc": gnmiPort, "grpcs": gnmiPort}

// GNMIConfig is a gnmi collector's own request keys: the paths asked, a
// prefix they are under and its target (gnmi_target, the Path's target
// field, which names a device behind the one asked), the encoding the
// values are asked in and the kind of data asked.
type GNMIConfig struct {
	Paths      []string `yaml:"paths"`
	Prefix     string   `yaml:"prefix"`
	GNMITarget string   `yaml:"gnmi_target"`
	Encoding   string   `yaml:"encoding"`
	DataType   string   `yaml:"data_type"`
}

// gnmiRequest is a gnmi collector's own request keys.
func gnmiRequest(c *model.Collector) GNMIConfig {
	own, _ := c.Request.Own.(GNMIConfig)
	return own
}

func init() {
	fetch.RegisterRequestType(gnmiConns.Register(&fetch.RequestType{
		Name: fetch.RequestTypeGNMI,
		Counters: []fetch.TypeCounter{
			{Suffix: "gets_total", Label: "code", Values: model.GRPCCodeNames, Help: "Get calls this collector made, by the gRPC status code they ended with, such as OK or UNAUTHENTICATED."},
			{Suffix: "updates_total", Help: "Leaves the answers to them held, once flattened."},
		},
		Fields:            []string{"username", "password_file", "allow_plaintext", "tls", "retry", "max_response_bytes", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            GNMIConfig{},
		KeyRules:          gnmiKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "connections"},
		Requester:         gnmiRequester{},
		JSONAnswer:        true,
		Stage:             "gnmi",
		TargetHint: func(*model.Collector) (string, string) {
			return "Device", "host, host:9339, grpc://host:9339 or grpcs://host:9339"
		},
		AnswerHint:   "Paste the JSON document the exporter makes of the device's notifications, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
		SchemaRule: func() map[string]any {
			return map[string]any{"required": []any{"paths"}}
		},
		CheckFiles: func(c *model.Collector, t *model.StaticTarget) []string {
			if t != nil {
				return nil
			}
			return fetch.BrokerFileWarnings(c, c.Request.TLS != (model.TLSConfig{}))
		},
		Families: []string{"http_exporter_gnmi_connections", "http_exporter_gnmi_connects_total", "http_exporter_gnmi_limit_waits_total", "http_exporter_gnmi_limit_failures_total"},
	}))
}

// gnmiRequester is the gnmi request type's Requester.
type gnmiRequester struct{}

// Validate checks a gnmi collector's request and fills in its defaults.
func (gnmiRequester) Validate(c *model.Collector) error {
	// encoding and data_type are taken as written, in lower case, the one
	// spelling the schemas take.
	r := gnmiRequest(c)
	if r.Encoding == "" {
		r.Encoding = defaultEncoding
	}
	if r.DataType == "" {
		r.DataType = defaultDataType
	}
	switch {
	case len(r.Paths) == 0 && !c.RequestNotMade:
		return fmt.Errorf("collector %q has no request.paths; a gnmi collector asks for at least one path, such as /interfaces/interface/state/counters", c.Name)
	case len(r.Paths) > maxPaths:
		return fmt.Errorf("collector %q request.paths has %d paths, more than %d", c.Name, len(r.Paths), maxPaths)
	case encodings[r.Encoding] == 0 && r.Encoding != "json":
		return fmt.Errorf("collector %q request.encoding is %q; want json_ietf, json, proto, ascii or bytes, in lower case", c.Name, r.Encoding)
	case dataTypes[r.DataType] == 0 && r.DataType != "all":
		return fmt.Errorf("collector %q request.data_type is %q; want all, config, state or operational, in lower case", c.Name, r.DataType)
	case fetch.HasPathParams(r.GNMITarget) || strings.ContainsFunc(r.GNMITarget, func(c rune) bool { return c < 0x20 || c == 0x7f }):
		return fmt.Errorf("collector %q request.gnmi_target has a placeholder or a control character; write the name as the device knows it", c.Name)
	}
	for i, text := range r.Paths {
		if _, err := parsePath(text); err != nil {
			return fmt.Errorf("collector %q request.paths[%d] %q %w", c.Name, i, text, err)
		}
	}
	if r.Prefix != "" {
		if _, err := parsePath(r.Prefix); err != nil {
			return fmt.Errorf("collector %q request.prefix %q %w", c.Name, r.Prefix, err)
		}
	}
	c.Request.Own = r
	if err := fetch.CheckKeepConnection(c); err != nil {
		return err
	}
	return fetch.CheckBrokerAccount(c)
}

// gnmiKeyRules is what the configuration schema says of a gnmi collector's
// own keys.
func gnmiKeyRules() map[string]map[string]any {
	encodingNames := []string{"json_ietf", "json", "proto", "ascii", "bytes"}
	return map[string]map[string]any{
		"paths":       {"minItems": 1, "maxItems": maxPaths, "items": map[string]any{"type": "string", "pattern": "^([A-Za-z0-9_.-]+:)?/"}, "description": "gnmi, required: the paths asked for, after the gNMI path conventions, such as /interfaces/interface[name=eth0]/state/counters; an origin before the first /, as openconfig:/interfaces. See docs/GNMI.md#paths."},
		"prefix":      {"pattern": fetch.SchemaOptionalPattern("^([A-Za-z0-9_.-]+:)?/"), "description": "gnmi: a path every path of paths is under, sent as the GetRequest's prefix."},
		"gnmi_target": {"description": "gnmi: the target field of the prefix: the name of a device behind the one asked, as a gNMI gateway reads it."},
		"encoding":    {"enum": fetch.SchemaOptionalEnum(encodingNames), "description": "gnmi: the encoding the values are asked in: json_ietf, the default, json, proto, ascii or bytes. json and json_ietf values are flattened into leaves; proto and bytes values are passed on in base64. See docs/GNMI.md#encodings."},
		"data_type":   {"enum": fetch.SchemaOptionalEnum([]string{"all", "config", "state", "operational"}), "description": "gnmi: the data asked for: all, the default, config, state or operational."},
	}
}

// gnmiAddress is a target as it is dialled: its address, and whether the
// target asked for TLS with grpcs:// or for plaintext with grpc://.
type gnmiAddress struct {
	fetch.NetAddress
	secure bool
}

// parseTarget reads a target of c.
func parseTarget(c *model.Collector, raw string) (gnmiAddress, error) {
	a, err := fetch.ParseNetTarget("gnmi", raw, gnmiPorts, false)
	if err != nil {
		return gnmiAddress{}, err
	}
	configured := c.Request.TLS != model.TLSConfig{}
	if a.Scheme == "grpc" && configured {
		return gnmiAddress{}, errors.New("target asks for plaintext with grpc://, but the collector sets request.tls; use grpcs:// or a bare host:port")
	}
	return gnmiAddress{NetAddress: a, secure: a.Scheme == "grpcs" || configured}, nil
}

// label is the url label of a request: grpc://host:port/gnmi.gNMI/Get, or
// grpcs:// over TLS.
func (a gnmiAddress) label() string {
	scheme := "grpc://"
	if a.secure {
		scheme = "grpcs://"
	}
	return scheme + a.HostPort + getMethod
}

// CheckTarget checks a gnmi collector's target.
func (gnmiRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, err := parseTarget(c, target)
	return err
}

// Label is the url label of a gnmi request.
func (gnmiRequester) Label(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	a, err := parseTarget(c, target)
	if err != nil {
		return "", err
	}
	return a.label(), nil
}

// Method is the http_method label of a gnmi request.
func (gnmiRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "GET" }

// Display renders a gnmi target for logs and labels; it holds no
// credential.
func (gnmiRequester) Display(target string) string {
	return fetch.NetDisplay("gnmi", target, gnmiPorts, false)
}

// madeCredentials are those of a connection whose TLS handshake, when it
// has one, the scrape made before handing it to grpc-go: no handshake is
// made again, and a connection over TLS says so, so that its requests say
// the scheme https, as a server that checks the scheme wants.
type madeCredentials struct{ secure bool }

func (m madeCredentials) ClientHandshake(_ context.Context, _ string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	if !m.secure {
		return conn, insecureInfo{credentials.CommonAuthInfo{SecurityLevel: credentials.NoSecurity}}, nil
	}
	info := credentials.TLSInfo{CommonAuthInfo: credentials.CommonAuthInfo{SecurityLevel: credentials.PrivacyAndIntegrity}}
	if c, ok := conn.(*tls.Conn); ok {
		info.State = c.ConnectionState()
	}
	return conn, info, nil
}

func (madeCredentials) ServerHandshake(net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return nil, nil, errors.New("the gnmi type serves nothing")
}

func (m madeCredentials) Info() credentials.ProtocolInfo {
	if m.secure {
		return credentials.ProtocolInfo{SecurityProtocol: "tls"}
	}
	return credentials.ProtocolInfo{SecurityProtocol: "insecure"}
}

func (m madeCredentials) Clone() credentials.TransportCredentials { return m }

// OverrideServerName is part of the interface; the name was the scrape's.
func (madeCredentials) OverrideServerName(string) error { return nil }

// insecureInfo is the AuthInfo of a plaintext connection.
type insecureInfo struct{ credentials.CommonAuthInfo }

func (insecureInfo) AuthType() string { return "insecure" }

// rawCodec passes a message's bytes as they are: the type encodes and
// decodes them itself (wire.go).
type rawCodec struct{}

func (rawCodec) Name() string { return "proto" }

func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	b, ok := v.(*[]byte)
	if !ok {
		return nil, fmt.Errorf("the gnmi codec writes bytes, not %T", v)
	}
	return mem.BufferSlice{mem.SliceBuffer(*b)}, nil
}

func (rawCodec) Unmarshal(data mem.BufferSlice, v any) error {
	b, ok := v.(*[]byte)
	if !ok {
		return fmt.Errorf("the gnmi codec reads bytes, not %T", v)
	}
	*b = data.Materialize()
	return nil
}

// Fetch performs one Get of a gnmi collector.
func (gnmiRequester) Fetch(ctx context.Context, raw string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := parseTarget(c, raw)
	if err != nil {
		return nil, err
	}
	r := gnmiRequest(c)
	request, err := requestOf(r)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, gnmiTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "gnmi", address.HostPort); err != nil {
		return nil, err
	}
	// The password is sent as it is, in the call's metadata: never over a
	// connection that is not TLS unless asked, as imap's and pop3's.
	if c.Request.Username != "" && !address.secure && !c.Request.AllowPlaintext {
		return nil, fmt.Errorf("the target %s is plaintext, and the account's password is not sent over a connection that is not TLS; use grpcs:// or a tls block, or request.allow_plaintext for a device that has no TLS", address.HostPort)
	}
	password, err := fetch.NetPassword(c)
	if err != nil {
		return nil, err
	}
	shown := http.Header{"Gnmi-Paths": {strings.Join(r.Paths, ", ")}, "Gnmi-Encoding": {r.Encoding}}
	if c.Request.Username != "" {
		shown.Set("Username", c.Request.Username)
	}
	var md metadata.MD
	var doc *document
	var body []byte
	err = gnmiConns.UseTraced(ctx, gnmiConns.Key(c, address.NetAddress), fetch.KeptLogin(c, password), func() fetch.TracedAt {
		md = metadata.MD{}
		if c.Request.Username != "" {
			md.Set("username", c.Request.Username)
			md.Set("password", password)
		}
		span := propagate(ctx, md)
		at := fetch.TraceRequestAt(ctx, "GET", address.label(), shown, "", false)
		fetch.TraceSpanID(ctx, span)
		at.Facts(fetch.RPCFacts("grpc", "gnmi.gNMI", "Get")...)
		return at
	}, func(ctx context.Context) (*grpc.ClientConn, *fetch.Kept, error) {
		return connect(ctx, c, address)
	}, func(client *grpc.ClientConn, _ bool) (string, error) {
		notifications, err := get(ctx, client, c, address, md, request)
		if err != nil {
			return "", err
		}
		if doc, err = answerDocument(notifications); err != nil {
			return "", fetch.Refused(&fetch.CallAnswerError{Err: err})
		}
		if body, err = json.Marshal(doc); err != nil {
			return "", fetch.Refused(err)
		}
		if limit := fetch.ResponseLimit(c); int64(len(body)) > limit {
			err := model.MarkError(model.Errorf("the answer is %d bytes as JSON, over the response limit of %d; ask for narrower paths, or raise request.max_response_bytes or limits.max_response_bytes", model.Size(len(body)), limit), model.ErrLimitExceeded)
			return "", fetch.Refused(&fetch.CallAnswerError{Err: err})
		}
		return fmt.Sprintf("grpc OK, %d notifications, %d updates", doc.Notifications, len(doc.Updates)), nil
	})
	if err != nil {
		return nil, err
	}
	fetch.CountType(ctx, "updates_total", "", uint64(len(doc.Updates)))
	fetch.TraceFacts(ctx, fetch.IntFact("rpc.grpc.status_code", int(codes.OK)), fetch.IntFact("gnmi.notifications", doc.Notifications), fetch.IntFact("gnmi.updates", len(doc.Updates)))
	return fetch.JSONBody(body, raw, c, start), nil
}

// requestOf is the GetRequest of a collector's keys, checked by Validate.
func requestOf(r GNMIConfig) ([]byte, error) {
	var paths []gnmiPath
	for _, text := range r.Paths {
		p, err := parsePath(text)
		if err != nil {
			return nil, fmt.Errorf("request.paths %q %w", text, err)
		}
		paths = append(paths, p)
	}
	var prefix *gnmiPath
	if r.Prefix != "" {
		p, err := parsePath(r.Prefix)
		if err != nil {
			return nil, fmt.Errorf("request.prefix %q %w", r.Prefix, err)
		}
		prefix = &p
	}
	return getRequest(prefix, r.GNMITarget, paths, dataTypes[r.DataType], encodings[r.Encoding]), nil
}

// gnmiConns are the connections kept between scrapes.
var gnmiConns = fetch.NewKeptConns[*grpc.ClientConn](fetch.RequestTypeGNMI, nil)

// connect makes a connection to the device.
func connect(ctx context.Context, c *model.Collector, address gnmiAddress) (*grpc.ClientConn, *fetch.Kept, error) {
	var cfg *tls.Config
	if address.secure {
		var err error
		if cfg, err = fetch.BrokerTLSConfig(c); err != nil {
			return nil, nil, err
		}
		// gRPC is HTTP/2, which a server's TLS must agree on by ALPN.
		cfg.NextProtos = []string{"h2"}
	}
	conn, err := fetch.NetDial(ctx, address.NetAddress, cfg)
	if err != nil {
		return nil, nil, err
	}
	// grpc-go is handed the connection made, once: it makes none of its
	// own, so the target policy, the trace and the deadline hold for the
	// one it uses. The handshake is the connection's, done above; grpc-go
	// speaks HTTP/2 over it as over plaintext.
	var handed atomic.Bool
	dial := func(context.Context, string) (net.Conn, error) {
		if handed.Swap(true) {
			return nil, errors.New("the connection was closed")
		}
		return conn.Conn, nil
	}
	client, err := grpc.NewClient("passthrough:///"+address.HostPort,
		grpc.WithContextDialer(dial),
		grpc.WithTransportCredentials(madeCredentials{secure: address.secure}),
		// The connection is idle for as long as request.idle_timeout says.
		grpc.WithIdleTimeout(0),
	)
	if err != nil {
		conn.End()
		return nil, nil, err
	}
	end := func() {
		_ = client.Close()
		conn.End()
	}
	if c.Request.KeepConnection {
		// grpc-go reads the connection all the while, so it has no
		// deadline of this scrape's; each call has its own.
		if !conn.Stop() || conn.SetDeadline(time.Time{}) != nil {
			end()
			return nil, nil, fetch.NetFailure(ctx, context.Cause(ctx))
		}
		fetch.BoundUnacked(conn.Conn)
	}
	return client, &fetch.Kept{Watch: func(ctx context.Context) error { return watch(ctx, client) }, End: end}, nil
}

// watch returns an error once the device closed client's connection or said
// it would, and nil when ctx ends first. grpc-go gives a new connection to the
// calls just before it says the client is ready, so a scrape can be over while
// the client still says it is connecting. A connection that closed is idle or
// failed instead, since nothing connects it again.
func watch(ctx context.Context, client watchedConn) error {
	state := client.GetState()
	for state == connectivity.Connecting {
		if !client.WaitForStateChange(ctx, state) {
			return nil
		}
		state = client.GetState()
	}
	if state != connectivity.Ready || client.WaitForStateChange(ctx, connectivity.Ready) {
		return errors.New("the device closed the connection")
	}
	return nil
}

// watchedConn is what watch needs of a *grpc.ClientConn.
type watchedConn interface {
	GetState() connectivity.State
	WaitForStateChange(ctx context.Context, from connectivity.State) bool
}

// get makes the scrape's call on client, and reads the answer.
func get(ctx context.Context, client *grpc.ClientConn, c *model.Collector, address gnmiAddress, md metadata.MD, request []byte) ([]notification, error) {
	limit := fetch.ResponseLimit(c)
	var answer []byte
	err := client.Invoke(metadata.NewOutgoingContext(ctx, md), getMethod, &request, &answer,
		grpc.ForceCodecV2(rawCodec{}), grpc.MaxCallRecvMsgSize(int(min(limit, int64(1<<31-1)))), grpc.WaitForReady(false))
	code := status.Code(err)
	fetch.CountType(ctx, "gets_total", codeName(code), 1)
	switch {
	case err == nil:
	case ctx.Err() != nil || code == codes.DeadlineExceeded || code == codes.Canceled || code == codes.Unavailable || code == codes.Internal || code == codes.Unknown:
		return nil, callError(ctx, err, limit, address.secure)
	default:
		return nil, fetch.Refused(callError(ctx, err, limit, address.secure))
	}
	notifications, err := getResponse(answer)
	if err != nil {
		return nil, fetch.Refused(&fetch.CallAnswerError{Err: err})
	}
	return notifications, nil
}

// codeName is a status code's name, as a configuration writes one.
func codeName(code codes.Code) string {
	if int(code) < len(model.GRPCCodeNames) {
		return model.GRPCCodeNames[code]
	}
	return code.String()
}

// callError says why a Get failed, and what to do about it. secure says
// the connection was TLS.
func callError(ctx context.Context, err error, limit int64, secure bool) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fetch.NetFailure(ctx, ctxErr)
	}
	st := status.Convert(err)
	said := fetch.NetShown(st.Message())
	name := codeName(st.Code())
	switch st.Code() {
	case codes.Unimplemented:
		return fmt.Errorf("the device answered %s: %s; it serves no gNMI Get, or not in the encoding asked: request.encoding names another, json_ietf, json, proto, ascii or bytes", name, said)
	case codes.Unauthenticated, codes.PermissionDenied:
		return model.MarkError(fmt.Errorf("the device answered %s: %s; check request.username and password_file, and the account's rights on the device", name, said), fetch.ErrCredentialRefused)
	case codes.NotFound, codes.InvalidArgument:
		return fmt.Errorf("the device answered %s: %s; check request.paths and prefix against the models the device serves", name, said)
	case codes.Unavailable:
		// A device that speaks TLS closes a plaintext connection before
		// it sends HTTP/2's preface.
		if !secure && strings.Contains(said, "server preface") {
			return fmt.Errorf("the device closed the connection before speaking gRPC (%s); it may want TLS: use grpcs:// or a tls block", said)
		}
	case codes.ResourceExhausted:
		if strings.Contains(said, "larger than max") {
			return &fetch.CallAnswerError{Err: model.MarkError(model.Errorf("the answer is over the response limit of %d; ask for narrower paths, or raise request.max_response_bytes or limits.max_response_bytes", model.Size(limit)), model.ErrLimitExceeded)}
		}
	}
	return fmt.Errorf("the device answered %s: %s", name, said)
}

// propagate sets the trip's traceparent in md, as the grpc type does, and
// returns the span id the call goes under.
func propagate(ctx context.Context, md metadata.MD) [8]byte {
	p := fetch.TracePropagationFrom(ctx)
	if p == nil {
		return [8]byte{}
	}
	parent, state, span, ok := p.Values()
	if !ok {
		return span
	}
	md.Set("traceparent", parent)
	if state != "" {
		md.Set("tracestate", state)
	}
	return span
}
