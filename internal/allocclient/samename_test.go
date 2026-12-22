package allocclient

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// lockedBuffer is a log the client writes while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// An exporter the allocator tells that another heartbeats under its member
// name says so in its own log, once while the answers keep saying it, with
// the name and what to do: it is the one of the two an operator may be
// looking at, and its share is scraped twice.
func TestAnExporterToldOfAnotherUnderItsNameSaysSo(t *testing.T) {
	a := newFakeAllocator(t)
	a.mu.Lock()
	a.sameName = true
	a.mu.Unlock()
	logs := &lockedBuffer{}
	startClient(t, a, func(o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		// Long enough that no pause of the test's machine is taken for
		// the answers having stopped saying it.
		o.HeartbeatInterval = 200 * time.Millisecond
	})
	const said = "the target allocator hears another exporter under this one's member name"
	for range 3 {
		a.nextHeartbeat(t)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(logs.String(), said) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := strings.Count(logs.String(), said); got != 1 || !strings.Contains(logs.String(), `"member":"pod-0"`) || !strings.Contains(logs.String(), "--allocator.member") {
		t.Fatalf("said %d times, want once, naming the member and the flag:\n%s", got, logs)
	}
}

// An exporter the allocator keeps out for the request types its build
// lacks logs them once as an error, and its status says them until the
// answers stop saying them, when it logs that it is taken again.
func TestAnExporterToldItsBuildLacksTypesSaysSo(t *testing.T) {
	a := newFakeAllocator(t)
	a.mu.Lock()
	a.missing = []string{"bacnet", "solarmanv5"}
	a.mu.Unlock()
	logs := &lockedBuffer{}
	c := startClient(t, a, func(o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		o.HeartbeatInterval = 20 * time.Millisecond
	})
	const said = "the target allocator keeps this exporter out of its members"
	for range 3 {
		a.nextHeartbeat(t)
	}
	deadline := time.Now().Add(5 * time.Second)
	for (len(c.Status().MissingRequestTypes) == 0 || !strings.Contains(logs.String(), said)) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := c.Status().MissingRequestTypes; !slices.Equal(got, []string{"bacnet", "solarmanv5"}) || strings.Count(logs.String(), said) != 1 || !strings.Contains(logs.String(), `"missing_request_types":"bacnet,solarmanv5"`) {
		t.Fatalf("the status says %v missing, and the log:\n%s", got, logs)
	}
	a.mu.Lock()
	a.missing = nil
	a.mu.Unlock()
	for (c.Status().MissingRequestTypes != nil || !strings.Contains(logs.String(), "takes this exporter as a member again")) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := c.Status().MissingRequestTypes; got != nil || !strings.Contains(logs.String(), "takes this exporter as a member again") {
		t.Errorf("the status says %v missing once taken, and the log:\n%s", got, logs)
	}
}

// lackingInTurn is one allocator address behind which two instances answer
// in turn, as mid-rollout of a configuration with a collector of a type the
// build lacks: instance p says the build lacks bacnet, instance q says
// nothing. It counts the heartbeats.
type lackingInTurn struct {
	mu sync.Mutex
	n  int
}

func (f *lackingInTurn) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if req.URL.Path != allocapi.HeartbeatPath {
		http.Error(rec, "no bundle here", http.StatusServiceUnavailable)
		return rec.Result(), nil
	}
	_, _ = io.Copy(io.Discard, req.Body)
	_ = req.Body.Close()
	f.mu.Lock()
	f.n++
	n := f.n
	f.mu.Unlock()
	reply := `{"instance":"p","missing_request_types":["bacnet"]}`
	if n%2 == 0 {
		reply = `{"instance":"q"}`
	}
	_, _ = io.WriteString(rec, reply)
	return rec.Result(), nil
}

// Two instances that disagree on the types the build lacks, answering in
// turn, are logged once, with the types one of them says, and not again at
// each answer: what each instance said last counts, not the last answer
// alone.
func TestInstancesThatDisagreeOnTheMissingTypesAreLoggedOnce(t *testing.T) {
	transport := &lackingInTurn{}
	logs := &lockedBuffer{}
	c := startClient(t, newFakeAllocator(t), func(o *Options) {
		o.URL = "http://pue-allocator.monitoring.svc:9116"
		o.Transport = transport
		o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		// Long enough that no pause of the test's machine forgets what an
		// instance said.
		o.HeartbeatInterval = 200 * time.Millisecond
		o.Resolve = func(context.Context, string) ([]string, error) { return []string{"10.1.0.9"}, nil }
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		transport.mu.Lock()
		n := transport.n
		transport.mu.Unlock()
		if n >= 6 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if kept, again := strings.Count(logs.String(), "keeps this exporter out"), strings.Count(logs.String(), "as a member again"); kept != 1 || again != 0 {
		t.Errorf("logged kept out %d times and taken again %d times, want once and never:\n%s", kept, again, logs)
	}
	if got := c.Status().MissingRequestTypes; !slices.Equal(got, []string{"bacnet"}) {
		t.Errorf("the status says %v missing", got)
	}
}

// An exporter's heartbeats say its version. One the allocator keeps out for
// running another version than its own (--members.same-version) logs it
// once as an error, naming both, and its status says the version required
// until the answers stop saying it, when it logs that it is taken again.
func TestAnExporterToldToRunTheAllocatorsVersionSaysSo(t *testing.T) {
	a := newFakeAllocator(t)
	a.mu.Lock()
	a.required = "2.5.0"
	a.mu.Unlock()
	logs := &lockedBuffer{}
	c := startClient(t, a, func(o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		o.HeartbeatInterval = 20 * time.Millisecond
		o.Version = "2.4.0"
	})
	const said = "takes only exporters of its own version"
	for range 3 {
		if hb := a.nextHeartbeat(t); hb.Version != "2.4.0" {
			t.Fatalf("the heartbeat says version %q", hb.Version)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for (c.Status().RequiredVersion == "" || !strings.Contains(logs.String(), said)) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := c.Status().RequiredVersion; got != "2.5.0" || strings.Count(logs.String(), said) != 1 || !strings.Contains(logs.String(), `"version":"2.4.0","allocator_version":"2.5.0"`) {
		t.Fatalf("the status requires %q, and the log:\n%s", got, logs)
	}
	a.mu.Lock()
	a.required = ""
	a.mu.Unlock()
	const taken = "no longer requires another version of this exporter"
	for (c.Status().RequiredVersion != "" || !strings.Contains(logs.String(), taken)) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := c.Status().RequiredVersion; got != "" || !strings.Contains(logs.String(), taken) {
		t.Errorf("the status requires %q once taken, and the log:\n%s", got, logs)
	}
}

// The heartbeats say what the OTLP export is sent as, and the status says
// which other exporters the allocator hears under it until its answers stop
// saying so. It is not logged: the status page shows it.
func TestTheStatusSaysWhoSharesTheOTLPIdentity(t *testing.T) {
	a := newFakeAllocator(t)
	a.mu.Lock()
	a.otlpShared = &allocapi.OTLPShared{Others: 4, Names: []string{"r2", "r3", "r4"}}
	a.mu.Unlock()
	logs := &lockedBuffer{}
	c := startClient(t, a, func(o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		o.HeartbeatInterval = 20 * time.Millisecond
		o.OTLPIdentity = func() string { return "abc" }
	})
	if hb := a.nextHeartbeat(t); hb.OTLPIdentity != "abc" {
		t.Errorf("the heartbeat says the identity %q", hb.OTLPIdentity)
	}
	testutil.WaitFor(t, "the status to say it", func() bool { return c.Status().OTLPShared != nil })
	if got := c.Status().OTLPShared; got.Others != 4 || !slices.Equal(got.Names, []string{"r2", "r3", "r4"}) {
		t.Errorf("the status says %+v", got)
	}
	a.mu.Lock()
	a.otlpShared = nil
	a.mu.Unlock()
	testutil.WaitFor(t, "the status to say it no more", func() bool { return c.Status().OTLPShared == nil })
	if strings.Contains(strings.ToLower(logs.String()), "otlp") {
		t.Errorf("it is logged:\n%s", logs)
	}
}
