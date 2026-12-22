package opcua

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The opcua request type reads the values of nodes of an OPC UA server, a
// PLC's, a machine's or a SCADA system's, with the Read service.
//
//	request:
//	  type: opcua
//	  security_policy: Basic256Sha256    # None, the default, or Basic256Sha256
//	  security_mode: SignAndEncrypt      # Sign or SignAndEncrypt with Basic256Sha256
//	  tls:                               # the exporter's application certificate,
//	    cert_file: /etc/exporter/opcua.crt   # and the CA, or the server's own
//	    key_file: /etc/exporter/opcua.key    # certificate, that it trusts
//	    ca_file: /etc/exporter/opcua-server.crt
//	  username: monitor                  # an anonymous login without
//	  password_file: /etc/exporter/opcua-password
//	  nodes:
//	    - name: spindle_speed
//	      node_id: ns=2;s=Machine1/Spindle/Speed
//
// The target is the server's endpoint: host, host:port or
// opc.tcp://host:port/path, port 4840. A scrape sends a Hello, opens a
// secure channel, creates and activates a session, reads every node's
// Value in one Read, and closes the session and the channel. With
// Basic256Sha256 it first asks the endpoints on a channel of policy None,
// as a client must to learn the server's certificate, which it trusts only
// as request.tls says. The answer handed to the transforms is one JSON
// document of each node's value under its name: a number, true or false,
// text, or a list for an array. A node whose status is bad, or whose value
// is a structure, is null, and errors says why; the scrape fails when every
// node is.
//
// A password is sent only encrypted: for the server's certificate as its
// token policy asks, or on a channel that encrypts. The type needs nothing
// outside the standard library.

// OPCUAConfig is an opcua collector's own request keys.
type OPCUAConfig struct {
	SecurityPolicy string      `yaml:"security_policy,omitempty"`
	SecurityMode   string      `yaml:"security_mode,omitempty"`
	Nodes          []OPCUANode `yaml:"nodes"`
}

// OPCUANode is a node an opcua collector reads.
type OPCUANode struct {
	Name   string `yaml:"name"`
	NodeID string `yaml:"node_id"`
}

func opcuaRequest(c *model.Collector) OPCUAConfig {
	own, _ := c.Request.Own.(OPCUAConfig)
	return own
}

const (
	opcuaTimeout  = 10 * time.Second
	opcuaMaxNodes = 1000
	// opcuaApplicationURI is the client's application URI when its
	// certificate names none.
	opcuaApplicationURI = "urn:prometheus-universal-exporter"
)

// opcuaPolicies are the values of security_policy, and opcuaModes those of
// security_mode.
var (
	opcuaPolicies = []string{"None", "Basic256Sha256"}
	opcuaModes    = []string{"None", "Sign", "SignAndEncrypt"}
	opcuaPorts    = map[string]int{"": 4840, "opc.tcp": 4840}
)

func init() {
	fetch.RegisterRequestType(opcuaConns.Register(&fetch.RequestType{
		Name: fetch.RequestTypeOPCUA,
		Counters: []fetch.TypeCounter{
			{Suffix: "requests_total", Help: "Requests this collector sent to its servers: each Hello, channel, session and Read, and GetEndpoints before a secured channel."},
			{Suffix: "bad_values_total", Help: "Nodes whose value a server answered with a bad status, such as BadNodeIdUnknown."},
		},
		Fields:            []string{"retry", "tls", "username", "password_file", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            OPCUAConfig{},
		KeyRules:          opcuaKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "connections"},
		Requester:         opcuaRequester{},
		JSONAnswer:        true,
		Stage:             "opcua",
		TargetHint: func(*model.Collector) (string, string) {
			return "Endpoint", "host, host:4840 or opc.tcp://host:4840/path"
		},
		AnswerHint:   "Paste the JSON document the exporter makes of the values read, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
		SchemaRule: func() map[string]any {
			return map[string]any{"required": []any{"nodes"}}
		},
		CheckFiles: func(c *model.Collector, t *model.StaticTarget) []string {
			if t != nil || c.Request.PasswordFile == "" {
				return nil
			}
			if _, err := fetch.ReadCredentialFile(c.Request.PasswordFile); err != nil {
				return []string{fmt.Sprintf("collector %q: reading request.password_file: %v; a scrape would fail on it now (the file is read at each scrape, so one put in place later is used then)", c.Name, err)}
			}
			return nil
		},
		Families: []string{"http_exporter_opcua_connections", "http_exporter_opcua_connects_total", "http_exporter_opcua_limit_waits_total", "http_exporter_opcua_limit_failures_total"},
	}))
}

// opcuaRequester is the opcua request type's Requester.
type opcuaRequester struct{}

// Validate checks an opcua collector's request and fills in its defaults.
func (opcuaRequester) Validate(x *model.Collector) error {
	own := opcuaRequest(x)
	if err := fetch.CheckNetAccount(x); err != nil {
		return err
	}
	if own.SecurityPolicy == "" {
		own.SecurityPolicy = "None"
	}
	if !slices.Contains(opcuaPolicies, own.SecurityPolicy) {
		return fmt.Errorf("collector %q request.security_policy %q is not None or Basic256Sha256", x.Name, own.SecurityPolicy)
	}
	secured := own.SecurityPolicy != "None"
	switch {
	case own.SecurityMode == "" && secured:
		own.SecurityMode = "SignAndEncrypt"
	case own.SecurityMode == "":
		own.SecurityMode = "None"
	}
	tlsBlock := x.Request.TLS
	switch {
	case !slices.Contains(opcuaModes, own.SecurityMode):
		return fmt.Errorf("collector %q request.security_mode %q is not None, Sign or SignAndEncrypt", x.Name, own.SecurityMode)
	case secured && own.SecurityMode == "None":
		return fmt.Errorf("collector %q request.security_mode is None with security_policy %s, which signs: write Sign or SignAndEncrypt", x.Name, own.SecurityPolicy)
	case !secured && own.SecurityMode != "None":
		return fmt.Errorf("collector %q request.security_mode %s needs security_policy Basic256Sha256", x.Name, own.SecurityMode)
	case secured && tlsBlock.CertFile == "" && !x.RequestNotMade:
		return fmt.Errorf("collector %q has security_policy %s and no request.tls.cert_file and key_file: a secured channel is signed with the exporter's application certificate, which the server must trust", x.Name, own.SecurityPolicy)
	case !secured && tlsBlock.CertFile != "":
		return fmt.Errorf("collector %q sets request.tls.cert_file with security_policy None, which uses no certificate of the exporter's; set security_policy: Basic256Sha256, or take it out", x.Name)
	case tlsBlock.ServerName != "":
		return fmt.Errorf("collector %q sets request.tls.server_name, which an OPC UA server's certificate is not checked against; take it out", x.Name)
	case (x.Request.Username == "") != (x.Request.PasswordFile == ""):
		return fmt.Errorf("collector %q sets only one of request.username and password_file; a user name login needs both, and an anonymous one neither", x.Name)
	}
	if len(own.Nodes) == 0 && !x.RequestNotMade {
		return fmt.Errorf("collector %q request.nodes is required for request.type opcua: the nodes the scrape reads", x.Name)
	}
	if len(own.Nodes) > opcuaMaxNodes {
		return fmt.Errorf("collector %q request.nodes has %d nodes, more than %d", x.Name, len(own.Nodes), opcuaMaxNodes)
	}
	names := map[string]bool{}
	for i, n := range own.Nodes {
		where := fmt.Sprintf("collector %q request.nodes[%d]", x.Name, i)
		if err := model.CheckDocumentName(where, n.Name, "node", names); err != nil {
			return err
		}
		if _, err := opcuawire.ParseNodeID(n.NodeID); err != nil {
			return fmt.Errorf("%s.node_id: %w", where, err)
		}
	}
	x.Request.Own = own
	return fetch.CheckKeepConnection(x)
}

// parseTarget reads a target and the endpoint URL it is.
func parseTarget(raw string) (fetch.NetAddress, string, error) {
	a, err := fetch.ParseNetTarget("opcua", raw, opcuaPorts, true)
	if err != nil {
		return a, "", err
	}
	if strings.ContainsAny(a.Rest, "?#") {
		return a, "", fmt.Errorf("target %q has a query; an opcua target is opc.tcp://host:port and the endpoint's path", raw)
	}
	return a, "opc.tcp://" + a.HostPort + strings.TrimSuffix(a.Rest, "/"), nil
}

// CheckTarget checks an opcua collector's target.
func (opcuaRequester) CheckTarget(_ *model.Collector, target string, _ bool) error {
	_, _, err := parseTarget(target)
	return err
}

// Label is the url label of an opcua request: the endpoint URL.
func (opcuaRequester) Label(target string, _ *model.Collector, _ fetch.RequestOverrides) (string, error) {
	_, url, err := parseTarget(target)
	return url, err
}

// Method is the http_method label of an opcua request.
func (opcuaRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "READ" }

// Display renders an opcua target for logs and labels.
func (opcuaRequester) Display(target string) string {
	return fetch.NetDisplay("opcua", target, opcuaPorts, true)
}

// tracer records each request of a scrape in its trace and counts it.
type tracer struct {
	ctx context.Context
	url string
}

func (t tracer) Request(service string) {
	fetch.TraceRequest(t.ctx, strings.ToUpper(service), t.url, nil, "", false)
	fetch.CountType(t.ctx, "requests_total", "", 1)
}

func (t tracer) Outcome(err error) {
	if err != nil {
		fetch.TraceFailedOutcome(t.ctx, "error: "+err.Error())
		return
	}
	fetch.TraceOutcome(t.ctx, "done")
}

// Fetch reads the nodes of an opcua collector.
func (opcuaRequester) Fetch(ctx context.Context, raw string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, url, err := parseTarget(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, opcuaTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "opcua", address.HostPort); err != nil {
		return nil, err
	}
	own := opcuaRequest(c)
	password := ""
	if c.Request.Username != "" {
		if password, err = fetch.ReadCredentialFile(c.Request.PasswordFile); err != nil {
			return nil, fmt.Errorf("reading request.password_file: %w", err)
		}
	}
	nodes := make([]opcuawire.NodeID, len(own.Nodes))
	for i, n := range own.Nodes {
		nodes[i], _ = opcuawire.ParseNodeID(n.NodeID)
	}
	var values []opcuawire.DataValue
	err = opcuaConns.Use(ctx, opcuaConns.Key(c, address), fetch.KeptLogin(c, password), func(ctx context.Context) (*opcuawire.Session, *fetch.Kept, error) {
		return connect(ctx, c, own, address, url, password)
	}, func(session *opcuawire.Session, _ bool) error {
		session.Trace(tracer{ctx: ctx, url: url})
		var err error
		if values, err = session.Read(ctx, nodes); err != nil {
			// The server would hold a session that was not closed until it
			// times out.
			session.Close(ctx)
			return fmt.Errorf("reading the nodes: %w", explain(err))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var doc fetch.ValueDocument
	for i, v := range values {
		n := own.Nodes[i]
		switch {
		case opcuawire.Bad(v.Status):
			fetch.CountType(ctx, "bad_values_total", "", 1)
			doc.Fail(n.Name, fmt.Errorf("node %s (%s): the server answered %s", n.Name, n.NodeID, opcuawire.StatusName(v.Status)))
		case v.Err != nil:
			doc.Fail(n.Name, fmt.Errorf("node %s (%s): %w", n.Name, n.NodeID, v.Err))
		default:
			doc.Set(n.Name, v.Value)
		}
	}
	body, err := doc.JSON()
	if err != nil {
		return nil, err
	}
	fetch.TraceFacts(ctx, fetch.IntFact("opcua.nodes", len(own.Nodes)))
	return fetch.JSONBody(body, raw, c, start), nil
}

// opcuaOwn is what of a collector's own keys a session is made with.
type opcuaOwn struct{ policy, mode string }

// opcuaConns are the connections kept between scrapes, each with a session.
var opcuaConns = fetch.NewKeptConns[*opcuawire.Session](fetch.RequestTypeOPCUA, func(c *model.Collector) any {
	own := opcuaRequest(c)
	return opcuaOwn{policy: own.SecurityPolicy, mode: own.SecurityMode}
})

// connect makes a connection and a session on it, after it asked for the
// server's certificate when the channel is to be secured.
func connect(ctx context.Context, c *model.Collector, own OPCUAConfig, address fetch.NetAddress, url, password string) (*opcuawire.Session, *fetch.Kept, error) {
	cfg, err := sessionConfig(c, own, url, password)
	if err != nil {
		return nil, nil, err
	}
	cfg.Tracer = tracer{ctx: ctx, url: url}
	if cfg.Security.Policy != opcuawire.PolicyNone {
		if cfg.Security.Peer, err = serverCertificate(ctx, address, url, cfg); err != nil {
			return nil, nil, err
		}
	}
	conn, err := dial(ctx, address, url)
	if err != nil {
		return nil, nil, err
	}
	cfg.Reader = conn.Reader
	made := time.Now()
	session, err := opcuawire.Connect(ctx, conn, cfg)
	if err != nil {
		conn.End()
		return nil, nil, explain(err)
	}
	return session, &fetch.Kept{
		Net:     conn,
		Beat:    func() error { return session.KeepAlive(context.Background()) },
		Every:   session.Timeout() / 2,
		Goodbye: session.Close,
		// The channel is not renewed: past three quarters of its lifetime,
		// when a client renews one, a scrape makes another connection.
		Expires: made.Add(session.Lifetime() / 4 * 3),
	}, nil
}

// sessionConfig is how a scrape of c makes its session: the policy and
// mode, the exporter's certificate and key, the login, and how the
// server's certificate is trusted.
func sessionConfig(c *model.Collector, own OPCUAConfig, url, password string) (opcuawire.Config, error) {
	cfg := opcuawire.Config{EndpointURL: url, ApplicationURI: opcuaApplicationURI}
	cfg.Security.Policy, cfg.Security.Mode = opcuawire.PolicyNone, opcuawire.ModeNone
	tlsCfg, err := fetch.TLSConfigOf(c.Request.TLS)
	if err != nil {
		return cfg, fmt.Errorf("request.tls: %w", err)
	}
	if own.SecurityPolicy == "Basic256Sha256" {
		cfg.Security.Policy, cfg.Security.Mode = opcuawire.PolicyBasic256Sha256, opcuawire.ModeNames[own.SecurityMode]
		if len(tlsCfg.Certificates) == 0 || len(tlsCfg.Certificates[0].Certificate) == 0 {
			return cfg, errors.New("request.tls.cert_file holds no certificate")
		}
		key, ok := tlsCfg.Certificates[0].PrivateKey.(*rsa.PrivateKey)
		if !ok {
			return cfg, errors.New("request.tls.key_file holds no RSA key, which Basic256Sha256 signs with")
		}
		if bits := key.N.BitLen(); bits < 2048 || bits > 4096 {
			return cfg, fmt.Errorf("request.tls.key_file holds a %d-bit RSA key; Basic256Sha256 takes 2048 to 4096 bits", bits)
		}
		cfg.Security.Certificate, cfg.Security.Key = tlsCfg.Certificates[0].Certificate[0], key
		cfg.ApplicationURI = opcuawire.ApplicationURI(cfg.Security.Certificate, opcuaApplicationURI)
	}
	cfg.User, cfg.Password = c.Request.Username, password
	cfg.CheckCertificate = trust(tlsCfg)
	return cfg, nil
}

// trust is how a server's certificate is trusted: as tls says, by its
// ca_file, which may be the server's certificate itself, the system's
// roots without one, or any with insecure_skip_verify. The certificate's
// names are not checked: an OPC UA server's names its application.
func trust(tlsCfg *tls.Config) func(der []byte) error {
	return func(der []byte) error {
		if tlsCfg.InsecureSkipVerify {
			return nil
		}
		certs, err := x509.ParseCertificates(der)
		if err != nil {
			return fmt.Errorf("the server's certificate does not parse: %w", err)
		}
		if len(certs) == 0 {
			return errors.New("the server sent no certificate")
		}
		cert, chain := certs[0], x509.NewCertPool()
		for _, c := range certs[1:] {
			chain.AddCert(c)
		}
		roots := tlsCfg.RootCAs
		if roots == nil {
			if roots, err = x509.SystemCertPool(); err != nil {
				return err
			}
		}
		if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, Intermediates: chain, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
			return fmt.Errorf("the server's certificate (%s) is not trusted: %w; name it, or the CA that issued it, in request.tls.ca_file", cert.Subject, err)
		}
		return nil
	}
}

// dial makes a connection to address through the target policy. Its phases
// are the first request's, the Hello sent on it next. A connection not made
// is a request not sent, a CONNECT, so a debug run's timeline and an
// exported trace show it.
func dial(ctx context.Context, address fetch.NetAddress, url string) (*fetch.NetConn, error) {
	start := time.Now()
	conn, err := fetch.NetDialFor(ctx, address, nil)
	if err != nil {
		fetch.TraceUnsent(ctx, http.MethodConnect, url, nil, start, "error: "+err.Error(), nil, 0)
	}
	return conn, err
}

// serverCertificate asks the server's endpoints, on a connection of their
// own, and returns the certificate of the one of cfg's policy and mode.
func serverCertificate(ctx context.Context, address fetch.NetAddress, url string, cfg opcuawire.Config) ([]byte, error) {
	conn, err := dial(ctx, address, url)
	if err != nil {
		return nil, err
	}
	defer conn.End()
	endpoints, err := opcuawire.GetEndpoints(ctx, conn, url, cfg.Tracer)
	if err != nil {
		return nil, fmt.Errorf("GetEndpoints: %w", explain(err))
	}
	var offered []string
	for _, e := range endpoints {
		if e.Policy == cfg.Security.Policy && e.Mode == cfg.Security.Mode {
			return e.Certificate, nil
		}
		offered = append(offered, opcuawire.PolicyName(e.Policy)+" "+e.Mode.String())
	}
	return nil, fmt.Errorf("the server has no endpoint of security %s %s; it offers %s", opcuawire.PolicyName(cfg.Security.Policy), cfg.Security.Mode, strings.Join(offered, ", "))
}

// explain adds what to do to a status a server refuses a session with.
func explain(err error) error {
	var status *opcuawire.StatusError
	if !errors.As(err, &status) {
		return err
	}
	switch status.Code {
	case 0x801A0000, 0x80130000:
		return fmt.Errorf("%w: the server does not trust the exporter's certificate yet; move it to the server's trusted certificates", err)
	case 0x80210000, 0x801F0000:
		return fmt.Errorf("%w: check request.username and password_file, and that the user may read", err)
	case 0x80550000:
		return fmt.Errorf("%w: the server does not take this security_policy", err)
	case 0x80170000:
		return fmt.Errorf("%w: make the URI of the exporter's certificate's subject alternative names one the server takes", err)
	case 0x80100000:
		return fmt.Errorf("%w: the server reads fewer nodes in one Read; split request.nodes over two collectors", err)
	}
	return err
}

// opcuaKeyRules is what the configuration schema says of an opcua
// collector's own keys.
func opcuaKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"security_policy": {"enum": fetch.SchemaOptionalEnum(opcuaPolicies), "description": "opcua: None, the default, or Basic256Sha256, which signs the channel with the exporter's application certificate, request.tls.cert_file and key_file. See docs/OPCUA.md#security."},
		"security_mode":   {"enum": fetch.SchemaOptionalEnum(opcuaModes), "description": "opcua: None with security_policy None; Sign or SignAndEncrypt, the default, with Basic256Sha256."},
		"nodes":           {"minItems": 1, "maxItems": opcuaMaxNodes, "description": "opcua, required: the nodes a scrape reads the Value of, in one Read, each under its name in the document. See docs/OPCUA.md#nodes."},
		"nodes[]":         {"required": []string{"name", "node_id"}},
		"nodes[].name":    {"pattern": model.DocumentName.String(), "not": map[string]any{"const": model.DocumentErrors}, "description": "The name the value is put under in the document: letters, digits and _, not starting with a digit, not errors, unique among the collector's nodes."},
		"nodes[].node_id": {"pattern": `^(ns=[0-9]+;)?[isgb]=.+$`, "description": "The node, as OPC UA writes its ID: [ns=<namespace>;]i=<number>, s=<string>, g=<guid> or b=<base64>, such as ns=2;s=Machine1/Temperature."},
	}
}
