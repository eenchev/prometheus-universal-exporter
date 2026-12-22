package sshexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/sshclient"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The sshexec request type runs one fixed command on a host over SSH. It
// hands what the command wrote to stdout to the decoder and the transforms,
// as an http answer's body is handed to them and as tcp hands its answer:
// the output of df, uptime, systemctl is-active, or a script of the host's
// own, read by regex, text, csv or prometheus.
//
//	request:
//	  type: sshexec
//	  command: [df, -P, /]                            # required: program and arguments
//	  username: metrics                               # required
//	  private_key_file: /etc/exporter/ssh/id_ed25519  # and/or password_file
//	  known_hosts_file: /etc/exporter/ssh/known_hosts # required
//	  success_exit_codes: [0, 1]                      # optional: [0] when left out
//
// The probe's target is the host, host:port or ssh://host:port, with port
// 22 when the port is left out, as for an sshfile collector. The connection
// is sshfile's (internal/fetch/sshclient/conn.go, internal/fetch/sshclient/target.go), with the same settings: the
// host's key, always verified against known_hosts_file, the private key,
// its passphrase and the password, keepalives, the idle timeout,
// max_open_connections and the target policy. Each connection is kept and
// shared by the scrapes reaching the host with the same settings. Each
// scrape opens one session on it and runs the command there.
//
// The command is a list, never a line a shell reads: the program (an
// absolute path, or a bare name the account's PATH finds) and its
// arguments. sshd hands the command line to the account's shell, so the
// exporter writes every word in single quotes, with a ' in it as '\''. The
// shell then makes each the one word it was in the list, whatever it holds:
// no part of it is a variable, a glob, a separator or a redirection. An
// argument may hold {{param_name}} placeholders, filled from the probe.
// Their values may hold only the characters tcp's send accepts (lineValue),
// so a value adds no word, and nothing a forced command's wrapper could
// split on. A value also may not begin its argument with a -, an option to
// the program, or have .. as a path component. The program takes no
// placeholders, and a static target changes nothing of the command, only
// the account and the credentials it runs with.
//
// stdout is read against the response limit as it arrives, and the scrape
// fails as over the limit at the first byte past it. The first
// sshExecStderrBytes of stderr are kept for the error and the debug report.
// The exit status decides the result. 0, or one of success_exit_codes, is a
// success. Anything else, including a signal, fails the scrape with the
// status and the start of stderr. A probe's caller is not shown stderr,
// since it may quote what a file on the host holds. At the scrape's
// deadline the command is sent KILL and its session closed. If a session
// does not end within AbandonGrace, as with a forced command, its
// connection is retired and closed once the other scrapes' sessions on it
// end.
//
// No environment is sent. OpenSSH accepts only the variables its AcceptEnv
// names, which by default are none, so a request would fail or, worse, be
// ignored on some hosts and not others. The type links x/crypto's SSH
// client but not the SFTP client.

// SSHExecConfig is an sshexec collector's own request keys: the command,
// its program first, and the exit statuses that are a success, 0 alone
// when empty.
type SSHExecConfig struct {
	Command          []string `yaml:"command,omitempty"`
	SuccessExitCodes []int    `yaml:"success_exit_codes,omitempty"`
}

// sshExecRequest is an sshexec collector's own request keys: the zero
// SSHExecConfig of a collector built in code whose request has not been
// validated, which sets them (ValidateRequest).
func sshExecRequest(c *model.Collector) SSHExecConfig {
	own, _ := c.Request.Own.(SSHExecConfig)
	return own
}

// sshExecConns are the connections of sshexec collectors, kept apart from
// sshfile's (internal/fetch/sshclient/conn.go); nothing is attached to them, each command having
// a session of its own.
var sshExecConns = sshclient.NewConnCache(fetch.RequestTypeSSHExec, nil, "")

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:    fetch.RequestTypeSSHExec,
		Article: "an",
		Fields: []string{
			"retry", "max_response_bytes",
			"username", "private_key_file", "password_file",
			"passphrase_file", "known_hosts_file", "keepalive_interval", "keepalive_count_max", "idle_timeout", "max_open_connections",
			"allowed_targets", "denied_targets",
		},
		Config:            SSHExecConfig{},
		KeyRules:          sshExecKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		// A static target changes the account and the credentials alone:
		// the command is the collector's, whoever's host it runs on.
		TargetFields: []string{
			"retry", "timeout",
			"username", "private_key_file", "passphrase_file", "password_file",
		},
		Requester:  sshExecRequester{},
		TargetHint: sshclient.TargetHint,
		AnswerHint: "Paste what the command writes to its standard output",
		Templates:  sshExecTemplates,
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, "the arguments of its request.command or its label values")
		},
		SchemaRule:         sshExecSchemaRule,
		CheckTargetRequest: sshclient.CheckTargetAccount,
		Stage:              "ssh",
		CheckFiles:         sshclient.CheckFiles,
		Follow:             sshExecConns.Follow,
		CloseConnections:   sshExecConns.CloseAll,
		Connections:        sshExecConns.CollectorConnections,
		ConnectionLimit:    sshExecConns.LimitCounts,
		Families: []string{
			"http_exporter_sshexec_connections", "http_exporter_sshexec_connects_total",
			"http_exporter_sshexec_limit_waits_total", "http_exporter_sshexec_limit_failures_total",
		},
	})
	fetch.TemplateEscapers[sshExecWordKind] = escapeSSHExecValue
	fetch.TemplateLeadRules[sshExecWordKind] = sshExecLeadRule
	fetch.TemplateFilledRules[sshExecWordKind] = sshExecDotDotRule
}

// sshExecRequester is the sshexec request type's Requester.
type sshExecRequester struct{}

// Validate checks an sshexec collector's request and fills in its defaults.
func (sshExecRequester) Validate(c *model.Collector) error {
	return validateSSHExecRequest(c)
}

// Fetch performs one request of an sshexec collector.
func (sshExecRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	return fetchSSHExec(ctx, target, c, overrides)
}

// CheckTarget checks an sshexec collector's target.
func (sshExecRequester) CheckTarget(_ *model.Collector, target string, _ bool) error {
	_, err := sshclient.ParseTarget(fetch.RequestTypeSSHExec, target)
	return err
}

// Label is the url label of an sshexec request: ssh://host:port, as
// sshfile's is sftp://host:port and the file.
func (sshExecRequester) Label(target string, _ *model.Collector, _ fetch.RequestOverrides) (string, error) {
	address, err := sshclient.ParseTarget(fetch.RequestTypeSSHExec, target)
	if err != nil {
		return "", err
	}
	return sshExecURL(address), nil
}

// Method is the http_method label of an sshexec request.
func (sshExecRequester) Method(*model.Collector, fetch.RequestOverrides) string { return sshExecMethod }

// Display renders an sshexec target for logs and labels.
func (sshExecRequester) Display(target string) string {
	return sshclient.Display(fetch.RequestTypeSSHExec, target)
}

// sshExecMethod is the http_method label of every sshexec scrape.
const sshExecMethod = "EXEC"

// sshExecWordKind is the kind of templated field an argument of the
// command is (TemplateEscapers).
const sshExecWordKind = "shell_word"

// sshExecStderrBytes is how much of what a command writes to stderr is
// kept, for its error and the debug report; the rest is read and dropped,
// so a command that writes much there is not held up.
const sshExecStderrBytes = 2 << 10

// sshExecStderrShown is how much of the stderr kept a failure's text shows,
// so that the status and the host still fit the bound on a failure's text
// (model.MaxFailureBytes).
const sshExecStderrShown = 1 << 10

// sshExecMaxCommand is the most bytes of the command as the configuration
// writes it, its words and their placeholders: a command is a program and a
// few arguments.
const sshExecMaxCommand = 64 << 10

// sshExecTimeout bounds a scrape with no deadline of its own.
const sshExecTimeout = 30 * time.Second

// sshExecValueRule is why a placeholder's value in an argument is held to
// lineValue.
const sshExecValueRule = "a value written into an argument of request.command may hold only letters, digits and . _ - : / @ + = , %, so that it stays the one argument it is written in, whatever splits the command line on the host"

func validateSSHExecRequest(x *model.Collector) error {
	own := sshExecRequest(x)
	if len(own.Command) == 0 {
		return fmt.Errorf("collector %q request.command is required for request.type sshexec: the program to run on the host and its arguments, as a list, such as [df, -P, /]", x.Name)
	}
	if err := checkSSHExecProgram(own.Command[0]); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	size := 0
	for i, word := range own.Command {
		size += len(word)
		if strings.ContainsRune(word, 0) {
			return fmt.Errorf("collector %q request.command[%d] holds a NUL byte, which no argument of a program can", x.Name, i)
		}
		if i == 0 {
			continue
		}
		placeholders, err := (fetch.TemplateField{Where: fmt.Sprintf("request.command[%d]", i), Text: word, Kind: sshExecWordKind}).Parse()
		if err != nil {
			return fmt.Errorf("collector %q %w", x.Name, err)
		}
		// A default is held to what a probe's value is, here rather than at
		// every scrape that leaves the parameter out.
		defaults := 0
		for _, p := range placeholders {
			if !p.HasDefault {
				continue
			}
			defaults++
			if character, refused := fetch.LineValueRefused(p.Default); refused {
				return fmt.Errorf("collector %q request.command[%d]: the default of %s holds %s; %s", x.Name, i, p.Name, character, sshExecValueRule)
			}
			if hasDotDot(p.Default) {
				return fmt.Errorf("collector %q request.command[%d]: the default of %s has .. as a path component, which a value written into an argument of request.command may not", x.Name, i, p.Name)
			}
			if p.Start == 0 && strings.HasPrefix(p.Default, "-") {
				return fmt.Errorf("collector %q request.command[%d]: the default of %s begins with -, and begins the argument, which the program would read as an option; a value that begins an argument of request.command may not begin with -", x.Name, i, p.Name)
			}
		}
		// And so are the defaults together (sshExecDotDotRule), where every
		// placeholder of the argument has one.
		if defaults > 0 && defaults == len(placeholders) {
			field := fetch.TemplateField{Where: fmt.Sprintf("request.command[%d], as its placeholders' defaults fill it", i), Text: word, Kind: sshExecWordKind}
			if _, err := field.RenderParsed(placeholders, nil); err != nil {
				return fmt.Errorf("collector %q %w", x.Name, err)
			}
		}
	}
	if size > sshExecMaxCommand {
		return fmt.Errorf("collector %q request.command is %d bytes, more than the %d an sshexec collector may run; it is a program and its arguments", x.Name, size, sshExecMaxCommand)
	}
	if own.SuccessExitCodes != nil && len(own.SuccessExitCodes) == 0 {
		return fmt.Errorf("collector %q request.success_exit_codes is empty, which no exit status would be a success of; list the exit statuses that are, such as [0, 1], or leave it out for [0]", x.Name)
	}
	for i, code := range own.SuccessExitCodes {
		if code < 0 || code > 255 {
			return fmt.Errorf("collector %q request.success_exit_codes[%d] is %d; an exit status is a number from 0 to 255", x.Name, i, code)
		}
	}
	return sshclient.ValidateConnection(x, "the command runs as")
}

// checkSSHExecProgram checks the program: it must be written, with no
// placeholder and no control character, and be either an absolute path or a
// bare name, which the account's PATH finds. A relative path with a / in it
// would be resolved from the account's home directory, which the exporter
// cannot see, so it is refused.
func checkSSHExecProgram(program string) error {
	switch {
	case strings.TrimSpace(program) == "":
		return errors.New("request.command[0], the program, is empty or blanks alone; name the program, as an absolute path or a bare name the account's PATH finds")
	case strings.Contains(program, "{{"):
		return fmt.Errorf("request.command[0] %q has a placeholder; the program is run as it is written, and only its arguments take placeholders", program)
	case strings.IndexFunc(program, unicode.IsControl) >= 0:
		return fmt.Errorf("request.command[0] %q holds a control character, which no program's name does", program)
	case !strings.HasPrefix(program, "/") && strings.Contains(program, "/"):
		return fmt.Errorf("request.command[0] %q is a relative path; write the program as an absolute path, such as /usr/local/bin/check, or as a bare name the account's PATH finds, such as df", program)
	}
	return nil
}

// sshExecTemplates are the arguments of a collector's command that hold a
// placeholder.
func sshExecTemplates(c *model.Collector, _ fetch.RequestOverrides) []fetch.TemplateField {
	var out []fetch.TemplateField
	for i, word := range sshExecRequest(c).Command {
		if i > 0 && fetch.HasPathParams(word) {
			out = append(out, fetch.TemplateField{Where: fmt.Sprintf("request.command[%d]", i), Text: word, Kind: sshExecWordKind})
		}
	}
	return out
}

// escapeSSHExecValue refuses a value lineValue does not take, and one that
// has .. as a path component. The value is not quoted here: the whole
// argument is, once it is filled in (sshExecLine).
func escapeSSHExecValue(where, name, value string) (string, error) {
	if character, refused := fetch.LineValueRefused(value); refused {
		return "", fmt.Errorf("%s: the value of %s holds %s; %s", where, name, character, sshExecValueRule)
	}
	if hasDotDot(value) {
		return "", fmt.Errorf("%s: the value of %s has .. as a path component, which would name a file outside the directory the argument is meant to stay in; a value written into an argument of request.command may not", where, name)
	}
	return value, nil
}

// hasDotDot reports whether value has .. as a path component: it is ..,
// begins with ../, ends with /.., or contains /../. A program given a path a
// probe chose reads or lists what it names. This keeps a value under a
// directory the configuration writes, as in /var/log/app/{{param_file}}.
func hasDotDot(value string) bool {
	return value == ".." || strings.HasPrefix(value, "../") || strings.HasSuffix(value, "/..") || strings.Contains(value, "/../")
}

// sshExecDotDotRule refuses an argument whose values together make a ..
// path component that none of them is alone: . and . in
// {{param_a}}{{param_b}}, or . after a dot the configuration wrote, as in
// .{{param_a}}. A .. the configuration writes itself, as in
// ../{{param_file}}, is the configuration's own and not refused here.
func sshExecDotDotRule(where, text string, placeholders []fetch.PathPlaceholder, filled string) error {
	var written strings.Builder
	previous := 0
	for _, p := range placeholders {
		written.WriteString(text[previous:p.Start])
		written.WriteByte('x')
		previous = p.End
	}
	written.WriteString(text[previous:])
	if dotDots(filled) > dotDots(written.String()) {
		return fmt.Errorf("%s: its values make .. a path component of the argument, which would name a file outside the directory the argument is meant to stay in; the values written into an argument of request.command may not", where)
	}
	return nil
}

// dotDots counts the path components of word that are ..
func dotDots(word string) int {
	n := 0
	for part := range strings.SplitSeq(word, "/") {
		if part == ".." {
			n++
		}
	}
	return n
}

// sshExecLeadRule refuses a value that begins its argument with a -: the
// program would read the argument as an option, and an option can make a
// program read a file it names, or write one, whatever the placeholder was
// meant to name. A - after something the configuration wrote, as in
// --unit={{param_unit}}, is part of a value.
func sshExecLeadRule(where, name, written string) error {
	if strings.HasPrefix(written, "-") {
		return fmt.Errorf("%s: the value of %s begins with -, and begins the argument, which the program would read as an option; a value that begins an argument of request.command may not begin with -", where, name)
	}
	return nil
}

// sshExecWords are the words of a scrape's command, the placeholders of
// its arguments filled in from params.
func sshExecWords(c *model.Collector, params map[string]string) ([]string, error) {
	command := sshExecRequest(c).Command
	words := make([]string, len(command))
	for i, word := range command {
		if i == 0 || !fetch.HasPathParams(word) {
			words[i] = word
			continue
		}
		filled, err := fetch.TemplateField{Where: fmt.Sprintf("request.command[%d]", i), Text: word, Kind: sshExecWordKind}.Render(params)
		if err != nil {
			return nil, err
		}
		words[i] = filled
	}
	return words, nil
}

// sshExecLine returns the command line sent for words. Each word is in
// single quotes, and a single quote in it is written as closing quote,
// escaped quote, opening quote, so a POSIX shell makes each the one word it
// is, whatever it holds.
func sshExecLine(words []string) string {
	var b strings.Builder
	for i, word := range words {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteByte('\'')
		b.WriteString(strings.ReplaceAll(word, `'`, `'\''`))
		b.WriteByte('\'')
	}
	return b.String()
}

// sshExecURL is the url label and the trace's URL of a scrape.
func sshExecURL(address sshclient.Address) string {
	return "ssh://" + address.HostPort
}

// sshExecSuccess says whether a command's exit status is a success: 0, or
// one of success_exit_codes when they are set.
func sshExecSuccess(c *model.Collector, status int) bool {
	codes := sshExecRequest(c).SuccessExitCodes
	if len(codes) == 0 {
		return status == 0
	}
	return slices.Contains(codes, status)
}

// fetchSSHExec runs a scrape's command on the target host and answers what
// it wrote to stdout.
func fetchSSHExec(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := sshclient.ParseTarget(fetch.RequestTypeSSHExec, target)
	if err != nil {
		return nil, err
	}
	words, err := sshExecWords(c, overrides.Params)
	if err != nil {
		return nil, err
	}
	line := sshExecLine(words)
	ctx, cancel := fetch.NetBudget(ctx, overrides, sshExecTimeout)
	defer cancel()
	settings := sshclient.SettingsOf(c, overrides)
	// The host's name now; the address each connection is made to when it
	// is made, as an http request's connections are checked.
	if settings.Policy != nil {
		if _, err := settings.Policy.Check(ctx, address.Host, false); err != nil {
			fetch.TraceRefused(ctx, "ssh://"+address.HostPort, err)
			return nil, err
		}
	}
	key := sshclient.ConnKey{Address: address.HostPort, Host: address.Host, Settings: settings}
	run, err := runExec(sshExecConns, ctx, key, c, line, sshExecURL(address))
	if err != nil {
		return nil, sshclient.OnHost(err, address.HostPort)
	}
	if !sshExecSuccess(c, run.status) {
		return nil, sshExecFailure(c, address.HostPort, run)
	}
	return &fetch.HTTPResponse{
		StatusCode: http.StatusOK,
		NoStatus:   true,
		// No Content-Type: the decoder is decoder.type, or what the body
		// reads as, as for a file whose extension says nothing.
		Headers:   http.Header{},
		Body:      run.stdout,
		Target:    target,
		Collector: c.Name,
		Duration:  time.Since(start),
	}, nil
}

// sshExecRun is what a command did: what it wrote to stdout, the start of
// what it wrote to stderr, and its exit status, or the signal that ended
// it, with status -1.
type sshExecRun struct {
	stdout []byte
	stderr string
	status int
	signal string
}

// outcome is how a debug report's request section ends for a run.
func (r *sshExecRun) outcome() string {
	how := "exited with " + strconv.Itoa(r.status)
	if r.signal != "" {
		how = "was killed by signal " + r.signal
	}
	outcome := fmt.Sprintf("%s, read %d bytes", how, len(r.stdout))
	if r.stderr != "" {
		outcome += "; stderr: " + fetch.RedactText(r.stderr)
	}
	return outcome
}

// facts are what a span tells of a run (TracedRequest.Facts): its exit
// status, -1 for one a signal killed, and how many bytes it wrote to stdout
// and to stderr, never what it wrote, which the outcome quotes.
func (r *sshExecRun) facts() []fetch.TraceFact {
	return []fetch.TraceFact{
		fetch.IntFact("process.exit.code", r.status),
		fetch.IntFact("sshexec.stdout.bytes", len(r.stdout)),
		fetch.IntFact("sshexec.stderr.bytes", len(r.stderr)),
	}
}

// sshExecFailure returns the error of a command whose exit status is not a
// success: the status or signal, and the start of stderr. Anything in it
// that reads as a credential is masked, as in all text the exporter did not
// write.
func sshExecFailure(c *model.Collector, hostPort string, r *sshExecRun) error {
	how := "exited with " + strconv.Itoa(r.status)
	if r.signal != "" {
		how = "was killed by signal " + r.signal
	}
	if codes := sshExecRequest(c).SuccessExitCodes; len(codes) > 0 && r.signal == "" {
		how += fmt.Sprintf(", which request.success_exit_codes %v does not list", codes)
	}
	if r.stderr == "" {
		return fmt.Errorf("the command on %s %s, and wrote nothing to stderr", hostPort, how)
	}
	// stderr is the operator's: it may say what a file holds, as an option
	// that reads one and quotes its first line in a complaint does, and a
	// probe's caller is not told what the host's files hold.
	return model.WithOperatorDetail(
		model.Errorf("the command on %s %s; its stderr began: %s", hostPort, how, model.Shown(fetch.RedactText(r.stderr), sshExecStderrShown)),
		fmt.Sprintf("the command on %s %s; what it wrote to stderr is in the exporter's log", hostPort, how))
}

// runExec runs line on a connection for key, in its own session, within ctx. If
// a session cannot be opened because the connection was lost, it is opened
// once more on a new connection while ctx lasts. A command whose exec
// request was written is never sent again, since the host may have run it.
// shown is what a debug probe's request section shows of the host.
func runExec(c *sshclient.ConnCache, ctx context.Context, key sshclient.ConnKey, x *model.Collector, line, shown string) (*sshExecRun, error) {
	limit := fetch.ResponseLimit(x)
	for attempt := 0; ; attempt++ {
		entry, reused, err := c.Get(ctx, key, x.Name, x.Request.MaxOpenConnections)
		sshclient.TraceSSH(ctx, sshExecMethod, key, shown, http.Header{"Ssh-Command": {model.CutTo(line, model.MaxFailureBytes, false)}}, entry, reused, err)
		if err != nil {
			return nil, err
		}
		es := &sshExecSession{}
		done := make(chan sshExecDone, 1)
		go func() {
			if hook := sshclient.BeforeRead.Load(); hook != nil {
				(*hook)()
			}
			var result sshExecDone
			result.err = fetch.PanicToError(func() (err error) {
				result.run, result.started, err = es.run(entry.Client, line, limit)
				return err
			})
			done <- result
		}()
		var result sshExecDone
		select {
		case result = <-done:
			if _, ok := errors.AsType[*sshExecStalledError](result.err); ok {
				retireStalled(c, entry)
			}
			c.Release(entry)
		case <-ctx.Done():
			abandonExec(c, entry, es, done)
			err = fmt.Errorf("running the command on %s: %w", key.Address, ctx.Err())
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		if result.err != nil && !result.started && attempt == 0 && ctx.Err() == nil && sshclient.Lost(entry, result.err) {
			c.Drop(entry, "lost")
			fetch.TraceFailedOutcome(ctx, "the connection was lost: "+result.err.Error())
			continue
		}
		if result.err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+result.err.Error())
			return nil, result.err
		}
		fetch.TraceOutcome(ctx, result.run.outcome())
		fetch.TraceFacts(ctx, result.run.facts()...)
		return result.run, nil
	}
}

// sshExecDone is what a session's run returned.
type sshExecDone struct {
	run     *sshExecRun
	started bool
	err     error
}

// abandonExec gives up a scrape's command at its deadline. The command is
// sent KILL and its session closed, which ends it on a server that answers,
// and the run is given AbandonGrace to return. A session that has not
// ended by then is one the host will not end: OpenSSH refuses a signal to a
// forced command, and answers the close only after the command has exited.
// Its connection is retired rather than dropped (retireStalled), so the
// other scrapes' commands on it can finish, unless the host answers nothing
// at all: a connection that is gone is dropped, and a scrape already waiting
// on it makes another. The connection is released when
// the run returns, or when it is retired.
func abandonExec(c *sshclient.ConnCache, entry *sshclient.Conn, es *sshExecSession, done <-chan sshExecDone) {
	es.abandon()
	// The grace is started here, by the scrape, not by the goroutine that
	// outlives it, which would read AbandonGrace while a test sets it.
	grace := time.NewTimer(sshclient.AbandonGrace.Get())
	var alive atomic.Bool
	go func() {
		if _, _, err := entry.Client.SendRequest("keepalive@openssh.com", true, nil); err == nil {
			alive.Store(true)
		}
	}()
	go func() {
		defer grace.Stop()
		select {
		case <-done:
			c.Release(entry)
		case <-grace.C:
			if alive.Load() {
				retireStalled(c, entry)
			} else {
				c.Drop(entry, "stalled")
			}
			c.Release(entry)
			<-done
		}
	}()
}

// retireStalled forgets a connection whose session could not be ended at
// its scrape's deadline, so no scrape opens another session on it. It
// leaves the connection open for the sessions other scrapes have on it. It
// is closed when the last of them ends (release), each bounded by its
// scrape's deadline and AbandonGrace. The caller lets go of the stalled
// session's hold, since only closing its connection ends that session,
// which leaves the command on the host to end on its own. Logged once per
// connection.
func retireStalled(c *sshclient.ConnCache, entry *sshclient.Conn) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if entry.Retired {
		return
	}
	if c.Entries[entry.Key] == entry {
		delete(c.Entries, entry.Key)
	}
	entry.Retired = true
	sshclient.Event("retired: stalled", entry.Key.Address)
	slog.Default().Warn("an sshexec command did not end when its scrape ended it, at its deadline or at the response limit; its connection takes no new session and is closed once the commands of other scrapes on it have ended. A host that refuses the signal, as OpenSSH does for a forced command, leaves the command running: bound it with timeout on the host", "address", entry.Key.Address, "user", entry.Key.Username)
}

// sshExecSession is the session a command runs in, which abandon ends from
// another goroutine, before the session is opened or after.
type sshExecSession struct {
	mu        sync.Mutex
	session   *ssh.Session
	abandoned bool
}

// opened notes the session once it is opened, and closes it at once when
// the scrape has been abandoned meanwhile.
func (e *sshExecSession) opened(session *ssh.Session) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.abandoned {
		go func() { _ = session.Close() }()
		return false
	}
	e.session = session
	return true
}

// abandon sends the command KILL and closes its session. OpenSSH's sshd
// passes the signal on from 8.1, but refuses it to a forced command, and
// answers the close only once the command has exited, so a session may
// outlive both (abandonExec). Each is sent apart, since a request waits for
// the connection.
func (e *sshExecSession) abandon() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.abandoned = true
	if session := e.session; session != nil {
		go func() {
			_ = session.Signal(ssh.SIGKILL)
			if !sshExecCloseUnanswered.Load() {
				_ = session.Close()
			}
		}()
	}
}

// sshExecCloseUnanswered, set by tests, stops an abandoned session's close
// from being sent. The test server would answer it at once, whereas OpenSSH
// does not answer it while a forced command runs, so the session stays open
// as it does with OpenSSH.
var sshExecCloseUnanswered atomic.Bool

// run opens a session on client, runs line in it, and reads stdout (held to
// limit) and stderr (keeping its first sshExecStderrBytes) until the command
// exits. started reports that the exec request was written, whether or not
// the host answered it.
func (e *sshExecSession) run(client *ssh.Client, line string, limit int64) (*sshExecRun, bool, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, false, fmt.Errorf("opening a session: %w", err)
	}
	defer func() { _ = session.Close() }()
	if !e.opened(session) {
		return nil, false, errors.New("the scrape was abandoned")
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		return nil, false, err
	}
	// From here on the exec request is written, and the host may have
	// accepted it whatever happens to its answer. A connection lost now may
	// have been lost after the command started, so the run counts as
	// started and is never retried, so the command does not run twice.
	if err := session.Start(line); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
			return nil, true, fmt.Errorf("the connection was lost once the command was sent, so it is not sent again; it may have run: %w", err)
		}
		return nil, true, fmt.Errorf("the host refused to run the command: %w", err)
	}
	kept := &boundedBuffer{room: sshExecStderrBytes}
	stderrRead := make(chan struct{})
	go func() {
		defer close(stderrRead)
		_, _ = io.Copy(kept, stderr)
	}()
	body, err := readSSHExecStdout(stdout, limit)
	if err != nil {
		// The command is ended rather than waited for, since what it writes
		// past the limit is of no use. A host that will not end it, as
		// OpenSSH will not end a forced command, leaves its session open.
		// Every scrape that reached the limit would then leave one more
		// session on the connection until the host refused another. So the
		// session is given AbandonGrace, as at a deadline, and its
		// connection is retired after it (sshExecStalledError).
		_ = session.Signal(ssh.SIGKILL)
		if !sshExecCloseUnanswered.Load() {
			_ = session.Close()
		}
		grace := time.NewTimer(sshclient.AbandonGrace.Get())
		defer grace.Stop()
		select {
		case <-stderrRead:
		case <-grace.C:
			return nil, true, &sshExecStalledError{err}
		}
		return nil, true, err
	}
	waitErr := session.Wait()
	<-stderrRead
	run := &sshExecRun{stdout: body, stderr: kept.String()}
	var exit *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case waitErr == nil:
	case errors.As(waitErr, &exit) && exit.Signal() != "":
		run.status, run.signal = -1, exit.Signal()
	case errors.As(waitErr, &exit):
		run.status = exit.ExitStatus()
	case errors.As(waitErr, &missing):
		return nil, true, errors.New("the session ended without the command's exit status; the host closed it, or the command was ended by something the host does not report")
	default:
		return nil, true, waitErr
	}
	return run, true, nil
}

// sshExecStalledError is the failure of a command whose session did not
// end when the scrape ended it, which retires its connection (run).
type sshExecStalledError struct{ err error }

func (e *sshExecStalledError) Error() string { return e.err.Error() }
func (e *sshExecStalledError) Unwrap() error { return e.err }

// readSSHExecStdout reads a command's stdout to its end, failing at the
// first byte past limit.
func readSSHExecStdout(stdout io.Reader, limit int64) ([]byte, error) {
	var body []byte
	chunk := make([]byte, 32<<10)
	for {
		n, err := stdout.Read(chunk)
		if n > 0 {
			if int64(len(body))+int64(n) > limit {
				return nil, model.MarkError(model.Errorf("the command's output is larger than the response limit of %d bytes; raise request.max_response_bytes or limits.max_response_bytes", model.Size(limit)), model.ErrLimitExceeded)
			}
			body = append(body, chunk[:n]...)
		}
		switch {
		case errors.Is(err, io.EOF):
			return body, nil
		case err != nil:
			return nil, fmt.Errorf("reading the command's output: %w", err)
		}
	}
}

// boundedBuffer keeps the first room bytes written to it and drops the
// rest, taking every write whole.
type boundedBuffer struct {
	b    []byte
	room int
}

func (w *boundedBuffer) Write(p []byte) (int, error) {
	if left := w.room - len(w.b); left > 0 {
		w.b = append(w.b, p[:min(left, len(p))]...)
	}
	return len(p), nil
}

// String is what was kept, cut back to the last whole character.
func (w *boundedBuffer) String() string {
	return string(w.b[:model.HeadOf(string(w.b), len(w.b))])
}

// sshExecSchemaRule is what an sshexec collector's request requires, as the
// exporter does (validateSSHExecRequest).
func sshExecSchemaRule() map[string]any { return sshclient.SchemaRule("command") }

// sshExecKeyRules is what the configuration schema says of an sshexec
// collector's own keys.
func sshExecKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"command":            {"minItems": 1, "description": "sshexec, required: the command run on the host, a list of its program, an absolute path or a bare name the account's PATH finds, and its arguments, such as [df, -P, /]; never a line a shell reads. Every word is sent in single quotes, so the host's shell makes each one word whatever it holds. An argument may contain {{param_name}} placeholders, whose values, and defaults, may hold only letters, digits and . _ - : / @ + = , %, may not begin an argument with - and may not have .. as a path component; the program takes none. See docs/SSHEXEC.md."},
		"success_exit_codes": {"minItems": 1, "items": map[string]any{"type": "integer", "minimum": 0, "maximum": 255}, "description": "sshexec: the exit statuses that are a success, such as [0, 1] for grep, whose 1 says it found nothing; any other fails the scrape. Defaults to [0]."},
	}
}
