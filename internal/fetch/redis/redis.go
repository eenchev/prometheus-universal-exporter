package redis

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// The redis request type reads a Redis or Valkey server (both speak the
// same protocol). It hands the server's INFO, and the replies of read-only
// commands the configuration lists, to the transforms as one JSON document.
//
//	request:
//	  type: redis
//	  username: exporter                       # optional: an ACL user
//	  password_file: /etc/exporter/redis-pass  # optional: AUTH
//	  db: 0                                    # optional: SELECT
//	  info_sections: [server, memory]          # optional: INFO's default sections when left out
//	  commands:                                # optional: read-only commands only
//	    - name: queue_len
//	      command: [LLEN, "jobs:{{param_queue}}"]
//
// The document is {"info": {section: {name: value}}, "commands": {name:
// reply}}. info is there when INFO was sent, which it is unless commands are
// listed and info_sections is not. commands is there when commands are
// listed. A value of INFO that is a number is a JSON number, written as the
// server wrote it. One made of name=value pairs, as a keyspace line is, is
// an object (redisresp.go).
//
// The probe's target is host, host:port, [v6]:port, or a redis:// or
// rediss:// URL of one, with port 6379 when it is left out. rediss://, or a
// tls block, asks for TLS, and redis:// with a tls block is refused. The
// exporter dials the target through the target policy, as every type that
// reaches a server does. It makes one connection for each scrape, closed
// when the scrape is over, or, with request.keep_connection, keeps it,
// logged in and with the database selected, for the scrapes after
// (fetch/keptconns.go), a Sentinel's as well.
//
// Only the commands of redisAllowedCommands may be listed: commands that
// read, whose reply is bounded by the key they read, and that reveal no
// secret or other client of the server (as CONFIG GET and CLIENT LIST
// would). The password is read from password_file at every scrape, as
// every credential file is, and never shown: a debug report shows AUTH as
// AUTH user ***.
//
// The type imports nothing outside the standard library: the client is the
// RESP2 of redisresp.go.

// RedisConfig is a redis collector's own request keys: the logical
// database selected, 0 when left out, the sections of INFO read, and the
// read-only commands whose replies the document holds besides.
type RedisConfig struct {
	DB           int            `yaml:"db,omitempty"`
	InfoSections []string       `yaml:"info_sections,omitempty"`
	Commands     []RedisCommand `yaml:"commands,omitempty"`
	Sentinel     *RedisSentinel `yaml:"sentinel,omitempty"`
}

// RedisSentinel is a redis collector's request.sentinel. It holds the name
// of the primary that its target, a Sentinel, watches, and the Sentinel's
// own account, which is not the servers'. The scrape asks the Sentinel
// which server is that primary now and reads that server.
type RedisSentinel struct {
	Master       string `yaml:"master,omitempty"`
	Username     string `yaml:"username,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
}

// RedisCommand is one entry of a redis collector's request.commands: the
// name its reply is put under in the document, and the command with its
// arguments, each argument sent as it is written, its placeholders filled.
type RedisCommand struct {
	Name    string   `yaml:"name"`
	Command []string `yaml:"command"`
}

// redisRequest is a redis collector's own request keys: the zero
// RedisConfig of a collector built in code whose request has not been
// validated, which sets them (ValidateRequest).
func redisRequest(c *model.Collector) RedisConfig {
	own, _ := c.Request.Own.(RedisConfig)
	return own
}

func init() {
	fetch.RegisterRequestType(redisConns.Register(&fetch.RequestType{
		Name:              fetch.RequestTypeRedis,
		Counters:          []fetch.TypeCounter{{Suffix: "commands_total", Help: "Commands this collector sent, logins and the Sentinel's included."}, {Suffix: "command_errors_total", Help: "Those of them answered with an error reply, or that got no reply."}},
		Fields:            []string{"retry", "username", "password_file", "tls", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            RedisConfig{},
		KeyRules:          redisKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "username", "password_file", "tls", "connections"},
		Requester:         redisRequester{},
		JSONAnswer:        true,
		TargetHint:        func(*model.Collector) (string, string) { return "Server", "host, host:port or rediss://host:port" },
		AnswerHint:        "Paste the commands' answers as the JSON document the exporter makes of them, as the Response of a run shows it",
		Templates:         redisTemplates,
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, "the arguments of its request.commands or its label values")
		},
		SchemaRule:         redisSchemaRule,
		CheckTargetRequest: checkRedisTargetRequest,
		Stage:              "redis",
		CheckFiles:         checkRedisFiles,
	}))
}

// redisRequester is the redis request type's Requester.
type redisRequester struct{}

// Validate checks a redis collector's request and fills in its defaults.
func (redisRequester) Validate(c *model.Collector) error {
	return validateRedisRequest(c)
}

// Fetch performs one request of a redis collector.
func (redisRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchRedis(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks a redis collector's target.
func (redisRequester) CheckTarget(c *model.Collector, target string, static bool) error {
	return checkRedisTarget(c, target, static)
}

// Label is the url label of a redis request.
func (redisRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return redisLabel(target, c, overrides)
}

// Method is the http_method label of a redis request.
func (redisRequester) Method(c *model.Collector, overrides fetch.RequestOverrides) string {
	return redisMethod(c, overrides)
}

// Display renders a redis target for logs and labels.
func (redisRequester) Display(target string) string {
	return redisDisplay(target)
}

// redisDefaultPort is the port of a target that names none.
const redisDefaultPort = "6379"

// redisTimeout bounds a scrape with no deadline of its own.
const redisTimeout = 30 * time.Second

// The http_method labels of a scrape: INFO when it sends INFO alone,
// COMMANDS when it sends the configuration's commands alone, and
// INFO+COMMANDS when it sends info_sections' INFOs and the commands.
const (
	redisMethodInfo     = "INFO"
	redisMethodCommands = "COMMANDS"
	redisMethodBoth     = "INFO+COMMANDS"
)

// redisCommandRule is what a command of request.commands may be sent with:
// the fewest and the most arguments after its name, and its subcommand when
// it has one, -1 for no most, and how its reply becomes JSON.
type redisCommandRule struct {
	least, most int
	shape       redisReplyShape
}

// redisAllowedCommands are the commands request.commands may list, by name,
// or by name and subcommand: commands that only read, about the server or
// one key, whose replies are as large as what they read and no larger.
// Commands that list keys (KEYS, SCAN), dump a whole collection without a
// bound (LRANGE, SMEMBERS, ZRANGE), reveal settings with secrets among them
// (CONFIG GET) or the server's other clients (CLIENT LIST), or block, are
// not among them, nor is any command that writes.
var redisAllowedCommands = map[string]redisCommandRule{
	"DBSIZE":          {0, 0, redisPlain},
	"LASTSAVE":        {0, 0, redisPlain},
	"ROLE":            {0, 0, redisPlain},
	"EXISTS":          {1, -1, redisPlain},
	"GET":             {1, 1, redisPlain},
	"STRLEN":          {1, 1, redisPlain},
	"TYPE":            {1, 1, redisPlain},
	"TTL":             {1, 1, redisPlain},
	"PTTL":            {1, 1, redisPlain},
	"LLEN":            {1, 1, redisPlain},
	"LINDEX":          {2, 2, redisPlain},
	"SCARD":           {1, 1, redisPlain},
	"SISMEMBER":       {2, 2, redisPlain},
	"ZCARD":           {1, 1, redisPlain},
	"ZCOUNT":          {3, 3, redisPlain},
	"ZLEXCOUNT":       {3, 3, redisPlain},
	"ZSCORE":          {2, 2, redisPlain},
	"HLEN":            {1, 1, redisPlain},
	"HGET":            {2, 2, redisPlain},
	"HMGET":           {2, -1, redisPlain},
	"HEXISTS":         {2, 2, redisPlain},
	"HGETALL":         {1, 1, redisPairs},
	"PFCOUNT":         {1, -1, redisPlain},
	"XLEN":            {1, 1, redisPlain},
	"XPENDING":        {2, 2, redisPlain},
	"XINFO STREAM":    {1, 1, redisPairs},
	"XINFO GROUPS":    {1, 1, redisPairsList},
	"XINFO CONSUMERS": {2, 2, redisPairsList},
	"CLUSTER INFO":    {0, 0, redisInfoText},
	"MEMORY USAGE":    {1, 1, redisPlain},
	"SLOWLOG LEN":     {0, 0, redisPlain},
	"OBJECT ENCODING": {1, 1, redisPlain},
	"OBJECT FREQ":     {1, 1, redisPlain},
	"OBJECT IDLETIME": {1, 1, redisPlain},
	"OBJECT REFCOUNT": {1, 1, redisPlain},
}

// redisSubcommands are the commands of redisAllowedCommands named with a
// subcommand.
var redisSubcommands = []string{"CLUSTER", "MEMORY", "OBJECT", "SLOWLOG", "XINFO"}

// redisAllowedNames lists redisAllowedCommands for a refusal, sorted.
func redisAllowedNames() string {
	names := model.SortedKeys(redisAllowedCommands)
	return strings.Join(names, ", ")
}

// redisInfoSectionPattern is what a section of a redis collector's
// request.info_sections is written with: INFO's own section names are
// lower-case words. The exporter and the schema hold them to it alike.
const redisInfoSectionPattern = `^[a-z_]+$`

// redisCommandNamePattern is what request.commands[].name is written with:
// a name a jq path reaches as .commands.<name>.
const redisCommandNamePattern = `^[A-Za-z_][A-Za-z0-9_]*$`

var (
	redisInfoSection = regexp.MustCompile(redisInfoSectionPattern)
	redisCommandName = regexp.MustCompile(redisCommandNamePattern)
)

// redisCommandKey is the name, or name and subcommand, a command is allowed
// by, and the arguments after it.
func redisCommandKey(command []string) (string, []string) {
	name := strings.ToUpper(command[0])
	if slices.Contains(redisSubcommands, name) && len(command) > 1 {
		return name + " " + strings.ToUpper(command[1]), command[2:]
	}
	return name, command[1:]
}

func validateRedisRequest(x *model.Collector) error {
	r := &x.Request
	own := redisRequest(x)
	t := r.TLS
	if err := fetch.CheckTLSBlock(t); err != nil {
		return err
	}
	if r.Username != "" {
		if err := checkRedisUsername(r.Username); err != nil {
			return err
		}
		if fetch.HasPathParams(r.Username) {
			return fmt.Errorf("request.username %q has a placeholder; the account is used as it is written", r.Username)
		}
		// The Collectors page's playground makes no request, and may name no
		// file.
		if r.PasswordFile == "" && !x.RequestNotMade {
			return errors.New("sets request.username without request.password_file; an ACL user logs in with AUTH username password, so name the file of its password")
		}
	}
	if r.PasswordFile != "" && strings.TrimSpace(r.PasswordFile) == "" {
		return errors.New("request.password_file is blanks alone; name the file of the password, or take the key out")
	}
	if own.DB < 0 {
		return fmt.Errorf("request.db is %d; a logical database is numbered from 0", own.DB)
	}
	if err := fetch.CheckKeepConnection(x); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i, section := range own.InfoSections {
		if !redisInfoSection.MatchString(section) {
			return fmt.Errorf("request.info_sections[%d] %q is not a section of INFO, which are named in lower case, such as server, memory or keyspace", i, section)
		}
		if seen[section] {
			return fmt.Errorf("request.info_sections names %s twice", section)
		}
		seen[section] = true
	}
	if err := checkRedisSentinel(own.Sentinel, x.RequestNotMade); err != nil {
		return err
	}
	names := map[string]bool{}
	// The entries are written in place, in the list Own holds.
	for i := range own.Commands {
		if err := checkRedisCommand(&own.Commands[i], i, names); err != nil {
			return err
		}
	}
	return nil
}

// checkRedisSentinel checks request.sentinel. A master must be named, by a
// name with no blank at its ends, no control character and no placeholder,
// since the Sentinel is asked of one primary. A username comes with the
// password_file of its password, as with the collector's own.
func checkRedisSentinel(s *RedisSentinel, notMade bool) error {
	if s == nil {
		return nil
	}
	switch {
	case s.Master == "":
		return errors.New("request.sentinel names no master; write the name the Sentinels know the primary by, as sentinel.conf's sentinel monitor names it")
	case strings.TrimSpace(s.Master) != s.Master || model.HasControl(s.Master):
		return fmt.Errorf("request.sentinel.master %q has a blank at an end or a control character; write the primary's name as sentinel monitor names it", s.Master)
	case strings.Contains(s.Master, "{{"):
		return fmt.Errorf("request.sentinel.master %q has a placeholder; the Sentinel is asked of the primary named as it is written", s.Master)
	}
	if s.Username != "" {
		if err := checkRedisUsername(s.Username); err != nil {
			return errors.New(strings.Replace(err.Error(), "request.username", "request.sentinel.username", 1))
		}
		if s.PasswordFile == "" && !notMade {
			return errors.New("sets request.sentinel.username without request.sentinel.password_file; a Sentinel's ACL user logs in with AUTH username password, so name the file of its password")
		}
	}
	if s.PasswordFile != "" && strings.TrimSpace(s.PasswordFile) == "" {
		return errors.New("request.sentinel.password_file is blanks alone; name the file of the Sentinel's password, or take the key out")
	}
	return nil
}

// checkRedisUsername refuses a request.username that is no ACL user's name.
func checkRedisUsername(name string) error {
	if strings.TrimSpace(name) == "" || strings.ContainsFunc(name, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
		return fmt.Errorf("request.username %q is not an ACL user's name, which holds no blank or control character", name)
	}
	return nil
}

// checkRedisTargetRequest checks a static target's own account and tls
// block, which replace its collector's for that target (WithTargetAccount).
// They are checked as the collector's are. A username comes with the
// password_file of its password, here the target's own, since the
// collector's password is not another user's. A password_file alone is the
// password of the collector's user. None of these values takes a
// placeholder: a target's own values are used as written. A redis://
// target, which asks for plaintext, with a tls block of its own contradicts
// itself, as with the collector's.
func checkRedisTargetRequest(_ *model.Collector, t *model.StaticTarget) error {
	r := &t.Request
	if err := fetch.CheckTargetAccountWritten(t); err != nil {
		return err
	}
	if r.Username != "" {
		if err := checkRedisUsername(r.Username); err != nil {
			return err
		}
		if r.PasswordFile == "" {
			return errors.New("sets request.username without request.password_file; a target's own user logs in with its own password, so name the file of the password beside it")
		}
	}
	if r.PasswordFile != "" && strings.TrimSpace(r.PasswordFile) == "" {
		return errors.New("request.password_file is blanks alone; name the file of the password, or take the key out")
	}
	if err := fetch.CheckTargetTLS(t); err != nil {
		return err
	}
	if a, err := parseRedisTarget(t.Target); err == nil && a.plain && r.TLS != nil {
		return errors.New("target asks for plaintext with redis://, but sets request.tls of its own; use rediss:// or a bare host:port")
	}
	return nil
}

// checkRedisCommand checks an entry of request.commands, and writes its
// name, and subcommand, in upper case, as the debug report and the refusal
// show them.
func checkRedisCommand(cmd *RedisCommand, i int, names map[string]bool) error {
	where := fmt.Sprintf("request.commands[%d]", i)
	if !redisCommandName.MatchString(cmd.Name) {
		return fmt.Errorf("%s.name %q is not a name the document can hold the reply under; write letters, digits and _, starting with a letter or _, as .commands.%s reaches it", where, cmd.Name, "queue_len")
	}
	if names[cmd.Name] {
		return fmt.Errorf("request.commands names %s twice; each command's reply is put under its own name", cmd.Name)
	}
	names[cmd.Name] = true
	if len(cmd.Command) == 0 {
		return fmt.Errorf("%s (%s) has no command; write it as a list, such as [LLEN, jobs]", where, cmd.Name)
	}
	if fetch.HasPathParams(cmd.Command[0]) {
		return fmt.Errorf("%s (%s) has a placeholder in its command's name; a placeholder may stand in an argument, such as a key", where, cmd.Name)
	}
	key, args := redisCommandKey(cmd.Command)
	if strings.Contains(key, " ") && fetch.HasPathParams(cmd.Command[1]) {
		return fmt.Errorf("%s (%s) has a placeholder in its command's subcommand; a placeholder may stand in an argument, such as a key", where, cmd.Name)
	}
	rule, ok := redisAllowedCommands[key]
	if !ok {
		return fmt.Errorf("%s (%s) sends %s, which is not among the read-only commands a redis collector may send: %s", where, cmd.Name, key, redisAllowedNames())
	}
	switch {
	case len(args) < rule.least, rule.most >= 0 && len(args) > rule.most:
		return fmt.Errorf("%s (%s) gives %s %d arguments; it takes %s", where, cmd.Name, key, len(args), redisArity(rule))
	}
	cmd.Command[0] = strings.ToUpper(cmd.Command[0])
	if strings.Contains(key, " ") {
		cmd.Command[1] = strings.ToUpper(cmd.Command[1])
	}
	for j, arg := range cmd.Command[1:] {
		if _, err := (fetch.TemplateField{Where: fmt.Sprintf("%s.command[%d]", where, j+1), Text: arg, Kind: "arg"}).Parse(); err != nil {
			return err
		}
	}
	return nil
}

// redisArity says how many arguments a command takes.
func redisArity(rule redisCommandRule) string {
	switch {
	case rule.most < 0:
		return fmt.Sprintf("%d or more", rule.least)
	case rule.least == rule.most:
		return strconv.Itoa(rule.least)
	}
	return fmt.Sprintf("%d to %d", rule.least, rule.most)
}

// redisAddress is a target as a scrape reaches it: host as the policy
// matches it and TLS verifies it, HostPort what is dialed, and whether
// rediss:// asked for TLS or redis:// for plaintext.
type redisAddress struct {
	host, hostPort string
	tls, plain     bool
}

// parseRedisTarget reads a target: host, host:port, [v6]:port, or a redis://
// or rediss:// URL of one, port 6379 when it names none. Nothing else may
// come with it: the database is request.db, the account the collector's.
func parseRedisTarget(raw string) (redisAddress, error) {
	var a redisAddress
	target := strings.TrimSpace(raw)
	if scheme, rest, found := strings.Cut(target, "://"); found {
		a.tls, a.plain, target = strings.EqualFold(scheme, "rediss"), strings.EqualFold(scheme, "redis"), rest
		if !a.tls && !a.plain {
			return a, fmt.Errorf("target %q has the scheme %s://; a redis target is host, host:port, redis://host:port or rediss://host:port", raw, scheme)
		}
	}
	target = strings.TrimSuffix(target, "/")
	if strings.ContainsAny(target, "/?#@") {
		return a, fmt.Errorf("target %q has a path, query or user in it; a redis target is only the host and its port, the database is request.db and the account request.username", raw)
	}
	at, err := fetch.ParseHostPort(raw, target, redisDefaultPort, redisDefaultPort, "a redis target is host or host:port")
	if err != nil {
		return a, err
	}
	a.host, a.hostPort = at.Host, at.String()
	return a, nil
}

// useTLS says whether a scrape of a goes over TLS: rediss://, or a tls
// block, even an empty one (model.TLSConfig.Set), on a target that did not
// ask for plaintext with redis://, which the two together contradict.
func (a redisAddress) useTLS(c *model.Collector) (bool, error) {
	configured := c.Request.TLS != model.TLSConfig{}
	if a.plain && configured {
		return false, errors.New("target asks for plaintext with redis://, but the collector sets request.tls; use rediss:// or a bare host:port")
	}
	return a.tls || configured, nil
}

func checkRedisTarget(c *model.Collector, target string, _ bool) error {
	a, err := parseRedisTarget(target)
	if err != nil {
		return err
	}
	_, err = a.useTLS(c)
	return err
}

// redisLabel is the url label of a scrape: redis://host:port/db, or
// rediss:// over TLS.
func redisLabel(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	c = fetch.WithTargetAccount(c, overrides)
	a, err := parseRedisTarget(target)
	if err != nil {
		return "", err
	}
	secure, err := a.useTLS(c)
	if err != nil {
		return "", err
	}
	return redisURL(a, secure, redisRequest(c).DB), nil
}

func redisURL(a redisAddress, secure bool, db int) string {
	scheme := "redis"
	if secure {
		scheme = "rediss"
	}
	return scheme + "://" + a.hostPort + "/" + strconv.Itoa(db)
}

func redisMethod(c *model.Collector, _ fetch.RequestOverrides) string {
	switch own := redisRequest(c); {
	case len(own.Commands) == 0:
		return redisMethodInfo
	case len(own.InfoSections) > 0:
		return redisMethodBoth
	}
	return redisMethodCommands
}

// redisDisplay renders a target for logs and labels: as written, since it
// holds no credentials, when it is one at all.
func redisDisplay(target string) string {
	if _, err := parseRedisTarget(target); err != nil {
		return "<invalid target>"
	}
	return strings.TrimSpace(target)
}

// redisCall is a command a scrape sends for the document: INFO, or INFO
// of one section, or an entry of request.commands, its placeholders
// filled.
type redisCall struct {
	args []string
	// name is the command's entry of the document; "" for INFO.
	name    string
	section string
	shape   redisReplyShape
}

// redisCalls is what a scrape of c sends after it has logged in and
// selected its database.
func redisCalls(c *model.Collector, params map[string]string) ([]redisCall, error) {
	r := redisRequest(c)
	var calls []redisCall
	switch {
	case len(r.InfoSections) > 0:
		// One INFO for each section: before Redis 7 INFO takes one.
		for _, section := range r.InfoSections {
			calls = append(calls, redisCall{args: []string{"INFO", section}, section: section})
		}
	case len(r.Commands) == 0:
		calls = append(calls, redisCall{args: []string{"INFO"}})
	}
	for i, cmd := range r.Commands {
		args := make([]string, len(cmd.Command))
		args[0] = cmd.Command[0]
		for j, arg := range cmd.Command[1:] {
			value, err := fetch.TemplateField{Where: fmt.Sprintf("request.commands[%d].command[%d]", i, j+1), Text: arg, Kind: "arg"}.Render(params)
			if err != nil {
				return nil, err
			}
			args[j+1] = value
		}
		key, _ := redisCommandKey(cmd.Command)
		calls = append(calls, redisCall{args: args, name: cmd.Name, shape: redisAllowedCommands[key].shape})
	}
	return calls, nil
}

// redisDocument is a scrape as the transforms read it.
type redisDocument struct {
	Info     map[string]map[string]any `json:"info,omitempty"`
	Commands map[string]any            `json:"commands,omitempty"`
	Sentinel map[string]any            `json:"sentinel,omitempty"`
}

// redisShownCommand is a command as a debug report shows it: its words,
// quoted where they hold a blank or anything not printable, and AUTH's
// password as ***.
func redisShownCommand(args []string) string {
	shown := make([]string, len(args))
	for i, arg := range args {
		switch {
		case args[0] == "AUTH" && i == len(args)-1 && i > 0:
			shown[i] = "***"
		case arg == "" || strings.ContainsFunc(arg, func(r rune) bool { return r == ' ' || r == '"' || !unicode.IsPrint(r) }):
			shown[i] = strconv.Quote(arg)
		default:
			shown[i] = arg
		}
	}
	return redisShown(strings.Join(shown, " "))
}

// fetchRedis makes a scrape's connection, logs in, selects the database and
// answers the document of INFO and the commands, with a static target's own
// account and tls block in place of the collector's.
func fetchRedis(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	c = fetch.WithTargetAccount(c, overrides)
	address, err := parseRedisTarget(target)
	if err != nil {
		return nil, err
	}
	secure, err := address.useTLS(c)
	if err != nil {
		return nil, err
	}
	calls, err := redisCalls(c, overrides.Params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, redisTimeout)
	defer cancel()
	// The host's name now; the address the connection is made to when it
	// is made, as an http request's connections are checked.
	var guard *fetch.PolicyGuard
	if policy := fetch.PolicyOf(c); policy != nil {
		guard = fetch.NewPolicyGuard(policy)
		if err := guard.Check(ctx, &url.URL{Scheme: "redis", Host: address.hostPort}); err != nil {
			redisNotConnected(ctx, redisFirstLabel(c, address, secure), time.Now(), err, nil, 0)
			return nil, err
		}
		ctx = context.WithValue(ctx, fetch.PolicyGuardKey{}, guard)
	}
	password, err := fetch.NetPassword(c)
	if err != nil {
		return nil, err
	}
	dial := redisDialer{address: address, secure: secure, c: c}
	own := redisRequest(c)
	var sentinel map[string]any
	limit := fetch.ResponseLimit(c)
	if own.Sentinel != nil {
		primary, view, used, err := redisAskSentinel(ctx, &dial, limit, *own.Sentinel)
		if err != nil {
			return nil, err
		}
		// The primary the Sentinel named is held to the target lists as
		// the Sentinel is: by its address now, and when it is dialed.
		if guard != nil {
			if err := guard.Check(ctx, &url.URL{Scheme: "redis", Host: primary.hostPort}); err != nil {
				err = fmt.Errorf("the primary %s the Sentinel named: %w", primary.hostPort, err)
				redisNotConnected(ctx, redisURL(primary, secure, own.DB), time.Now(), err, nil, 0)
				return nil, err
			}
		}
		// The Sentinel's replies and the primary's are held to the
		// response limit together.
		dial.address, sentinel, limit = primary, view, limit-used
	}
	label := redisURL(dial.address, secure, own.DB)
	var doc redisDocument
	err = dial.use(ctx, label, limit, c.Request.Username, password, own.DB, func(session *redisConn) error {
		doc = redisDocument{Sentinel: sentinel}
		if err := redisAsk(ctx, session, label, calls, &doc); err != nil {
			return err
		}
		if own.Sentinel == nil {
			return nil
		}
		return redisStillPrimary(ctx, session, label, dial.address.hostPort, own.Sentinel.Master, doc.Info)
	})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	// The document is held to the limit the replies were: JSON writes a
	// control character as six bytes, \u0001, and a quote or backslash as
	// two, so replies within the limit can make a document past it.
	if limit := fetch.ResponseLimit(c); int64(len(body)) > limit {
		return nil, model.MarkError(model.Errorf("the document of the replies is %d bytes as JSON, larger than the response limit of %d bytes, the replies' control characters, quotes and backslashes taking more as JSON escapes them; raise limits.max_response_bytes, or ask for less", len(body), model.Size(limit)), model.ErrLimitExceeded)
	}
	return fetch.JSONBody(body, target, c, start), nil
}

// redisOwn is what of a collector's own keys its connections are made with.
type redisOwn struct {
	db                                     int
	sentinelUsername, sentinelPasswordFile string
}

// redisConns are the connections kept between scrapes, to servers and to
// Sentinels.
var redisConns = fetch.NewKeptConns[*redisConn](fetch.RequestTypeRedis, func(c *model.Collector) any {
	own := redisOwn{db: redisRequest(c).DB}
	if s := redisRequest(c).Sentinel; s != nil {
		own.sentinelUsername, own.sentinelPasswordFile = s.Username, s.PasswordFile
	}
	return own
})

// redisDialer makes a scrape's connections, to the Sentinel's address and
// then to the primary's.
type redisDialer struct {
	address redisAddress
	secure  bool
	c       *model.Collector
	// cfg is the tls block's, read once, when a connection is first made.
	cfg *tls.Config
}

// use runs use on a connection to d's address logged in as username with the
// database db selected: a new one, or one kept since an earlier scrape. use
// may run twice (fetch.KeptConns.Use).
func (d *redisDialer) use(ctx context.Context, label string, limit int64, username, password string, db int, use func(*redisConn) error) error {
	key := redisConns.Key(d.c, fetch.NetAddress{Scheme: label, Host: d.address.host, HostPort: d.address.hostPort})
	return redisConns.Use(ctx, key, fetch.KeptLogin(d.c, username, password), func(ctx context.Context) (*redisConn, *fetch.Kept, error) {
		if d.secure && d.cfg == nil {
			var err error
			if d.cfg, err = fetch.TLSConfigOf(d.c.Request.TLS); err != nil {
				return nil, nil, fmt.Errorf("request.tls: %w", err)
			}
		}
		session, err := redisDial(ctx, d.address, label, d.secure, d.cfg, limit)
		if err != nil {
			return nil, nil, err
		}
		err = redisLogin(ctx, session, label, username, password)
		if err == nil && db != 0 {
			_, err = redisSend(ctx, session, label, []string{"SELECT", strconv.Itoa(db)})
		}
		if err != nil {
			session.net.End()
			return nil, nil, err
		}
		return session, &fetch.Kept{Net: session.net}, nil
	}, func(session *redisConn, reused bool) error {
		if reused {
			session.limit, session.read = limit, 0
		}
		return use(session)
	})
}

// redisAsk sends the scrape's calls, one by one, and puts each reply in doc:
// INFO's sections in its info, a command's reply under its name.
func redisAsk(ctx context.Context, session *redisConn, label string, calls []redisCall, doc *redisDocument) error {
	// A reply the document cannot take fails the scrape, and its command
	// is what failed it.
	unusable := func(err error) error {
		fetch.TraceUnusable(ctx, err)
		return err
	}
	for _, call := range calls {
		reply, err := redisSend(ctx, session, label, call.args)
		if err != nil {
			return err
		}
		if call.name == "" {
			raw, ok := reply.([]byte)
			if !ok {
				return unusable(fmt.Errorf("%s: the reply is %s, not INFO's text", redisShownCommand(call.args), redisKind(reply)))
			}
			text, err := redisText(raw)
			if err != nil {
				return unusable(fmt.Errorf("%s: %w", redisShownCommand(call.args), err))
			}
			if doc.Info == nil {
				doc.Info = map[string]map[string]any{}
			}
			if parseRedisInfo(text, doc.Info) == 0 && call.section != "" {
				return unusable(fmt.Errorf("INFO %s: the server answered no section; it has none of that name (INFO everything lists those it has)", call.section))
			}
			continue
		}
		value, err := redisJSON(reply, call.shape)
		if err != nil {
			return unusable(fmt.Errorf("%s (request.commands %s): %w", redisShownCommand(call.args), call.name, err))
		}
		if doc.Commands == nil {
			doc.Commands = map[string]any{}
		}
		doc.Commands[call.name] = value
	}
	return nil
}

// redisStillPrimary fails a scrape whose server, the primary the Sentinel
// named, says it is a replica. A Sentinel that was cut off from the others,
// or has not heard of a failover yet, goes on naming the primary before, whose
// numbers would be taken for the primary's. Clients of a Sentinel are told to
// ask the server itself for this reason. The role is INFO's, read in the
// scrape already or asked for here. An account that may not run INFO, whose
// collector sends commands alone, is not told the role, and its server is
// taken at the Sentinel's word.
func redisStillPrimary(ctx context.Context, session *redisConn, label, hostPort, master string, info map[string]map[string]any) error {
	role, known := info["replication"]["role"]
	if !known {
		asked := redisDocument{}
		var refused *redisError
		if err := redisAsk(ctx, session, label, []redisCall{{args: []string{"INFO", "replication"}}}, &asked); errors.As(err, &refused) {
			return nil
		} else if err != nil {
			return err
		}
		role = asked.Info["replication"]["role"]
	}
	if role != "slave" {
		return nil
	}
	err := fmt.Errorf("the Sentinel names %s as the primary of %s, and that server says it is a replica: a failover is under way, or the Sentinel has not heard of one; if this lasts, compare what the other Sentinels answer to SENTINEL GET-MASTER-ADDR-BY-NAME %s", hostPort, master, master)
	fetch.TraceUnusable(ctx, err)
	return err
}

// redisDial makes a connection to address, over TLS when secure. cfg's
// server name is the address's host unless the tls block names one. Every
// read and write on the connection ends at the scrape's deadline, or as
// soon as it is cancelled. Its lookup, connection and
// handshake are the phases of the first command sent on it. Connecting and
// the handshake are retried under request.retry (fetch.ConnectRetried).
//
// An attempt that fails is a request of the trace, CONNECT to label, not
// sent, with the phases timed before it failed (redisNotConnected).
func redisDial(ctx context.Context, address redisAddress, label string, secure bool, cfg *tls.Config, limit int64) (*redisConn, error) {
	attempts := 0
	return fetch.ConnectRetried(ctx, func(attempt context.Context) (*redisConn, error) {
		began := time.Now()
		session, phases, err := redisDialOnce(ctx, attempt, address, secure, cfg, limit)
		if err != nil {
			redisNotConnected(ctx, label, began, err, phases, attempts)
		}
		attempts++
		return session, err
	})
}

// redisNotConnected records CONNECT to label, begun at began, as a request
// not sent, failed with err after phases, under request.retry the attempt
// it was: a connection refused, timed out, refused by the target lists or
// whose TLS handshake failed shows in a debug report's timeline and the
// trip's spans, rather than nothing.
func redisNotConnected(ctx context.Context, label string, began time.Time, err error, phases []fetch.TracedPhase, attempt int) {
	fetch.TraceUnsent(ctx, "CONNECT", label, nil, began, "error: "+err.Error(), phases, attempt)
}

// redisFirstLabel is the label of the first connection of c's scrape: to
// the Sentinel, of a collector that asks one, or else to the server.
func redisFirstLabel(c *model.Collector, address redisAddress, secure bool) string {
	if own := redisRequest(c); own.Sentinel == nil {
		return redisURL(address, secure, own.DB)
	}
	return redisSentinelURL(address, secure)
}

// redisSentinelURL is the label of the requests to a Sentinel, which has
// no database.
func redisSentinelURL(address redisAddress, secure bool) string {
	return strings.TrimSuffix(redisURL(address, secure, 0), "/0")
}

// redisDialOnce is an attempt of redisDial, which attempt bounds; the
// connection's reads and writes end with ctx. It gives the phases timed
// of an attempt that failed.
func redisDialOnce(ctx, attempt context.Context, address redisAddress, secure bool, cfg *tls.Config, limit int64) (*redisConn, []fetch.TracedPhase, error) {
	timedCtx, timing := fetch.WithConnTiming(attempt)
	dialer := &net.Dialer{}
	conn, err := fetch.PolicyDialer(fetch.SocketDial(dialer.DialContext))(timedCtx, "tcp", address.hostPort)
	if err != nil {
		if !errors.Is(err, fetch.ErrTargetRefused) {
			err = fetch.NetFailure(attempt, fmt.Errorf("connecting to %s: %w", address.hostPort, err))
		}
		return nil, timing.Phases(), err
	}
	stop := fetch.BindDeadline(ctx, conn)
	if secure {
		own := cfg.Clone()
		if own.ServerName == "" {
			own.ServerName = address.host
		}
		tlsConn := tls.Client(conn, own)
		if err := timing.Handshake("tls", func() error { return tlsConn.HandshakeContext(attempt) }); err != nil {
			stop()
			_ = conn.Close()
			return nil, timing.Phases(), fetch.NetFailure(attempt, fmt.Errorf("TLS handshake with %s: %w", address.hostPort, err))
		}
		conn = tlsConn
	}
	// The connection's phases are the first command's, sent on it next.
	fetch.TraceNextPhases(ctx, timing.Phases())
	session := newRedisConn(conn, limit)
	session.net.Stop = stop
	return session, nil, nil
}

// redisLogin sends AUTH, with the username when there is one, when there
// is a password.
func redisLogin(ctx context.Context, session *redisConn, label, username, password string) error {
	if password == "" {
		return nil
	}
	args := []string{"AUTH", password}
	if username != "" {
		args = []string{"AUTH", username, password}
	}
	_, err := redisSend(ctx, session, label, args)
	return err
}

// redisAskSentinel asks the Sentinel at address which server is the
// primary of s.Master now (SENTINEL GET-MASTER-ADDR-BY-NAME), and what it
// knows of that primary (SENTINEL MASTER): its fields, each number a JSON
// number as INFO's are, and the address read, as the document's sentinel
// holds them. The Sentinel's connection is its own, logged in with the
// Sentinel's account, and given back before the primary is dialed. It answers
// the bytes the Sentinel's replies took of the response limit.
func redisAskSentinel(ctx context.Context, d *redisDialer, limit int64, s RedisSentinel) (primary redisAddress, view map[string]any, used int64, err error) {
	var password string
	if s.PasswordFile != "" {
		if password, err = fetch.RequiredCredential("request.sentinel.password_file", s.PasswordFile); err != nil {
			return primary, nil, 0, err
		}
	}
	label := redisSentinelURL(d.address, d.secure)
	err = d.use(ctx, label, limit, s.Username, password, 0, func(session *redisConn) error {
		primary, view, err = redisPrimary(ctx, session, label, d.address, s.Master)
		used = session.read
		return err
	})
	return primary, view, used, err
}

// redisPrimary asks a Sentinel, at address, the primary of master.
func redisPrimary(ctx context.Context, session *redisConn, label string, address redisAddress, master string) (redisAddress, map[string]any, error) {
	var primary redisAddress
	ask := []string{"SENTINEL", "GET-MASTER-ADDR-BY-NAME", master}
	reply, err := redisSend(ctx, session, label, ask)
	if err != nil {
		return primary, nil, err
	}
	unusable := func(err error) (redisAddress, map[string]any, error) {
		fetch.TraceUnusable(ctx, err)
		return primary, nil, err
	}
	pair, ok := reply.([]any)
	if reply == nil || (ok && len(pair) == 0) {
		return unusable(fmt.Errorf("the Sentinel at %s knows no primary named %q; SENTINEL MASTERS lists those it watches", address.hostPort, master))
	}
	var host, port []byte
	if ok && len(pair) == 2 {
		host, _ = pair[0].([]byte)
		port, _ = pair[1].([]byte)
	}
	if host == nil || port == nil {
		return unusable(fmt.Errorf("%s: the reply is %s, not the primary's address and port", redisShownCommand(ask), redisKind(reply)))
	}
	if primary, err = parseRedisTarget(net.JoinHostPort(string(host), string(port))); err != nil {
		return unusable(fmt.Errorf("%s: the Sentinel answered an address that is none: %w", redisShownCommand(ask), err))
	}
	ask = []string{"SENTINEL", "MASTER", master}
	if reply, err = redisSend(ctx, session, label, ask); err != nil {
		return primary, nil, err
	}
	view, err := redisObject(reply)
	if err != nil {
		return primary, nil, fmt.Errorf("%s: %w", redisShownCommand(ask), err)
	}
	for name, value := range view {
		if text, ok := value.(string); ok {
			view[name] = redisInfoScalar(text)
		}
	}
	view["address"] = primary.hostPort
	return primary, view, nil
}

// redisSend sends one command and reads its reply, recording both in a
// debug report's trace. An error reply fails the scrape, with the server's
// words.
func redisSend(ctx context.Context, session *redisConn, label string, args []string) (any, error) {
	shown := redisShownCommand(args)
	fetch.TraceRequest(ctx, args[0], label, http.Header{"Redis-Command": {shown}}, "", false)
	fetch.CountType(ctx, "commands_total", "", 1)
	reply, err := session.do(args)
	if err != nil {
		err = fetch.NetFailure(ctx, fmt.Errorf("%s: %w", shown, err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		fetch.CountType(ctx, "command_errors_total", "", 1)
		return nil, err
	}
	if failed, ok := reply.(*redisError); ok {
		fetch.CountType(ctx, "command_errors_total", "", 1)
		err := fmt.Errorf("%s: %w", shown, failed)
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		fetch.TraceFacts(ctx, fetch.NameFact("redis.reply.type", "error"))
		return nil, err
	}
	fetch.TraceOutcome(ctx, redisKind(reply))
	fetch.TraceFacts(ctx, redisReplyFacts(reply)...)
	return reply, nil
}

// redisReplyFacts are what a command's span tells of its reply
// (TracedRequest.Facts): its type, and a bulk string's bytes or an array's
// elements. They never tell what it holds, not even an integer's value,
// which is the server's data.
func redisReplyFacts(reply any) []fetch.TraceFact {
	switch v := reply.(type) {
	case nil:
		return []fetch.TraceFact{fetch.NameFact("redis.reply.type", "nil")}
	case int64:
		return []fetch.TraceFact{fetch.NameFact("redis.reply.type", "integer")}
	case redisSimple:
		return []fetch.TraceFact{fetch.NameFact("redis.reply.type", "simple_string")}
	case []byte:
		return []fetch.TraceFact{fetch.NameFact("redis.reply.type", "bulk_string"), fetch.IntFact("redis.reply.bytes", len(v))}
	case []any:
		return []fetch.TraceFact{fetch.NameFact("redis.reply.type", "array"), fetch.IntFact("redis.reply.elements", len(v))}
	}
	return nil
}

// checkRedisFiles reads the files a scrape reads, for --dry-run: the
// password file and the tls block's files when the collector sets one, or
// those a static target names of its own, and the collector's Sentinel's
// password file. Loading the configuration reads none of them, since a
// file may be mounted after the exporter starts.
func checkRedisFiles(c *model.Collector, t *model.StaticTarget) []string {
	warnings := fetch.AccountFileWarnings(c, t)
	if s := redisRequest(c).Sentinel; s != nil && s.PasswordFile != "" && t == nil {
		password, err := fetch.ReadCredentialFile(s.PasswordFile)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("collector %q: request.sentinel.password_file: %v; a scrape would fail on it now (the file is read at each scrape, so one put in place later is used then)", c.Name, err))
		case password == "":
			warnings = append(warnings, fmt.Sprintf("collector %q: request.sentinel.password_file %s is empty; a scrape would fail on it now (the file is read at each scrape, so one put in place later is used then)", c.Name, s.PasswordFile))
		}
	}
	return warnings
}

// redisSchemaRule is what a redis collector's request is held to beyond its
// keys, as the exporter holds it (validateRedisRequest): username only
// beside password_file, since an ACL user logs in with both. "" is a key
// left out to the exporter, so each is "written" when it is something else
// (SchemaWrittenKey).
func redisSchemaRule() map[string]any {
	return map[string]any{"if": schemarule.WrittenKey("username"), "then": schemarule.WrittenKey("password_file")}
}

// redisTemplates are the arguments of a redis collector's commands, sent as
// values, as a sql collector's args are; a command's name takes no
// placeholder.
func redisTemplates(c *model.Collector, _ fetch.RequestOverrides) []fetch.TemplateField {
	var out []fetch.TemplateField
	for i, cmd := range redisRequest(c).Commands {
		for j, arg := range cmd.Command {
			if j > 0 && fetch.HasPathParams(arg) {
				out = append(out, fetch.TemplateField{Where: fmt.Sprintf("request.commands[%d].command[%d]", i, j), Text: arg, Kind: "arg"})
			}
		}
	}
	return out
}

// redisKeyRules is what the configuration schema says of a redis
// collector's own keys.
func redisKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"db":                     {"description": "redis: the logical database SELECTed after logging in, numbered from 0. Defaults to 0. See docs/REDIS.md."},
		"info_sections":          {"description": "redis: the sections of INFO the document holds, each asked for with an INFO of its own, such as [server, memory, keyspace]. Left out, INFO's default sections, unless request.commands is set, when no INFO is sent. See docs/REDIS.md#what-a-scrape-reads."},
		"info_sections[]":        {"pattern": redisInfoSectionPattern, "description": "A section of INFO, in lower case, as the server names it: server, clients, memory, persistence, stats, replication, cpu, commandstats, errorstats, latencystats, cluster, keyspace, or all or everything."},
		"commands":               {"description": "redis: read-only commands whose replies the document holds under .commands.<name>, such as {name: queue_len, command: [LLEN, jobs]}. Only the commands docs/REDIS.md#commands lists are taken. See docs/REDIS.md#commands."},
		"commands[]":             {"required": []string{"name", "command"}},
		"commands[].name":        {"pattern": redisCommandNamePattern, "description": "The name the reply is put under in the document's commands: letters, digits and _, not starting with a digit, unique among the collector's commands."},
		"sentinel":               {"required": []string{"master"}, "if": schemarule.WrittenKey("username"), "then": schemarule.WrittenKey("password_file"), "description": "redis: the target is a Sentinel, asked which server is the primary of master now (SENTINEL GET-MASTER-ADDR-BY-NAME); the scrape reads that server, held to the target lists as the target is, and the document's sentinel holds what the Sentinel knows of it (SENTINEL MASTER). See docs/REDIS.md#sentinel."},
		"sentinel.master":        {"minLength": 1, "not": schemarule.OnlyBlanks(), "description": "The name the Sentinels know the primary by, as sentinel.conf's sentinel monitor names it, such as mymaster. No placeholder."},
		"sentinel.username":      {"description": "The Sentinel's ACL user, which logs in with sentinel.password_file. The servers' account is request.username's."},
		"sentinel.password_file": {"not": schemarule.OnlyBlanks(), "description": "The file of the Sentinel's password (sentinel.conf's requirepass), read at every scrape, sent with AUTH before the Sentinel is asked. The servers' password is request.password_file's."},
		"commands[].command":     {"minItems": 1, "description": "The command and its arguments, such as [LLEN, jobs] or [XINFO, GROUPS, events]. An argument after the command's name, and its subcommand, may contain {{param_name}} placeholders, sent as written, whatever they hold."},
	}
}
