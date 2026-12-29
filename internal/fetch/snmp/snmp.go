package snmp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The snmp request type reads an SNMP agent, as snmp_exporter does: a
// switch, a router, a UPS, a printer. A collector names the objects it
// reads by their numeric identifiers, each under a name of its own:
//
//   - get holds the objects read one by one, sysUpTime.0 and the like.
//   - walk holds the tables read whole. Each is a set of columns whose rows
//     are merged by their index, so that ifDescr comes beside ifHCInOctets
//     in one row.
//
// The answer is a JSON document of them, which jq, yq or python read:
//
//	request:
//	  type: snmp
//	  snmp_version: 2            # 1, 2 (v2c) or 3
//	  community_file: /etc/exporter/snmp-community
//	  get:
//	    sysUpTime: 1.3.6.1.2.1.1.3.0
//	  walk:
//	    interfaces:
//	      ifDescr: 1.3.6.1.2.1.2.2.1.2
//	      ifHCInOctets: 1.3.6.1.2.1.31.1.1.1.6
//
// The probe's target is the agent, host or host:port, with port 161 when it
// names none. The requests go over UDP, through the target policy, on one
// socket for the scrape. A request unanswered within resend_interval is sent
// again, resends times. v1 walks with GetNext, v2c and v3 with GetBulk of
// max_repetitions. An object the agent does not have is left out of the
// document. A v1 agent's noSuchName names such an object: it is taken out of
// the request and the rest are asked again.
//
// SNMPv3 speaks the User-based Security Model (snmpusm.go). A scrape first
// asks the agent for its engine ID, boots and time, which an unauthenticated
// Report answers. It then localizes the user's passwords to that engine, and
// signs and encrypts each request as security_level asks.
//
// MIBs are not read: the names are the collector's and the numbers the
// agent's. So the type needs neither net-snmp nor a MIB directory, and
// imports nothing outside the standard library.

// SNMPConfig is an snmp collector's own request keys. The v3 user's name is
// request.username, of the common part.
type SNMPConfig struct {
	// Version is 1, 2 for v2c, or 3; 2 when left out.
	Version int `yaml:"snmp_version,omitempty"`
	// CommunityFile is the file of v1's and v2c's community.
	CommunityFile string `yaml:"community_file,omitempty"`
	// SecurityLevel, AuthProtocol, AuthPasswordFile, PrivProtocol,
	// PrivPasswordFile and ContextName are a v3 user's.
	SecurityLevel    string `yaml:"security_level,omitempty"`
	AuthProtocol     string `yaml:"auth_protocol,omitempty"`
	AuthPasswordFile string `yaml:"auth_password_file,omitempty"`
	PrivProtocol     string `yaml:"priv_protocol,omitempty"`
	PrivPasswordFile string `yaml:"priv_password_file,omitempty"`
	ContextName      string `yaml:"context_name,omitempty"`
	// Get are the objects read one by one, by name; Walk the tables read
	// whole, each its columns by name.
	Get  map[string]string            `yaml:"get,omitempty"`
	Walk map[string]map[string]string `yaml:"walk,omitempty"`
	// Hex are the names, of get or table.column of walk, whose values are
	// written as hexadecimal bytes whatever they hold.
	Hex []string `yaml:"hex,omitempty"`
	// MaxRepetitions is how many values a GetBulk asks for; ResendInterval
	// how long a request waits for its answer, and Resends how many times
	// one unanswered is sent again; WalkLimit the most values of a column.
	MaxRepetitions int            `yaml:"max_repetitions,omitempty"`
	ResendInterval model.Duration `yaml:"resend_interval,omitempty"`
	Resends        *int           `yaml:"resends,omitempty"`
	WalkLimit      int            `yaml:"walk_limit,omitempty"`
}

// snmpRequest is an snmp collector's own request keys: the zero SNMPConfig
// of a collector built in code whose request has not been validated, which
// sets them (ValidateRequest).
func snmpRequest(c *model.Collector) SNMPConfig {
	own, _ := c.Request.Own.(SNMPConfig)
	return own
}

// The defaults and bounds of an snmp collector's keys.
const (
	snmpDefaultPort           = "161"
	snmpDefaultMaxRepetitions = 25
	snmpMaxMaxRepetitions     = 255
	snmpDefaultResendInterval = time.Second
	snmpMinResendInterval     = 10 * time.Millisecond
	snmpDefaultResends        = 1
	snmpMaxResends            = 5
	snmpDefaultWalkLimit      = 10000
	snmpMaxWalkLimit          = 1000000
	snmpMaxGets               = 256
	snmpMaxTables             = 32
	snmpMaxColumns            = 64
	// snmpGetChunk is the most objects of one Get, which an agent's
	// answer of ordinary values fits in a datagram.
	snmpGetChunk = 32
	// snmpTimeout bounds a scrape with no deadline of its own.
	snmpTimeout = 30 * time.Second
	// snmpMaxMessage is the most bytes of a message the exporter takes,
	// which it tells the agent as v3's msgMaxSize.
	snmpMaxMessage = 65507
)

// The http_method labels of a scrape, and the methods of its requests in a
// debug report.
const (
	snmpMethodGet      = http.MethodGet
	snmpMethodWalk     = "WALK"
	snmpMethodDiscover = "DISCOVER"
)

// The security levels of v3.
const (
	snmpNoAuthNoPriv = "noAuthNoPriv"
	snmpAuthNoPriv   = "authNoPriv"
	snmpAuthPriv     = "authPriv"
)

// snmpNamePattern is a name of get, walk and a column: a word as jq reads
// it after a dot.
var snmpNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:               fetch.RequestTypeSNMP,
		Counters:           []fetch.TypeCounter{{Suffix: "requests_total", Help: "Requests this collector sent to its agents, each one sent again counted."}, {Suffix: "resends_total", Help: "Those of them sent again, the one before unanswered within resend_interval."}, {Suffix: "varbinds_total", Help: "Variable bindings the agents answered this collector's requests with."}},
		Fields:             []string{"username", "allowed_targets", "denied_targets"},
		Config:             SNMPConfig{},
		KeyRules:           snmpKeyRules,
		Overrides:          []string{"timeout", fetch.PathParamPrefix},
		TargetFields:       []string{"timeout", "community_file", "username", "auth_password_file", "priv_password_file", "resend_interval", "resends"},
		Requester:          snmpRequester{},
		JSONAnswer:         true,
		Article:            "an",
		TargetHint:         func(*model.Collector) (string, string) { return "Agent", "host or host:" + snmpDefaultPort },
		AnswerHint:         "Paste the JSON document the exporter makes of what the agent answered, as the Response of a run shows it",
		UnusedParams:       fetch.UnusedParamsInLabels,
		SchemaRule:         snmpSchemaRule,
		CheckTargetRequest: checkSNMPTargetRequest,
		CheckFiles:         checkSNMPFiles,
		Stage:              "snmp",
	})
}

// snmpRequester is the snmp request type's Requester.
type snmpRequester struct{ fetch.ParsedTarget[snmpTarget] }

// snmpTarget reads an snmp target: label returns the url label of a
// request of it.
type snmpTarget struct{}

func (snmpTarget) Label(target string) (string, error) {
	address, err := parseSNMPTarget(target)
	if err != nil {
		return "", err
	}
	return "snmp://" + address.hostPort, nil
}

// Validate checks an snmp collector's request and fills in its defaults.
func (snmpRequester) Validate(c *model.Collector) error {
	r := snmpRequest(c)
	if r.Version == 0 {
		r.Version = 2
	}
	if err := validateSNMPAccount(c, r); err != nil {
		return err
	}
	if err := validateSNMPObjects(c.Name, r); err != nil {
		return err
	}
	if r.MaxRepetitions != 0 && r.Version == 1 {
		return fmt.Errorf("collector %q sets request.max_repetitions with snmp_version 1; SNMPv1 has no GetBulk, and walks with GetNext, one value a request", c.Name)
	}
	switch {
	case r.MaxRepetitions == 0:
		r.MaxRepetitions = snmpDefaultMaxRepetitions
	case r.MaxRepetitions < 0 || r.MaxRepetitions > snmpMaxMaxRepetitions:
		return fmt.Errorf("collector %q request.max_repetitions is %d; it is how many values a GetBulk asks for, from 1 to %d", c.Name, r.MaxRepetitions, snmpMaxMaxRepetitions)
	}
	switch {
	case r.ResendInterval == 0:
		r.ResendInterval = model.Duration(snmpDefaultResendInterval)
	case time.Duration(r.ResendInterval) < snmpMinResendInterval:
		return fmt.Errorf("collector %q request.resend_interval is %s; it is how long a request waits for its answer before it is sent again, at least %s", c.Name, time.Duration(r.ResendInterval), snmpMinResendInterval)
	}
	if r.Resends == nil {
		n := snmpDefaultResends
		r.Resends = &n
	} else if *r.Resends < 0 || *r.Resends > snmpMaxResends {
		return fmt.Errorf("collector %q request.resends is %d; it is how many times a request unanswered is sent again, from 0 to %d", c.Name, *r.Resends, snmpMaxResends)
	}
	switch {
	case r.WalkLimit == 0:
		r.WalkLimit = snmpDefaultWalkLimit
	case r.WalkLimit < 0 || r.WalkLimit > snmpMaxWalkLimit:
		return fmt.Errorf("collector %q request.walk_limit is %d; it is the most values a column of a walk may have, from 1 to %d", c.Name, r.WalkLimit, snmpMaxWalkLimit)
	}
	c.Request.Own = r
	return nil
}

// validateSNMPAccount checks the keys of the account a collector reads as.
// v1 and v2c require a community file and none of v3's keys. v3 takes a
// user, its security level, and the protocols and password files that level
// asks for. Each is refused beside a level that does not use it.
func validateSNMPAccount(c *model.Collector, r SNMPConfig) error {
	name := c.Name
	v3 := []struct {
		key string
		set bool
	}{
		{"username", c.Request.Username != ""},
		{"security_level", r.SecurityLevel != ""},
		{"auth_protocol", r.AuthProtocol != ""},
		{"auth_password_file", r.AuthPasswordFile != ""},
		{"priv_protocol", r.PrivProtocol != ""},
		{"priv_password_file", r.PrivPasswordFile != ""},
		{"context_name", r.ContextName != ""},
	}
	switch r.Version {
	case 1, 2:
		for _, key := range v3 {
			if key.set {
				return fmt.Errorf("collector %q sets request.%s with snmp_version %d; it is a key of SNMPv3's user, and v%s reads with request.community_file", name, key.key, r.Version, snmpVersionName(r.Version))
			}
		}
		if strings.TrimSpace(r.CommunityFile) == "" {
			return fmt.Errorf("collector %q has no request.community_file; SNMP v%s sends a community with each request, which the agent answers to, so name the file that holds it", name, snmpVersionName(r.Version))
		}
		return nil
	case 3:
	default:
		return fmt.Errorf("collector %q request.snmp_version is %d; it is 1, 2 for v2c, or 3", name, r.Version)
	}
	if r.CommunityFile != "" {
		return fmt.Errorf("collector %q sets request.community_file with snmp_version 3; SNMPv3 has no community, its user is request.username with its passwords", name)
	}
	if strings.TrimSpace(c.Request.Username) == "" {
		return fmt.Errorf("collector %q has no request.username; an SNMPv3 request is made as a user of the agent, so name it", name)
	}
	if strings.ContainsAny(c.Request.Username, "{}") {
		return fmt.Errorf("collector %q request.username %q has a placeholder or a brace; the user is written out, and no probe parameter sets it", name, c.Request.Username)
	}
	auth := r.AuthProtocol != "" || r.AuthPasswordFile != ""
	priv := r.PrivProtocol != "" || r.PrivPasswordFile != ""
	switch r.SecurityLevel {
	case snmpNoAuthNoPriv:
		if auth || priv {
			return fmt.Errorf("collector %q sets request.auth_protocol, auth_password_file, priv_protocol or priv_password_file with security_level noAuthNoPriv, which neither signs nor encrypts; set security_level authNoPriv or authPriv, or take them out", name)
		}
	case snmpAuthNoPriv, snmpAuthPriv:
		if _, ok := snmpAuths[r.AuthProtocol]; !ok {
			return fmt.Errorf("collector %q request.auth_protocol is %q; with security_level %s it is one of MD5, SHA, SHA224, SHA256, SHA384 and SHA512", name, r.AuthProtocol, r.SecurityLevel)
		}
		if strings.TrimSpace(r.AuthPasswordFile) == "" {
			return fmt.Errorf("collector %q has no request.auth_password_file; security_level %s signs each request with the user's authentication password, so name the file that holds it", name, r.SecurityLevel)
		}
		if r.SecurityLevel == snmpAuthNoPriv && priv {
			return fmt.Errorf("collector %q sets request.priv_protocol or priv_password_file with security_level authNoPriv, which does not encrypt; set security_level authPriv, or take them out", name)
		}
		if r.SecurityLevel == snmpAuthPriv {
			if _, ok := snmpPrivs[r.PrivProtocol]; !ok {
				return fmt.Errorf("collector %q request.priv_protocol is %q; with security_level authPriv it is one of DES, AES, AES192, AES256, AES192C and AES256C", name, r.PrivProtocol)
			}
			if strings.TrimSpace(r.PrivPasswordFile) == "" {
				return fmt.Errorf("collector %q has no request.priv_password_file; security_level authPriv encrypts each request with the user's privacy password, so name the file that holds it", name)
			}
		}
	case "":
		return fmt.Errorf("collector %q has no request.security_level; an SNMPv3 user is noAuthNoPriv, authNoPriv or authPriv, as the agent has it configured", name)
	default:
		return fmt.Errorf("collector %q request.security_level is %q; it is noAuthNoPriv, authNoPriv or authPriv", name, r.SecurityLevel)
	}
	return nil
}

// snmpVersionName is how a version is written: 1, 2c or 3.
func snmpVersionName(version int) string {
	if version == 2 {
		return "2c"
	}
	return strconv.Itoa(version)
}

// validateSNMPObjects checks get, walk and hex. There must be at least one
// object. Each name must be a word and each identifier valid (parseSNMPOID).
// No object of get may appear twice, and no column may be named index, which
// each row is keyed by. Every name of hex must be one of get or a column of
// walk.
func validateSNMPObjects(name string, r SNMPConfig) error {
	if len(r.Get) == 0 && len(r.Walk) == 0 {
		return fmt.Errorf("collector %q reads nothing; name the objects it reads under request.get, or the tables under request.walk", name)
	}
	if len(r.Get) > snmpMaxGets {
		return fmt.Errorf("collector %q request.get names %d objects, more than the %d a collector reads", name, len(r.Get), snmpMaxGets)
	}
	if len(r.Walk) > snmpMaxTables {
		return fmt.Errorf("collector %q request.walk names %d tables, more than the %d a collector walks", name, len(r.Walk), snmpMaxTables)
	}
	known := map[string]bool{}
	seen := map[string]string{}
	for _, object := range model.SortedKeys(r.Get) {
		if !snmpNamePattern.MatchString(object) {
			return fmt.Errorf("collector %q request.get names %q; a name is letters, digits and _, not beginning with a digit, as a jq rule reads it after a dot", name, object)
		}
		oid, err := parseSNMPOID(r.Get[object])
		if err != nil {
			return fmt.Errorf("collector %q request.get.%s %q: %w", name, object, r.Get[object], err)
		}
		if other, twice := seen[oid.String()]; twice {
			return fmt.Errorf("collector %q request.get names %s twice, as %s and %s; read it once", name, oid, other, object)
		}
		seen[oid.String()], known[object] = object, true
	}
	for _, table := range model.SortedKeys(r.Walk) {
		columns := r.Walk[table]
		switch {
		case !snmpNamePattern.MatchString(table):
			return fmt.Errorf("collector %q request.walk names %q; a name is letters, digits and _, not beginning with a digit, as a jq rule reads it after a dot", name, table)
		case len(columns) == 0:
			return fmt.Errorf("collector %q request.walk.%s names no column; name each column walked by the identifier of its object, such as ifDescr: 1.3.6.1.2.1.2.2.1.2", name, table)
		case len(columns) > snmpMaxColumns:
			return fmt.Errorf("collector %q request.walk.%s names %d columns, more than the %d of a table", name, table, len(columns), snmpMaxColumns)
		}
		for _, column := range model.SortedKeys(columns) {
			switch {
			case column == "index":
				return fmt.Errorf("collector %q request.walk.%s names a column index, which each row has of its own: the identifier of the row under the column; name the column otherwise", name, table)
			case !snmpNamePattern.MatchString(column):
				return fmt.Errorf("collector %q request.walk.%s names %q; a name is letters, digits and _, not beginning with a digit, as a jq rule reads it after a dot", name, table, column)
			}
			if _, err := parseSNMPOID(columns[column]); err != nil {
				return fmt.Errorf("collector %q request.walk.%s.%s %q: %w", name, table, column, columns[column], err)
			}
			known[table+"."+column] = true
		}
	}
	for _, h := range r.Hex {
		if !known[h] {
			return fmt.Errorf("collector %q request.hex names %q, which is no object of request.get nor table.column of request.walk", name, h)
		}
	}
	return nil
}

// Fetch performs one request of an snmp collector.
func (snmpRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	return fetchSNMP(ctx, target, c, overrides)
}

// Method is the http_method label of an snmp request: WALK when the
// collector walks a table, GET when it only reads objects one by one.
func (snmpRequester) Method(c *model.Collector, _ fetch.RequestOverrides) string {
	if len(snmpRequest(c).Walk) > 0 {
		return snmpMethodWalk
	}
	return snmpMethodGet
}

// snmpAddress is a target as a scrape reaches it.
type snmpAddress struct {
	host, hostPort string
}

// parseSNMPTarget reads a target: host, host:port or [v6]:port, port 161
// when it names none. Nothing else may come with it.
func parseSNMPTarget(raw string) (snmpAddress, error) {
	target := strings.TrimSpace(raw)
	switch {
	case target == "":
		return snmpAddress{}, fetch.ErrMissingTarget
	case strings.Contains(target, "://"):
		return snmpAddress{}, fmt.Errorf("target %q has a scheme; an snmp target is the agent, host or host:port, such as switch-1.example.com or 192.0.2.1:161", raw)
	case strings.ContainsAny(target, "/?#@"):
		return snmpAddress{}, fmt.Errorf("target %q has a path, query or user in it; an snmp target is only the agent's host and its port", raw)
	}
	at, err := fetch.ParseHostPort(raw, target, snmpDefaultPort, snmpDefaultPort, "an snmp target is host or host:port")
	if err != nil {
		return snmpAddress{}, err
	}
	return snmpAddress{host: at.Host, hostPort: at.String()}, nil
}

// checkSNMPTargetRequest checks a static target's own keys against its
// collector: a community for v1 and v2c, and for v3 a user and the passwords
// its level uses, each written out. resend_interval and resends are held to
// the same rules as the collector's.
func checkSNMPTargetRequest(c *model.Collector, t *model.StaticTarget) error {
	r, own := snmpRequest(c), &t.Request
	for _, key := range []struct{ name, value string }{
		{"community_file", own.CommunityFile}, {"username", own.Username}, {"auth_password_file", own.AuthPasswordFile}, {"priv_password_file", own.PrivPasswordFile},
	} {
		switch {
		case key.value == "":
			continue
		case strings.Contains(key.value, "{{"):
			return fmt.Errorf("request.%s %q has a placeholder; a static target's account is used as it is written, with no probe to fill one, so write the value out", key.name, key.value)
		case strings.TrimSpace(key.value) == "":
			return fmt.Errorf("request.%s is blanks alone; write it, or take the key out", key.name)
		}
		switch {
		case r.Version != 3 && key.name != "community_file":
			return fmt.Errorf("sets request.%s, and collector %q reads with SNMP v%s, whose account is its community; set request.community_file", key.name, c.Name, snmpVersionName(r.Version))
		case r.Version == 3 && key.name == "community_file":
			return fmt.Errorf("sets request.community_file, and collector %q reads with SNMPv3, which has no community; set request.username and its password files", c.Name)
		case key.name == "auth_password_file" && r.SecurityLevel == snmpNoAuthNoPriv:
			return fmt.Errorf("sets request.auth_password_file, and collector %q is of security_level noAuthNoPriv, which signs nothing", c.Name)
		case key.name == "priv_password_file" && r.SecurityLevel != snmpAuthPriv:
			return fmt.Errorf("sets request.priv_password_file, and collector %q is of security_level %s, which encrypts nothing", c.Name, r.SecurityLevel)
		}
	}
	if own.ResendInterval != nil && *own.ResendInterval != 0 && time.Duration(*own.ResendInterval) < snmpMinResendInterval {
		return fmt.Errorf("request.resend_interval is %s; it is how long a request waits for its answer before it is sent again, at least %s", time.Duration(*own.ResendInterval), snmpMinResendInterval)
	}
	if own.Resends != nil && (*own.Resends < 0 || *own.Resends > snmpMaxResends) {
		return fmt.Errorf("request.resends is %d; it is how many times a request unanswered is sent again, from 0 to %d", *own.Resends, snmpMaxResends)
	}
	return nil
}

// checkSNMPFiles reads, for --dry-run, the files of the account a scrape of
// c reads as, or static target t's own in place of the collector's. It
// reports each file that cannot be read or is empty, and for v3 each that
// holds a password shorter than 8 characters. A scrape would fail on these
// now.
func checkSNMPFiles(c *model.Collector, t *model.StaticTarget) []string {
	r := snmpRequest(c)
	who := fmt.Sprintf("collector %q", c.Name)
	files := map[string]string{"community_file": r.CommunityFile, "auth_password_file": r.AuthPasswordFile, "priv_password_file": r.PrivPasswordFile}
	if t != nil {
		who = fmt.Sprintf("target %q", t.Name)
		files = map[string]string{"community_file": t.Request.CommunityFile, "auth_password_file": t.Request.AuthPasswordFile, "priv_password_file": t.Request.PrivPasswordFile}
	}
	var warnings []string
	for _, key := range []string{"community_file", "auth_password_file", "priv_password_file"} {
		if files[key] == "" {
			continue
		}
		if _, err := snmpReadSecret(key, files[key], key != "community_file"); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v; a scrape would fail on it now (the file is read at each scrape, so one put in place later is used then)", who, err))
		}
	}
	return warnings
}

// snmpReadSecret reads the community or a password from its file, key
// the key that names it: what it holds, blanks around it taken off, which
// is not empty and, of a v3 password, at least 8 characters.
func snmpReadSecret(key, path string, password bool) ([]byte, error) {
	secret, err := fetch.ReadCredentialFile(path)
	switch {
	case err != nil:
		return nil, fmt.Errorf("request.%s: %w", key, err)
	case secret == "":
		return nil, fmt.Errorf("request.%s %s is empty", key, path)
	case password && len(secret) < 8:
		return nil, fmt.Errorf("request.%s %s %w", key, path, errSNMPPasswordShort)
	}
	return []byte(secret), nil
}

// snmpDocument is a scrape as the transforms read it.
type snmpDocument struct {
	// Get are the objects of request.get the agent has, by name.
	Get map[string]snmpGot `json:"get,omitempty"`
	// Walk are the tables of request.walk, by name: each its rows in the
	// order of their index, each the index and the columns it has.
	Walk map[string][]map[string]any `json:"walk,omitempty"`
	// Version is 1, 2c or 3; Address the agent's address the requests went
	// to; EngineID, of v3, the agent's engine, in hexadecimal.
	Version  string `json:"version"`
	Address  string `json:"address"`
	EngineID string `json:"engine_id,omitempty"`
	// Requests is how many requests the scrape sent, each sent again
	// counted again.
	Requests        int     `json:"requests"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// snmpGot is an object of get: the name of its type and its value.
type snmpGot struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

// fetchSNMP reads a scrape's agent and answers what it said as JSON.
func fetchSNMP(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := parseSNMPTarget(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, snmpTimeout)
	defer cancel()
	// The host's name now; the address the datagrams go to when the socket
	// is connected, as an ntp request's is checked.
	if ctx, err = fetch.NetGuard(ctx, c, "snmp", address.hostPort); err != nil {
		return nil, err
	}
	s, err := newSNMPSession(c, overrides, address)
	if err != nil {
		return nil, err
	}
	conn, lookup, err := fetch.DialUDP(ctx, address.hostPort)
	if err != nil {
		return nil, err
	}
	// The name's lookup is the first request's, sent next.
	fetch.TraceNextPhases(ctx, lookup)
	defer func() { _ = conn.Close() }()
	defer fetch.EndOnDone(ctx, conn.SetReadDeadline)()
	s.conn = conn
	label := "snmp://" + address.hostPort
	doc := snmpDocument{Version: snmpVersionName(s.version), Address: conn.RemoteAddr().String()}
	if s.version == 3 {
		fetch.TraceRequest(ctx, snmpMethodDiscover, label, http.Header{"Snmp-User": {s.user}}, "", false)
		if err := s.discover(ctx); err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		fetch.TraceOutcome(ctx, fmt.Sprintf("engine %x, boots %d, time %d", s.engineID, s.boots, s.engineTime))
		doc.EngineID = hex.EncodeToString(s.engineID)
	}
	r := s.r
	hexNames := map[string]bool{}
	for _, h := range r.Hex {
		hexNames[h] = true
	}
	if len(r.Get) > 0 {
		names := model.SortedKeys(r.Get)
		shown := make([]string, len(names))
		for i, name := range names {
			shown[i] = name + "=" + r.Get[name]
		}
		fetch.TraceRequest(ctx, snmpMethodGet, label, http.Header{"Snmp-Objects": {strings.Join(shown, ", ")}}, "", false)
		before := s.requests
		got, err := s.get(ctx, names, hexNames)
		if err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		fetch.TraceOutcome(ctx, fmt.Sprintf("%d of %d objects, in %d request%s", len(got), len(names), s.requests-before, model.Plural(s.requests-before)))
		doc.Get = got
	}
	if len(r.Walk) > 0 {
		doc.Walk = map[string][]map[string]any{}
		for _, table := range model.SortedKeys(r.Walk) {
			columns := model.SortedKeys(r.Walk[table])
			shown := make([]string, len(columns))
			for i, column := range columns {
				shown[i] = column + "=" + r.Walk[table][column]
			}
			fetch.TraceRequest(ctx, snmpMethodWalk, label, http.Header{"Snmp-Table": {table}, "Snmp-Columns": {strings.Join(shown, ", ")}}, "", false)
			before := s.requests
			rows, err := s.walkTable(ctx, table, hexNames)
			if err != nil {
				fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
				return nil, err
			}
			fetch.TraceOutcome(ctx, fmt.Sprintf("%d row%s of %d column%s, in %d request%s", len(rows), model.Plural(len(rows)), len(columns), model.Plural(len(columns)), s.requests-before, model.Plural(s.requests-before)))
			doc.Walk[table] = rows
		}
	}
	doc.Requests, doc.DurationSeconds = s.requests, time.Since(start).Seconds()
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if limit := fetch.ResponseLimit(c); int64(len(body)) > limit {
		return nil, model.MarkError(model.Errorf("the JSON document of what %s answered is %d bytes, larger than the response limit of %d bytes; raise limits.max_response_bytes, or walk fewer columns", address.hostPort, len(body), model.Size(limit)), model.ErrLimitExceeded)
	}
	return fetch.JSONBody(body, target, c, start), nil
}

// snmpSchemaRule is what an snmp collector's request is held to beyond its
// keys, as the exporter holds it (validateSNMPAccount). With snmp_version 3
// it needs a username and a security_level, and without it a
// community_file. authNoPriv and authPriv need an auth_protocol and its
// password file, and authPriv also a priv_protocol and its password file.
func snmpSchemaRule() map[string]any {
	both := func(a, b string) map[string]any {
		return map[string]any{"allOf": []any{fetch.SchemaWrittenKey(a), fetch.SchemaWrittenKey(b)}}
	}
	level := func(levels ...string) map[string]any {
		return map[string]any{"required": []string{"security_level"}, "properties": map[string]any{"security_level": map[string]any{"enum": levels}}}
	}
	return map[string]any{
		"allOf": []any{
			map[string]any{
				"if":   map[string]any{"required": []string{"snmp_version"}, "properties": map[string]any{"snmp_version": map[string]any{"const": 3}}},
				"then": both("username", "security_level"),
				"else": fetch.SchemaWrittenKey("community_file"),
			},
			map[string]any{"if": level(snmpAuthNoPriv, snmpAuthPriv), "then": both("auth_protocol", "auth_password_file")},
			map[string]any{"if": level(snmpAuthPriv), "then": both("priv_protocol", "priv_password_file")},
		},
	}
}

// snmpKeyRules is what the configuration schema says of an snmp
// collector's own keys.
func snmpKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"snmp_version":       {"minimum": 0, "maximum": 3, "description": "snmp: the SNMP version, 1, 2 for v2c, or 3; 2 when left out. 1 and 2 read with community_file, 3 as username with security_level. See docs/SNMP.md."},
		"community_file":     {"description": "snmp: with snmp_version 1 or 2, the file of the community the agent answers to, read at each scrape, blanks around it taken off; required with them, refused with 3. See docs/SNMP.md#versions-and-accounts."},
		"security_level":     {"enum": fetch.SchemaOptionalEnum([]string{snmpNoAuthNoPriv, snmpAuthNoPriv, snmpAuthPriv}), "description": "snmp: with snmp_version 3, required: noAuthNoPriv, authNoPriv, which signs each request with auth_protocol, or authPriv, which encrypts it with priv_protocol too. See docs/SNMP.md#snmpv3."},
		"auth_protocol":      {"enum": fetch.SchemaOptionalEnum([]string{"MD5", "SHA", "SHA224", "SHA256", "SHA384", "SHA512"}), "description": "snmp: with security_level authNoPriv or authPriv, how requests are signed: HMAC of MD5, SHA (SHA-1), SHA224, SHA256, SHA384 or SHA512 (RFC 3414, RFC 7860), as the user is configured on the agent."},
		"auth_password_file": {"description": "snmp: with security_level authNoPriv or authPriv, the file of the user's authentication password, at least 8 characters, read at each scrape."},
		"priv_protocol":      {"enum": fetch.SchemaOptionalEnum([]string{"DES", "AES", "AES192", "AES256", "AES192C", "AES256C"}), "description": "snmp: with security_level authPriv, how requests are encrypted: DES, AES (AES-128, RFC 3826), AES192 and AES256, their keys extended as draft-blumenthal-aes-usm-04 does, or AES192C and AES256C, as Cisco's agents and draft-reeder-snmpv3-usm-3desede do. See docs/SNMP.md#snmpv3."},
		"priv_password_file": {"description": "snmp: with security_level authPriv, the file of the user's privacy password, at least 8 characters, read at each scrape."},
		"context_name":       {"description": "snmp: with snmp_version 3, the context the objects are read in; the default context when left out."},
		"get":                {"maxProperties": snmpMaxGets, "additionalProperties": map[string]any{"type": "string"}, "description": "snmp: the objects read one by one, each by a name of the collector's, letters, digits and _, and its numeric identifier, such as sysUpTime: 1.3.6.1.2.1.1.3.0. The document has each the agent has under get, its type and value. At most 256. See docs/SNMP.md#a-collector."},
		"walk":               {"maxProperties": snmpMaxTables, "description": "snmp: the tables read whole, each by a name, its columns by name and the numeric identifier of the column, such as interfaces: {ifDescr: 1.3.6.1.2.1.2.2.1.2}. The document has each table under walk, its rows by their index, each the index and the values of its columns. At most 32 tables of 64 columns. See docs/SNMP.md#walking-tables."},
		"walk.*":             {"minProperties": 1, "maxProperties": snmpMaxColumns, "additionalProperties": map[string]any{"type": "string"}},
		"hex":                {"description": "snmp: names of get, and table.column of walk, whose values are written as hexadecimal bytes by colons even when they read as text, such as a MAC address of printable bytes."},
		"max_repetitions":    {"minimum": 0, "maximum": snmpMaxMaxRepetitions, "description": "snmp: with snmp_version 2 or 3, how many values a GetBulk of a walk asks for, from 1 to 255; 25 when left out. An agent that answers tooBig is asked for half as many."},
		"resend_interval":    {"not": fetch.SchemaLeastDuration(snmpMinResendInterval, true), "description": "snmp: how long a request waits for its answer before it is sent again, at least 10ms; 1s when left out. A static target may set its own. Every request ends at the scrape's deadline too."},
		"resends":            {"minimum": 0, "maximum": snmpMaxResends, "description": "snmp: how many times a request unanswered within resend_interval is sent again, from 0 to 5; 1 when left out. A static target may set its own."},
		"walk_limit":         {"minimum": 0, "maximum": snmpMaxWalkLimit, "description": "snmp: the most values a column of a walk may have, past which the scrape fails as a limit exceeded; 10000 when left out."},
	}
}

// snmpFailure words a failure that ctx ending brought about as that,
// wrapping its error: a scrape cancelled, or past its deadline.
func snmpFailure(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w (%w)", ctxErr, err)
	}
	return err
}
