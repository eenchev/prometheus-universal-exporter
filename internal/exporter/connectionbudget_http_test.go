//go:build (linux || darwin) && (!select_request_types || request_type_http)

package exporter

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// The bound of the idle connections under load (internal/fetch/idlebudget.go):
// an exporter in a process of its own that may open few files, with more
// targets than its idle connections may be, of every request type that keeps
// connections, probed while its configuration is reloaded.

const (
	// budgetFiles is how many files the exporter may have open, so its idle
	// connections may be a quarter of it.
	budgetFiles = 160
	budgetIdle  = budgetFiles / 4
	// budgetTargetsEach is how many targets each kind has.
	budgetTargetsEach = 12
	// budgetProbes is how many probes are in progress at a time, beside the
	// one held of each kind.
	budgetProbes = 12
)

// budgetKind is one way the exporter keeps connections: a collector and the
// stand-in its targets lead to.
type budgetKind struct {
	name string
	// request is the collector's request block, REV in it a number that
	// some reloads change, and metrics the one rule's keys.
	request, metric string
	// series is what a probe answers.
	series string
	// target writes the target at host:port, which is the default.
	target func(addr string) string
	// server is the stand-in's host:port, which the targets relay to.
	server string
	// held are the answers to the probe held in progress. A server that can
	// tells it from the others by param_hold; for one that cannot, the
	// relay keeps the answers back.
	// It is nil for a kind with none.
	held    *heldAnswers
	byRelay bool
	// few is how many targets a kind has whose connections have a limit of
	// their own (sql, ssh and mqtt): they are not among the idle ones that
	// are closed for others, and take files beside them.
	few int
	// reached is told the addresses of the kind's targets before the
	// exporter starts.
	reached func(addrs []string)
}

// budgetKinds make the kinds of this build, those of http here and each other
// type's in its own file.
var budgetKinds = []func(t *testing.T) []*budgetKind{budgetHTTPKinds}

// heldAnswers are answers kept back until the test lets them go.
type heldAnswers struct {
	free chan struct{}
	// waiting says one is kept back, and lost counts those whose connection
	// the exporter closed meanwhile.
	waiting, lost atomic.Int64
}

func newHeldAnswers() *heldAnswers { return &heldAnswers{free: make(chan struct{})} }

// wait keeps an answer back. gone is closed when the exporter gives it up.
func (h *heldAnswers) wait(gone <-chan struct{}) {
	h.waiting.Add(1)
	select {
	case <-h.free:
	case <-gone:
		h.lost.Add(1)
	}
}

// budgetRelay relays to a kind's server, so that each kind has many targets,
// and counts the connections made. With held set it keeps back what the
// server sends once holding is.
type budgetRelay struct {
	addr    string
	made    atomic.Int64
	held    *heldAnswers
	holding atomic.Bool
}

func newBudgetRelay(t *testing.T, upstream string, held *heldAnswers) *budgetRelay {
	t.Helper()
	r := &budgetRelay{held: held}
	r.addr = testutil.NewTCPStub(t, func(conn net.Conn) {
		r.made.Add(1)
		server, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", upstream)
		if err != nil {
			return
		}
		gone, answered := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(answered)
			defer func() { _ = conn.Close() }()
			answer := make([]byte, 32<<10)
			for {
				n, err := server.Read(answer)
				if n > 0 {
					if r.holding.Load() {
						r.held.wait(gone)
					}
					_, _ = conn.Write(answer[:n])
				}
				if err != nil {
					return
				}
			}
		}()
		_, _ = io.Copy(server, conn)
		close(gone)
		_ = server.Close()
		<-answered
	}).Addr
	return r
}

// budgetHTTPKinds are http collectors whose transports differ: over HTTP/1.1
// and HTTP/2, plain and TLS, with a target policy, which a reload changes,
// and with an answer whose length is told and one whose length is not.
func budgetHTTPKinds(t *testing.T) []*budgetKind {
	t.Helper()
	kinds := []*budgetKind{
		{name: "http"},
		{name: "http_policy", request: "denied_targets: [192.0.2.REV]"},
		{name: "https", request: "tls: {insecure_skip_verify: true}"},
		{name: "https_policy", request: "tls: {insecure_skip_verify: true}\n      denied_targets: [192.0.2.REV]"},
		{name: "http2", request: "tls: {insecure_skip_verify: true}\n      enable_http2: true"},
		{name: "http2_policy", request: "tls: {insecure_skip_verify: true}\n      enable_http2: true\n      denied_targets: [192.0.2.REV]"},
	}
	for _, kind := range kinds {
		kind.held = newHeldAnswers()
		secure, http2 := strings.HasPrefix(kind.name, "http2") || strings.HasPrefix(kind.name, "https"), strings.HasPrefix(kind.name, "http2")
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.ProtoMajor == 2) != http2 {
				http.Error(w, r.Proto, http.StatusHTTPVersionNotSupported)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"v": `)
			if r.URL.Path == "/hold" {
				_ = http.NewResponseController(w).Flush()
				kind.held.wait(r.Context().Done())
			}
			_, _ = io.WriteString(w, `42}`)
		}))
		server.EnableHTTP2 = http2
		scheme := "http"
		if secure {
			scheme = "https"
			server.StartTLS()
		} else {
			server.Start()
		}
		t.Cleanup(server.Close)
		kind.server = server.Listener.Addr().String()
		kind.request = "type: http\n      path: /{{param_hold:value}}\n      " + kind.request
		kind.metric, kind.series = "expression: .v", kind.name+"_value 42"
		kind.target = func(addr string) string { return scheme + "://" + addr }
	}
	return kinds
}

// budgetConfig is the configuration at a revision.
func budgetConfig(kinds []*budgetKind, revision int) string {
	var b strings.Builder
	b.WriteString("collectors:\n")
	for _, kind := range kinds {
		fmt.Fprintf(&b, "  - name: %s\n    request:\n      %s\n    transform:\n      type: %s\n    metrics:\n      - name: %s_value\n        %s\n", kind.name, kind.request, map[bool]string{true: "regex", false: "jq"}[strings.Contains(kind.metric, "(")], kind.name, kind.metric)
	}
	return strings.ReplaceAll(b.String(), "REV", strconv.Itoa(1+revision%200))
}

// The environment of the exporter's process: its configuration file, the
// address it listens on, and how many files it may have open.
const budgetConfigEnv, budgetAddressEnv, budgetFilesEnv = "PUE_TEST_BUDGET_CONFIG", "PUE_TEST_BUDGET_ADDRESS", "PUE_TEST_BUDGET_FILES"

// TestConnectionBudgetProcess is not a test: it is the exporter of
// TestTheExporterWorksWhileItsIdleConnectionsAreReplaced and
// TestTheExporterKeepsToItsFilesUnderLoad, in a process of its own that may
// open few files. Beside what the exporter answers, it
// answers /test/files with how many it has open.
func TestConnectionBudgetProcess(t *testing.T) {
	path := os.Getenv(budgetConfigEnv)
	if path == "" {
		return
	}
	files, err := strconv.ParseUint(os.Getenv(budgetFilesEnv), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: files, Max: files}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	server := NewServer(config.NewManager(cfg, path, logger), "python3", logger)
	server.SetLifecycle(true)
	mux := http.NewServeMux()
	mux.Handle("/", server.Handler())
	mux.HandleFunc("/test/files", func(w http.ResponseWriter, _ *http.Request) {
		open, err := os.ReadDir("/dev/fd")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, len(open))
	})
	t.Fatal(NewHTTPServer(os.Getenv(budgetAddressEnv), mux).ListenAndServe())
}

// budgetExporter is the exporter's process, and a client of it that makes a
// connection for each request, as an exporter out of files refuses.
type budgetExporter struct {
	address, path string
	client        *http.Client
	// patient is a client for the probes held in progress all the while.
	patient *http.Client
	// output is the file of what the process wrote.
	output string
}

func (x *budgetExporter) logs(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(x.output)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func startBudgetExporter(t *testing.T, document string, files int) *budgetExporter {
	t.Helper()
	for attempt := 1; ; attempt++ {
		dir := t.TempDir()
		output, err := os.Create(filepath.Join(dir, "output"))
		if err != nil {
			t.Fatal(err)
		}
		x := &budgetExporter{address: testutil.FreeTCPAddress(t), path: testutil.WriteIn(t, dir, "config.yaml", document), output: output.Name(),
			client: &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Minute}}
		x.patient = &http.Client{Transport: x.client.Transport}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestConnectionBudgetProcess$")
		cmd.Env = append(os.Environ(), budgetConfigEnv+"="+x.path, budgetAddressEnv+"="+x.address, budgetFilesEnv+"="+strconv.Itoa(files))
		cmd.Stdout, cmd.Stderr = output, output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		ended := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			_ = output.Close()
			close(ended)
		}()
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			<-ended
		})
		listening := false
		testutil.WaitFor(t, "the exporter to listen", func() bool {
			select {
			case <-ended:
				return true
			default:
			}
			_, err := x.get(http.MethodGet, "/health")
			listening = err == nil
			return listening
		})
		if listening {
			return x
		}
		if attempt == 5 || !strings.Contains(x.logs(t), "address already in use") {
			t.Fatalf("the exporter ended before it listened:\n%s", x.logs(t))
		}
	}
}

// get asks the exporter, and fails for an answer that is not a 200.
func (x *budgetExporter) get(method, path string) (string, error) {
	return x.ask(x.client, method, path)
}

func (x *budgetExporter) ask(client *http.Client, method, path string) (string, error) {
	req, err := http.NewRequest(method, "http://"+x.address+path, http.NoBody) //nolint:noctx // the client or the exporter bounds it
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Prometheus-Scrape-Timeout-Seconds", "240")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("%s: %s", resp.Status, body)
	}
	return string(body), err
}

// probe probes the target a relay is of, and fails for any other answer than
// its kind's.
func (x *budgetExporter) probe(kind *budgetKind, relay *budgetRelay, hold bool) error {
	query := url.Values{"collector": {kind.name}, "target": {relay.addr}}
	if kind.target != nil {
		query.Set("target", kind.target(relay.addr))
	}
	client := x.client
	if hold {
		client = x.patient
		if !kind.byRelay {
			query.Set("param_hold", "hold")
		}
	}
	body, err := x.ask(client, http.MethodGet, "/probe?"+query.Encode())
	if err != nil {
		return fmt.Errorf("a probe of %s: %w", kind.name, err)
	}
	if got := strings.Join(seriesLines(body), "\n"); got != kind.series {
		return fmt.Errorf("a probe of %s answered\n%s\nwant\n%s", kind.name, got, kind.series)
	}
	return nil
}

// files is how many files the exporter has open.
func (x *budgetExporter) files(t *testing.T) int {
	t.Helper()
	text, err := x.get(http.MethodGet, "/test/files")
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// filesAtRest is how many files the exporter has open before it is asked for
// anything: the fewest of several readings, since the connection of the
// request before one may still be closing.
func (x *budgetExporter) filesAtRest(t *testing.T) int {
	t.Helper()
	least := x.files(t)
	for range 20 {
		time.Sleep(10 * time.Millisecond)
		least = min(least, x.files(t))
	}
	return least
}

// An exporter that may open few files, with several times more targets than
// its idle connections may be, works on while those are closed for one another
// and made again and its configuration is reloaded: every probe of every type
// that keeps connections is answered, those in progress all the while keep
// their connections, every reload is taken, and /health is answered on a new
// connection each time. Afterwards the idle connections are within the bound.
func TestTheExporterWorksWhileItsIdleConnectionsAreReplaced(t *testing.T) {
	tier.Slow(t)
	type target struct {
		kind  *budgetKind
		relay *budgetRelay
	}
	var kinds []*budgetKind
	for _, of := range budgetKinds {
		kinds = append(kinds, of(t)...)
	}
	var targets, held []target
	limited := 0
	for _, kind := range kinds {
		var addrs []string
		for range cmp.Or(kind.few, budgetTargetsEach) {
			relay := newBudgetRelay(t, kind.server, nil)
			targets, addrs = append(targets, target{kind, relay}), append(addrs, relay.addr)
		}
		limited += kind.few
		if kind.held != nil {
			limited += min(kind.few, 1)
			relay := newBudgetRelay(t, kind.server, kind.held)
			held, addrs = append(held, target{kind, relay}), append(addrs, relay.addr)
		}
		if kind.reached != nil {
			kind.reached(addrs)
		}
	}
	x := startBudgetExporter(t, budgetConfig(kinds, 0), budgetFiles)
	before := x.filesAtRest(t)

	// A probe of each kind is held in progress, on a connection used before.
	var probes sync.WaitGroup
	for _, one := range held {
		if err := x.probe(one.kind, one.relay, false); err != nil {
			t.Fatal(err)
		}
		one.relay.holding.Store(one.kind.byRelay)
		probes.Go(func() {
			if err := x.probe(one.kind, one.relay, true); err != nil {
				t.Errorf("held in progress: %v", err)
			}
		})
	}
	release := sync.OnceFunc(func() {
		for _, one := range held {
			close(one.kind.held.free)
		}
		probes.Wait()
	})
	t.Cleanup(release)
	for _, one := range held {
		testutil.WaitFor(t, "a probe of "+one.kind.name+" to be in progress", func() bool { return one.kind.held.waiting.Load() > 0 })
	}

	// The load: each target is probed twice in a row, so that connections
	// are used again as well as replaced.
	loaded := make(chan struct{})
	var beside sync.WaitGroup
	reloads := 0
	beside.Go(func() {
		for more := true; more; {
			select {
			case <-loaded:
				more = false
			case <-time.After(20 * time.Millisecond):
			}
			// Every other reload changes nothing.
			reloads++
			if err := os.WriteFile(x.path, []byte(budgetConfig(kinds, reloads/2)), 0o600); err != nil {
				t.Error(err)
				return
			}
			if _, err := x.get(http.MethodPost, "/-/reload"); err != nil {
				t.Errorf("reload %d: %v", reloads, err)
				return
			}
		}
	})
	beside.Go(func() {
		for {
			if _, err := x.get(http.MethodGet, "/health"); err != nil {
				t.Errorf("/health: %v", err)
				return
			}
			select {
			case <-loaded:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
	asked, failed := 0, atomic.Int64{}
	work := make(chan target)
	var load sync.WaitGroup
	for range budgetProbes {
		load.Go(func() {
			for one := range work {
				// An exporter that is out of files answers nothing more.
				for i := 0; i < 2 && failed.Load() < 5; i++ {
					if err := x.probe(one.kind, one.relay, false); err != nil {
						failed.Add(1)
						t.Error(err)
					}
				}
			}
		})
	}
	for range alloctest.UnlessRaced(12, 3) {
		for _, i := range rand.Perm(len(targets)) { //nolint:gosec // G404: an order, no secret
			work <- targets[i]
			asked += 2
		}
	}
	close(work)
	load.Wait()
	close(loaded)
	beside.Wait()
	for _, one := range held {
		if n := one.kind.held.lost.Load(); n > 0 {
			t.Errorf("the connection of a %s probe in progress was closed", one.kind.name)
		}
	}
	release()

	made := 0
	for _, one := range targets {
		made += int(one.relay.made.Load())
	}
	t.Logf("%d probes of %d targets on %d connections, %d reloads", asked, len(targets), made, reloads)
	if made <= len(targets) || made >= asked {
		t.Errorf("%d probes of %d targets made %d connections; want some used again and some replaced", asked, len(targets), made)
	}
	// Once nothing is asked, what is open more than at first is idle.
	open := 0
	testutil.WaitFor(t, "the idle connections to come within the bound", func() bool {
		open = x.files(t) - before
		return open <= budgetIdle+limited
	})
	t.Logf("%d files at first, %d more now, for %d idle connections", before, open, budgetIdle)

	// Every target is reached again, whatever became of its connection.
	for _, one := range slices.Concat(targets, held) {
		if err := x.probe(one.kind, one.relay, false); err != nil {
			t.Errorf("afterwards: %v", err)
		}
	}
	if logs := x.logs(t); strings.Contains(logs, syscall.EMFILE.Error()) || strings.Contains(logs, "panic") {
		t.Errorf("the exporter ran out of files, or panicked:\n%s", logs)
	}
}
