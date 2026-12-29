package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// --login.authorize gets the refresh token that a collector's login needs once
// (internal/fetch/authorize.go): it prints the URL a user opens in a browser,
// takes the answer the browser is sent back with, on a loopback port or as the
// URL pasted into the terminal, and writes the token to the login's file.

// signInTimeout is how long the browser's answer is waited for.
const signInTimeout = 15 * time.Minute

// signInFlags are the --login. flags.
type signInFlags struct {
	collector    string
	authorizeURL string
	redirectURL  string
	tokenFile    string

	// What the URLs are read into.
	endpoint, redirect *url.URL
}

// register adds the flags to flags.
func (f *signInFlags) register(flags *flag.FlagSet) {
	flags.StringVar(&f.collector, "login.authorize", "", "Get the refresh token of this collector's login (request.login of type oauth2 with grant_type: refresh_token, or request.xoauth2) by a sign-in in a browser, write it to its refresh_token_file and exit. Prints the URL to open; needs --login.authorize-url")
	flags.StringVar(&f.authorizeURL, "login.authorize-url", "", "With --login.authorize: the service's authorization endpoint, with the parameters it asks for in its query, such as https://accounts.google.com/o/oauth2/v2/auth?access_type=offline&prompt=consent")
	flags.StringVar(&f.redirectURL, "login.redirect-url", "http://127.0.0.1:0/", "With --login.authorize: where the service sends the browser back, as registered for the client. A http:// URL of this machine is listened on, port 0 being any free port; for any other, paste the URL the browser ends at into the terminal")
	flags.StringVar(&f.tokenFile, "login.token-file", "", "With --login.authorize: the file the refresh token is written to, in place of the login's refresh_token_file, such as where that one is a mounted Secret")
}

// check reads the flags' values.
func (f *signInFlags) check(flags *flag.FlagSet) error {
	if f.collector == "" {
		var alone string
		flags.Visit(func(given *flag.Flag) {
			if alone == "" && strings.HasPrefix(given.Name, "login.") && given.Name != "login.authorize" {
				alone = given.Name
			}
		})
		if alone != "" {
			return fmt.Errorf("--%s is given without --login.authorize, which names the collector to sign in for", alone)
		}
		return nil
	}
	if f.authorizeURL == "" {
		return errors.New("--login.authorize needs --login.authorize-url, the page of the service a user signs in at")
	}
	var err error
	if f.endpoint, err = signInURL("--login.authorize-url", f.authorizeURL); err != nil {
		return err
	}
	if f.endpoint.Scheme != "https" && !loopback(f.endpoint) {
		return fmt.Errorf("--login.authorize-url %q is not an https:// URL", redact.Text(f.authorizeURL))
	}
	if f.redirect, err = signInURL("--login.redirect-url", f.redirectURL); err != nil {
		return err
	}
	if f.redirect.Port() == "0" && !f.listens() {
		return fmt.Errorf("--login.redirect-url %q has the port 0, any free port, which only a http:// URL of this machine may have", f.redirectURL)
	}
	return nil
}

// signInURL reads the http or https URL of a flag.
func signInURL(name, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, fmt.Errorf("%s %q is not a http:// or https:// URL without credentials or a fragment", name, redact.Text(raw))
	}
	return u, nil
}

// loopback says whether u names this machine by a loopback name or address.
func loopback(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return strings.EqualFold(u.Hostname(), "localhost") || ip != nil && ip.IsLoopback()
}

// listens says whether the browser's answer can be listened for.
func (f *signInFlags) listens() bool { return f.redirect.Scheme == "http" && loopback(f.redirect) }

// runSignIn runs --login.authorize and returns the exit status.
func runSignIn(o *options, stdin io.Reader, stdout io.Writer, logger *slog.Logger, loadOptions []config.LoadOption) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithTimeoutCause(ctx, signInTimeout, fmt.Errorf("no answer came within %s", signInTimeout))
	defer cancel()
	conf, err := config.Load(o.configFile, loadOptions...)
	if err == nil {
		err = signIn(ctx, &o.signIn, conf, stdin, stdout)
	}
	if err != nil {
		logger.Error("the sign-in failed", "collector", o.signIn.collector, "error", err)
		return 1
	}
	return 0
}

// signIn gets the refresh token and writes it to its file.
func signIn(ctx context.Context, f *signInFlags, conf *model.Config, stdin io.Reader, stdout io.Writer) error {
	fetch.FollowSecretStores(conf.SecretStores)
	i := slices.IndexFunc(conf.Collectors, func(c model.Collector) bool { return c.Name == f.collector })
	if i < 0 {
		return fmt.Errorf("the configuration has no collector %q", f.collector)
	}
	collector := &conf.Collectors[i]
	grant, err := fetch.CodeGrantOf(collector)
	if err != nil {
		return err
	}
	path := f.tokenFile
	if path == "" {
		path = grant.RefreshTokenFile
	}
	if err := fetch.CheckTokenFile(path); err != nil {
		return fmt.Errorf("the refresh token could not be written: %w; name another file with --login.token-file", err)
	}
	redirect := *f.redirect
	var listeners []net.Listener
	if f.listens() {
		if listeners, err = listenForSignIn(ctx, &redirect); err != nil {
			if redirect.Port() == "0" {
				return fmt.Errorf("listening for the browser's answer: %w", err)
			}
			_, _ = fmt.Fprintf(stdout, "The browser's answer cannot be listened for: %v.\n", err)
		}
	}
	authorization := grant.Authorize(redirect.String())
	codes := make(chan signInAnswer, 1)
	// The first answer ends the sign-in; one that comes after is dropped.
	answered := func(code string, err error) {
		select {
		case codes <- signInAnswer{code, err}:
		default:
		}
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: signInHandler(authorization, redirect.Path, answered)}
	for _, listener := range listeners {
		go func() { _ = server.Serve(listener) }()
	}
	defer shutSignInServer(server)
	_, _ = fmt.Fprintf(stdout, "Open this URL in a browser and sign in:\n\n%s\n\n", authorization.URL(f.endpoint))
	if len(listeners) > 0 {
		_, _ = fmt.Fprintf(stdout, "Waiting for the browser at %s.\nIf it runs on another machine, its last page cannot load: paste that page's URL here.\n", redirect.String())
	} else {
		_, _ = fmt.Fprintf(stdout, "Then paste the URL the browser ends at, which starts with %s, here.\n", redirect.String())
	}
	go readPastedAnswer(authorization, stdin, stdout, len(listeners) > 0, answered)
	var answer signInAnswer
	select {
	case answer = <-codes:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	if answer.err != nil {
		return answer.err
	}
	token, err := authorization.RefreshToken(ctx, answer.code)
	if err != nil {
		return err
	}
	if err := fetch.WriteTokenFile(path, token); err != nil {
		return fmt.Errorf("the service gave a refresh token, but it could not be written; sign in again once it can: %w", err)
	}
	_, _ = fmt.Fprintf(stdout, "The refresh token of collector %q is written to %s.\n", collector.Name, path)
	return nil
}

// signInAnswer is what the browser was sent back with.
type signInAnswer struct {
	code string
	err  error
}

// listenForSignIn listens on redirect's host and port, and writes the port
// into redirect when it was 0. localhost is listened on over IPv4 and, where
// it can be, IPv6, since a browser may take either.
func listenForSignIn(ctx context.Context, redirect *url.URL) ([]net.Listener, error) {
	hosts := []string{redirect.Hostname()}
	if strings.EqualFold(hosts[0], "localhost") {
		hosts = []string{"127.0.0.1", "::1"}
	}
	port := redirect.Port()
	if port == "" {
		port = "80"
	}
	var listeners []net.Listener
	var failed error
	for _, host := range hosts {
		listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort(host, port))
		if err != nil {
			failed = err
			continue
		}
		listeners = append(listeners, listener)
		if port == "0" {
			_, port, _ = net.SplitHostPort(listener.Addr().String())
			redirect.Host = net.JoinHostPort(redirect.Hostname(), port)
		}
	}
	if len(listeners) > 0 {
		return listeners, nil
	}
	return nil, failed
}

// signInHandler answers the browser sent back to path.
func signInHandler(authorization *fetch.Authorization, path string, answered func(string, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if strings.Trim(r.URL.Path, "/") != strings.Trim(path, "/") || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		code, err := authorization.Code(r.URL.Query())
		if errors.Is(err, fetch.ErrOtherSignIn) {
			// Not the answer waited for: another page may ask this port.
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err != nil {
			_, _ = fmt.Fprintf(w, "%v. The terminal says more.\n", err)
		} else {
			_, _ = io.WriteString(w, "The exporter has the answer. The terminal says whether the token was written; this page can be closed.\n")
		}
		answered(code, err)
	})
}

// shutSignInServer ends the server once it has answered the browser.
func shutSignInServer(server *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}

// readPastedAnswer reads the URL the browser ended at from stdin, until a line
// is one. With nothing listening, the end of stdin ends the sign-in.
func readPastedAnswer(authorization *fetch.Authorization, stdin io.Reader, stdout io.Writer, listening bool, answered func(string, error)) {
	lines := bufio.NewScanner(stdin)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.RawQuery == "" {
			_, _ = fmt.Fprintln(stdout, "That is not the URL the browser ended at, which holds a code; paste the whole URL.")
			continue
		}
		code, err := authorization.Code(u.Query())
		if errors.Is(err, fetch.ErrOtherSignIn) {
			_, _ = fmt.Fprintf(stdout, "%v.\n", err)
			continue
		}
		answered(code, err)
		return
	}
	if err := lines.Err(); err != nil {
		answered("", fmt.Errorf("read the pasted URL: %w", err))
		return
	}
	if !listening {
		answered("", errors.New("the terminal's input ended before the URL was pasted"))
	}
}
