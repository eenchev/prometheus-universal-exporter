package allocclient

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// fakeAllocator is the target allocator as the client sees it: it answers
// heartbeats with the generation it holds, and bundle requests with the
// bundle it holds, holding a request that names that generation until it
// holds another or the request ends.
type fakeAllocator struct {
	// views are the views posted, and held what a reply says the allocator
	// has of them, nil for one that does not ask.
	views  chan allocapi.Views
	held   map[string]string
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	bundle allocapi.Bundle
	// changed is closed and replaced when the bundle changes.
	changed chan struct{}
	// failText, when set, is what a failed bundle request is answered.
	failText string
	// failBundle, when set, is the status bundle requests are answered,
	// with retryAfter as Retry-After when it is set.
	failBundle int
	retryAfter string
	// noWait answers a request naming the generation held 304 at once.
	noWait bool
	// announce is the heartbeat interval heartbeat replies say, in seconds;
	// 0 says none.
	announce float64
	// sameName is what heartbeat replies say of another process under the
	// replica's name.
	sameName bool
	// missing are the request types heartbeat replies say the build lacks,
	// and required the version they say the allocator requires.
	missing  []string
	required string
	// otlpShared are the exporters heartbeat replies say share the
	// replica's OTLP identity.
	otlpShared *allocapi.OTLPShared
	// heartbeats and bundleRequests are what the allocator was sent.
	heartbeats     chan sentHeartbeat
	bundleRequests chan *http.Request
}

// sentHeartbeat is a heartbeat with the request that carried it.
type sentHeartbeat struct {
	allocapi.Heartbeat
	host, authorization string
}

func newFakeAllocator(t *testing.T) *fakeAllocator {
	t.Helper()
	a := &fakeAllocator{t: t, changed: make(chan struct{}), heartbeats: make(chan sentHeartbeat, 256), views: make(chan allocapi.Views, 256), bundleRequests: make(chan *http.Request, 256)}
	a.server = httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.server.Close)
	return a
}

func (a *fakeAllocator) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case allocapi.HeartbeatPath:
		var hb allocapi.Heartbeat
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&hb) != nil {
			http.Error(w, "not a heartbeat", http.StatusBadRequest)
			return
		}
		select {
		case a.heartbeats <- sentHeartbeat{Heartbeat: hb, host: r.Host, authorization: r.Header.Get("Authorization")}:
		case <-r.Context().Done():
			return
		}
		a.mu.Lock()
		generation, announce, sameName, missing, required, shared, held := a.bundle.Generation, a.announce, a.sameName, a.missing, a.required, a.otlpShared, a.held
		a.mu.Unlock()
		_ = json.NewEncoder(w).Encode(allocapi.HeartbeatReply{Generation: generation, HeartbeatIntervalSeconds: announce, SameName: sameName, MissingRequestTypes: missing, RequiredVersion: required, OTLPShared: shared, Views: held})
	case allocapi.ViewsPath:
		var v allocapi.Views
		if json.NewDecoder(r.Body).Decode(&v) != nil {
			http.Error(w, "not views", http.StatusBadRequest)
			return
		}
		a.views <- v
		w.WriteHeader(http.StatusNoContent)
	case allocapi.BundlePath:
		select {
		case a.bundleRequests <- r.Clone(context.Background()):
		case <-r.Context().Done():
			return
		}
		for {
			a.mu.Lock()
			b, changed, fail, noWait, retryAfter, failText := a.bundle, a.changed, a.failBundle, a.noWait, a.retryAfter, a.failText
			a.mu.Unlock()
			switch {
			case fail != 0:
				if retryAfter != "" {
					w.Header().Set("Retry-After", retryAfter)
				}
				http.Error(w, cmp.Or(failText, "the allocator is not ready"), fail)
				return
			case b.Generation == "":
			case r.Header.Get("If-None-Match") != `"`+b.Generation+`"`:
				_ = json.NewEncoder(w).Encode(b)
				return
			case noWait:
				w.WriteHeader(http.StatusNotModified)
				return
			}
			select {
			case <-changed:
			case <-r.Context().Done():
				return
			}
		}
	default:
		http.NotFound(w, r)
	}
}

// inMemory is a transport whose requests the allocator answers without a
// network, so that they take no time in a synctest bubble.
func (a *fakeAllocator) inMemory() http.RoundTripper { return inMemory{a} }

type inMemory struct{ a *fakeAllocator }

func (m inMemory) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if req.Body == nil {
		req.Body = http.NoBody
	}
	defer func() { _ = req.Body.Close() }()
	m.a.serve(rec, req)
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	return rec.Result(), nil
}

// serveFiles makes files the bundle the allocator holds, and returns its
// generation.
func (a *fakeAllocator) serveFiles(files map[string]string) string {
	b := allocapi.Bundle{Files: files}
	b.Seal()
	a.serveBundle(b)
	return b.Generation
}

// serveBundle makes b, sealed or not, the bundle the allocator holds.
func (a *fakeAllocator) serveBundle(b allocapi.Bundle) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.bundle = b
	close(a.changed)
	a.changed = make(chan struct{})
}

// nextHeartbeat is the next heartbeat the allocator hears.
func (a *fakeAllocator) nextHeartbeat(t *testing.T) sentHeartbeat {
	t.Helper()
	select {
	case hb := <-a.heartbeats:
		return hb
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for a heartbeat")
	}
	return sentHeartbeat{}
}

// heartbeatWhere is the first heartbeat from now on that ok accepts.
func (a *fakeAllocator) heartbeatWhere(t *testing.T, what string, ok func(sentHeartbeat) bool) sentHeartbeat {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case hb := <-a.heartbeats:
			if ok(hb) {
				return hb
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a heartbeat %s", what)
		}
	}
}

// nextBundleRequest is the next bundle request the allocator is sent.
func (a *fakeAllocator) nextBundleRequest(t *testing.T) *http.Request {
	t.Helper()
	select {
	case r := <-a.bundleRequests:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for a bundle request")
	}
	return nil
}

// bundleRequestNaming waits for a bundle request whose If-None-Match names
// generation, quoted, as an entity tag is.
func (a *fakeAllocator) bundleRequestNaming(t *testing.T, generation string) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case r := <-a.bundleRequests:
			if r.Header.Get("If-None-Match") == `"`+generation+`"` {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a bundle request naming %s", generation)
		}
	}
}

// fakeManager is the configuration manager as the client uses it. Its
// reload reads <dir>/config.yaml through the cache directory's link, under
// its lock, as the manager's does, and refuses a configuration refuse
// accepts; check is CheckReplacement's verdict. failRestore makes the next
// restore after a refused reload fail at the first link it makes.
type fakeManager struct {
	dir         string
	mu          sync.Mutex
	check       func(configPath string) error
	refuse      func(config string) bool
	failRestore bool
	inForce     string
	reloads     []string
	// generation is that of the bundle in force, and held, when it is
	// set, is closed by a reload once it has put its configuration in
	// force, which then waits for release before it returns.
	generation    string
	held, release chan struct{}
}

func (f *fakeManager) Generation() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.generation
}

func (f *fakeManager) CheckReplacement(configPath, _ string) error {
	if _, err := os.ReadFile(configPath); err != nil { // #nosec G304 -- a test's file
		return err
	}
	if f.check != nil {
		return f.check(configPath)
	}
	return nil
}

func (f *fakeManager) ReloadReplacing(trigger, generation string, replace func() (func() error, error)) error {
	f.mu.Lock()
	// What a reload does after its configuration is in force, the lock
	// let go of as the manager's readers need none.
	defer func() {
		held, release := f.held, f.release
		f.mu.Unlock()
		if held != nil && f.Generation() == generation {
			close(held)
			<-release
		}
	}()
	restore, err := replace()
	if err != nil {
		return err
	}
	read := func() string {
		b, _ := os.ReadFile(filepath.Join(f.dir, allocapi.ConfigFile))
		return string(b)
	}
	got := read()
	f.reloads = append(f.reloads, trigger+": "+got)
	if f.refuse != nil && f.refuse(got) {
		if f.failRestore {
			// A directory where the restore makes its links fails the
			// first link it makes, as a full disk would.
			f.failRestore = false
			block := filepath.Join(f.dir, tmpLink, "block")
			if err := os.MkdirAll(block, 0o700); err != nil {
				return err
			}
			err := restore()
			_ = os.RemoveAll(filepath.Dir(block))
			return errors.Join(errors.New("the reload refused "+got), err)
		}
		if err := restore(); err != nil {
			return err
		}
		f.inForce = read()
		return errors.New("the reload refused " + got)
	}
	f.inForce, f.generation = got, generation
	return nil
}

func (f *fakeManager) state() (inForce string, reloads []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inForce, append([]string(nil), f.reloads...)
}

// testClient is a client of a fake allocator, with its events.
type testClient struct {
	*Client
	manager *fakeManager
	events  chan Event
	dir     string
}

// startClient runs a client of a with the options adjust changes, until the
// test ends. Its heartbeats are an hour apart: a test has those it sends
// at once, at its start and after a bundle, and asks for others.
func startClient(t *testing.T, a *fakeAllocator, adjust func(*Options)) *testClient {
	t.Helper()
	c := newTestClient(t, a, t.TempDir(), adjust)
	runClient(t, c)
	return c
}

// runClient runs c until the test ends.
func runClient(t *testing.T, c *testClient) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	// The events not waited for are drained, so a client that has more to
	// tell than the test read stops too.
	t.Cleanup(func() {
		cancel()
		for {
			select {
			case <-done:
				return
			case <-c.events:
			}
		}
	})
}

// newTestClient is startClient without running the client.
func newTestClient(t *testing.T, a *fakeAllocator, dir string, adjust func(*Options)) *testClient {
	t.Helper()
	m := &fakeManager{dir: dir}
	events := make(chan Event, 256)
	o := Options{
		URL: a.server.URL, CacheDir: dir, Member: "pod-0", Advertise: "10.0.0.7:8080", Manager: m,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), HeartbeatInterval: time.Hour,
		MinBackoff: time.Millisecond, MaxBackoff: 10 * time.Millisecond,
		Event: func(e Event) { events <- e },
	}
	if adjust != nil {
		adjust(&o)
	}
	c, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return &testClient{Client: c, manager: m, events: events, dir: dir}
}

// waitFor is the next event of kind, the others before it passed over.
func (c *testClient) waitFor(t *testing.T, kind string) Event {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case e := <-c.events:
			if e.Kind == kind {
				return e
			}
		case <-deadline:
			t.Fatalf("timed out waiting for a %s event", kind)
		}
	}
}

// read is the file at name in the cache directory, through its links, or
// "-" when there is none.
func (c *testClient) read(name string) string {
	b, err := os.ReadFile(filepath.Join(c.dir, filepath.FromSlash(name))) // #nosec G304 -- a test's file
	if err != nil {
		return "-"
	}
	return string(b)
}

// generations lists the generation directories in the cache directory.
func generations(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if after, ok := strings.CutPrefix(e.Name(), genPrefix); ok {
			out = append(out, after)
		}
	}
	return out
}

// The first bundle is written into the cache directory, 0600 files in 0700
// directories, the manager reloads it with the trigger "allocator", and the
// heartbeat after it says its generation is in force. Every heartbeat says
// the request types of the build, and once a bundle is in force how the
// static targets' last scrapes went.
func TestTheFirstBundleIsPutInForceAndReportedInTheNextHeartbeat(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, func(o *Options) {
		o.StaticTargetsPath = "/static-targets"
		o.Results = func() *allocapi.TargetResults {
			return &allocapi.TargetResults{Counts: map[string]int{allocapi.ResultPartial: 1}, Targets: []allocapi.TargetResult{{Name: "eu", Result: allocapi.ResultPartial}}}
		}
	})
	first := a.nextHeartbeat(t)
	if first.Results != nil {
		t.Errorf("the first heartbeat, without a bundle, has the results %+v", first.Results)
	}
	if first.Member != "pod-0" || first.Advertise != "10.0.0.7:8080" || first.StaticTargetsPath != "/static-targets" || first.Generation != "" || first.ShuttingDown || first.Refused != nil || !slices.Equal(first.RequestTypes, fetch.BuiltRequestTypes()) {
		t.Fatalf("the first heartbeat: %+v", first.Heartbeat)
	}
	if r := a.nextBundleRequest(t); r.URL.Query().Get("member") != "pod-0" || r.URL.Query().Get("wait") != "30s" || r.Header.Get("If-None-Match") != "" {
		t.Fatalf("the first bundle request: %s %v", r.URL, r.Header)
	}
	generation := a.serveFiles(map[string]string{"config.yaml": "collectors: first\n", "collectors/a.yaml": "a\n", "static-targets.yaml": "targets\n"})
	if e := c.waitFor(t, EventInstalled); e.Generation != generation {
		t.Fatalf("installed %q, want %q", e.Generation, generation)
	}
	if inForce, reloads := c.manager.state(); inForce != "collectors: first\n" || len(reloads) != 1 || reloads[0] != "allocator: collectors: first\n" {
		t.Fatalf("in force %q after %q", inForce, reloads)
	}
	if got := c.read("collectors/a.yaml") + c.read("static-targets.yaml"); got != "a\ntargets\n" {
		t.Errorf("the bundle's other files read %q", got)
	}
	hb := a.heartbeatWhere(t, "with the generation", func(hb sentHeartbeat) bool { return hb.Generation != "" })
	if hb.Generation != generation || hb.Refused != nil || hb.Results == nil || len(hb.Results.Targets) != 1 || hb.Results.Targets[0].Name != "eu" {
		t.Errorf("the heartbeat after the bundle: %+v", hb.Heartbeat)
	}
	if st := c.Status(); st.Generation != generation || st.LastSync.IsZero() || st.Refused != 0 || st.InForceAt.IsZero() || time.Since(st.InForceAt) > time.Minute {
		t.Errorf("status %+v; want the generation, put in force just now", st)
	}
	err := filepath.WalkDir(filepath.Join(c.dir, genPrefix+generation), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if want := os.FileMode(0o600); d.IsDir() {
			if info.Mode().Perm() != 0o700 {
				t.Errorf("%s is %v, want 0700", path, info.Mode().Perm())
			}
		} else if info.Mode().Perm() != want {
			t.Errorf("%s is %v, want %v", path, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A new generation replaces the files of the one in force: a file it no
// longer has is gone from the cache directory, the directory of the old
// generation is removed, and the bundle request after it names it, so the
// allocator holds the request until it has another.
func TestANewGenerationReplacesTheFilesOfTheOld(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	first := a.serveFiles(map[string]string{"config.yaml": "one\n", "static-targets.yaml": "targets\n", "old/a.yaml": "a\n"})
	c.waitFor(t, EventInstalled)
	second := a.serveFiles(map[string]string{"config.yaml": "two\n", "new/b.yaml": "b\n"})
	if e := c.waitFor(t, EventInstalled); e.Generation != second {
		t.Fatalf("installed %q, want %q", e.Generation, second)
	}
	if got := c.read("config.yaml") + c.read("static-targets.yaml") + c.read("old/a.yaml") + c.read("new/b.yaml"); got != "two\n--b\n" {
		t.Errorf("after the second bundle the files read %q", got)
	}
	if got := generations(t, c.dir); len(got) != 1 || got[0] != second {
		t.Errorf("generation directories %v, want only %s", got, second)
	}
	if inForce, _ := c.manager.state(); inForce != "two\n" {
		t.Errorf("in force %q", inForce)
	}
	for {
		r := a.nextBundleRequest(t)
		if r.Header.Get("If-None-Match") == `"`+second+`"` {
			break
		}
		if got := r.Header.Get("If-None-Match"); got != "" && got != `"`+first+`"` {
			t.Fatalf("a bundle request named %q", got)
		}
	}
	if CachedGeneration(c.dir) != second {
		t.Errorf("the cache directory holds %q", CachedGeneration(c.dir))
	}
}

// A bundle the manager's check refuses is not put in place: the files in
// force stay, its directory is removed, the refusal is counted and reported
// in the next heartbeat, and the next bundle request names the refused
// generation, so it is not fetched again until the allocator has another.
// A later bundle that loads clears the refusal.
func TestABundleTheCheckRefusesKeepsTheFilesInForceAndIsReported(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	c.manager.check = func(configPath string) error {
		if b, _ := os.ReadFile(configPath); string(b) == "broken\n" { // #nosec G304 -- a test's file
			return errors.New("collectors must not be empty")
		}
		return nil
	}
	good := a.serveFiles(map[string]string{"config.yaml": "good\n"})
	c.waitFor(t, EventInstalled)
	bad := a.serveFiles(map[string]string{"config.yaml": "broken\n", "extra.yaml": "x\n"})
	if e := c.waitFor(t, EventRefused); e.Generation != bad || !strings.Contains(e.Err.Error(), "collectors must not be empty") {
		t.Fatalf("refused: %+v", e)
	}
	if got := c.read("config.yaml") + c.read("extra.yaml"); got != "good\n-" {
		t.Errorf("after the refusal the files read %q", got)
	}
	if got := generations(t, c.dir); len(got) != 1 || got[0] != good {
		t.Errorf("generation directories %v, want only %s", got, good)
	}
	hb := a.heartbeatWhere(t, "with the refusal", func(hb sentHeartbeat) bool { return hb.Refused != nil })
	if hb.Generation != good || hb.Refused.Generation != bad || !strings.Contains(hb.Refused.Error, "collectors must not be empty") {
		t.Errorf("the heartbeat after the refusal: %+v %+v", hb.Heartbeat, hb.Refused)
	}
	if st := c.Status(); st.Generation != good || st.Refused != 1 {
		t.Errorf("status %+v", st)
	}
	a.bundleRequestNaming(t, bad)
	if _, reloads := c.manager.state(); len(reloads) != 1 {
		t.Errorf("the refused bundle was reloaded: %q", reloads)
	}
	fixed := a.serveFiles(map[string]string{"config.yaml": "fixed\n"})
	c.waitFor(t, EventInstalled)
	hb = a.heartbeatWhere(t, "with the fixed bundle", func(hb sentHeartbeat) bool { return hb.Generation == fixed })
	if hb.Refused != nil {
		t.Errorf("the refusal is still reported: %+v", hb.Refused)
	}
}

// A refusal with an error for each of thousands of collectors is reported cut
// to allocapi.MaxRefusalBytes: whole, it made the heartbeat larger than the
// allocator reads, which so heard the replica no more.
func TestALongRefusalIsReportedCut(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	long := "collector c0: no metrics\n" + strings.Repeat("collector c: no metrics\n", 10_000)
	c.manager.check = func(string) error { return errors.New(long) }
	a.serveFiles(map[string]string{"config.yaml": "broken\n"})
	if e := c.waitFor(t, EventRefused); !strings.Contains(e.Err.Error(), long) {
		t.Errorf("the refusal was told cut to %d bytes, want whole", len(e.Err.Error()))
	}
	hb := a.heartbeatWhere(t, "with the refusal", func(hb sentHeartbeat) bool { return hb.Refused != nil })
	if got := hb.Refused.Error; len(got) > allocapi.MaxRefusalBytes || !strings.Contains(got, "collector c0: no metrics") || !strings.HasSuffix(got, " bytes)") {
		t.Errorf("the heartbeat reports a refusal of %d bytes: %.100s", len(got), got)
	}
}

// An allocator that goes back to the bundle in force after one the replica
// refused has nothing refused left: the heartbeats stop reporting the
// refusal, and the bundle request names the bundle in force, so the
// allocator holds it rather than sending the whole bundle at each request.
func TestARefusedBundleTakenBackIsNoLongerReported(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	c.manager.check = func(configPath string) error {
		if b, _ := os.ReadFile(configPath); string(b) == "broken\n" { // #nosec G304 -- a test's file
			return errors.New("collectors must not be empty")
		}
		return nil
	}
	good := a.serveFiles(map[string]string{"config.yaml": "good\n"})
	c.waitFor(t, EventInstalled)
	a.serveFiles(map[string]string{"config.yaml": "broken\n"})
	c.waitFor(t, EventRefused)
	a.heartbeatWhere(t, "with the refusal", func(hb sentHeartbeat) bool { return hb.Refused != nil })
	if again := a.serveFiles(map[string]string{"config.yaml": "good\n"}); again != good {
		t.Fatalf("the same files made generation %s, not %s", again, good)
	}
	a.heartbeatWhere(t, "without the refusal", func(hb sentHeartbeat) bool { return hb.Generation == good && hb.Refused == nil })
	a.bundleRequestNaming(t, good)
	if _, reloads := c.manager.state(); len(reloads) != 1 {
		t.Errorf("the bundle in force was reloaded: %q", reloads)
	}
}

// A bundle the reload refuses, although the check let it through, is swapped
// back: the files of the generation before are in place again, its
// directory is kept and the refused one's removed, and the refusal is
// reported.
func TestABundleTheReloadRefusesIsSwappedBack(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	c.manager.refuse = func(config string) bool { return config == "refused\n" }
	good := a.serveFiles(map[string]string{"config.yaml": "good\n", "keep/a.yaml": "a\n"})
	c.waitFor(t, EventInstalled)
	bad := a.serveFiles(map[string]string{"config.yaml": "refused\n", "other.yaml": "o\n"})
	if e := c.waitFor(t, EventRefused); e.Generation != bad {
		t.Fatalf("refused %+v", e)
	}
	if got := c.read("config.yaml") + c.read("keep/a.yaml") + c.read("other.yaml"); got != "good\na\n-" {
		t.Errorf("after the refused reload the files read %q", got)
	}
	if CachedGeneration(c.dir) != good {
		t.Errorf("the cache directory holds %q, want %q", CachedGeneration(c.dir), good)
	}
	if got := generations(t, c.dir); len(got) != 1 || got[0] != good {
		t.Errorf("generation directories %v", got)
	}
	if inForce, reloads := c.manager.state(); inForce != "good\n" || len(reloads) != 2 {
		t.Errorf("in force %q after %q", inForce, reloads)
	}
	if hb := a.heartbeatWhere(t, "with the refusal", func(hb sentHeartbeat) bool { return hb.Refused != nil }); hb.Refused.Generation != bad || hb.Generation != good {
		t.Errorf("heartbeat %+v", hb.Heartbeat)
	}
}

// A bundle whose files could leave the cache directory, or take a name the
// cache directory keeps for itself, that has no configuration, or whose
// generation is not its files' digest, is refused before anything is
// written.
func TestABundleThatCouldLeaveTheCacheDirectoryIsRefusedUnwritten(t *testing.T) {
	for name, b := range map[string]allocapi.Bundle{
		"a parent":            {Files: map[string]string{"config.yaml": "c\n", "../escape.yaml": "x"}},
		"an absolute path":    {Files: map[string]string{"config.yaml": "c\n", "/etc/escape.yaml": "x"}},
		"the cache's own":     {Files: map[string]string{"config.yaml": "c\n", "..data/config.yaml": "x"}},
		"a generation's name": {Files: map[string]string{"config.yaml": "c\n", "..gen-0/x": "x"}},
		"no configuration":    {Files: map[string]string{"collectors/a.yaml": "x"}},
		"a wrong generation":  {Generation: "0123456789abcdef0123456789abcdef", Files: map[string]string{"config.yaml": "c\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			a := newFakeAllocator(t)
			c := startClient(t, a, nil)
			if b.Generation == "" {
				b.Seal()
			}
			a.serveBundle(b)
			c.waitFor(t, EventRefused)
			entries, err := os.ReadDir(c.dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("the cache directory holds %d entries after the refusal", len(entries))
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(c.dir), "escape.yaml")); err == nil {
				t.Error("a file was written outside the cache directory")
			}
		})
	}
}

// A bundle that names a file also as a directory of another could never be
// written: it is refused, reported to the allocator and counted as refused,
// not failed as a write and fetched again.
func TestABundleWithAFileThatIsAlsoADirectoryIsRefused(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	good := a.serveFiles(map[string]string{"config.yaml": "good\n"})
	c.waitFor(t, EventInstalled)
	bad := a.serveFiles(map[string]string{"config.yaml": "c\n", "teams": "t\n", "teams/a.yaml": "a\n"})
	if e := c.waitFor(t, EventRefused); e.Generation != bad || !strings.Contains(e.Err.Error(), "both as a file and as a directory") {
		t.Fatalf("refused %+v", e)
	}
	hb := a.heartbeatWhere(t, "with the refusal", func(hb sentHeartbeat) bool { return hb.Refused != nil })
	if hb.Generation != good || hb.Refused.Generation != bad {
		t.Errorf("heartbeat %+v %+v", hb.Heartbeat, hb.Refused)
	}
	if st := c.Status(); st.Refused != 1 || st.SyncErrors[StageWrite] != 0 || st.Generation != good {
		t.Errorf("status %+v", st)
	}
	a.bundleRequestNaming(t, bad)
	if got := generations(t, c.dir); len(got) != 1 || got[0] != good {
		t.Errorf("generation directories %v", got)
	}
}

// Whoever reads the cache directory finds the files of one generation: at
// every change the swap makes, the files read through the cache directory's
// links, and through ..data, are all of the generation before or all of the
// one after, and the configuration is always there.
func TestAReaderNeverFindsFilesOfTwoGenerations(t *testing.T) {
	a := newFakeAllocator(t)
	dir := t.TempDir()
	names := []string{"config.yaml", "shared/a.yaml", "only-1.yaml", "only-2.yaml", "only-3.yaml"}
	bundle := func(n int) *allocapi.Bundle {
		g := strconv.Itoa(n)
		b := &allocapi.Bundle{Files: map[string]string{"config.yaml": g, "shared/a.yaml": g, "only-" + g + ".yaml": g}}
		b.Seal()
		return b
	}
	var checked int
	var c *testClient
	var installed bool
	c = newTestClient(t, a, dir, func(o *Options) {
		o.Step = func(change string) {
			if !installed {
				return
			}
			checked++
			seen := map[string]bool{}
			for _, root := range []string{dir, filepath.Join(dir, dataLink)} {
				for _, name := range names {
					if b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))); err == nil { // #nosec G304 -- a test's file
						seen[string(b)] = true
					} else if name == "config.yaml" {
						t.Errorf("after %q the configuration cannot be read: %v", change, err)
					}
				}
			}
			if len(seen) != 1 {
				t.Errorf("after %q the cache directory holds files of generations %v", change, seen)
			}
		}
	})
	for n := 1; n <= 3; n++ {
		if refusal, err := c.apply(bundle(n)); refusal != nil || err != nil {
			t.Fatal(refusal, err)
		}
		installed = true
		if got := c.read("config.yaml"); got != strconv.Itoa(n) {
			t.Fatalf("generation %d: the configuration reads %q", n, got)
		}
	}
	if checked < 10 {
		t.Fatalf("only %d changes were looked at", checked)
	}
}

// redirect is a transport that records each request's address and Host
// header, and sends it to the one allocator there is.
type redirect struct {
	to   string
	mu   sync.Mutex
	sent []string
}

func (r *redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.sent = append(r.sent, req.Method+" "+req.URL.Host+" Host:"+req.Host)
	r.mu.Unlock()
	req = req.Clone(req.Context())
	req.URL.Host = r.to
	return http.DefaultTransport.RoundTrip(req)
}

// A heartbeat goes to every address the allocator URL's host name resolves
// to, at the URL's port, each with the URL's host as its Host header, so two
// instances of the allocator behind one name both hear it; the bundle request
// goes to the URL as it is.
func TestHeartbeatsGoToEveryAddressTheHostResolvesTo(t *testing.T) {
	a := newFakeAllocator(t)
	to := strings.TrimPrefix(a.server.URL, "http://")
	transport := &redirect{to: to}
	var asked []string
	c := newTestClient(t, a, t.TempDir(), func(o *Options) {
		o.URL = "http://pue-allocator.monitoring.svc:8080"
		o.Transport = transport
		o.Resolve = func(_ context.Context, host string) ([]string, error) {
			asked = append(asked, host)
			return []string{"10.1.0.4", "10.1.0.5", "fd00::6"}, nil
		}
	})
	c.heartbeat(context.Background())
	got := map[string]bool{}
	for range 3 {
		hb := a.nextHeartbeat(t)
		got[hb.host] = true
	}
	if len(got) != 1 || !got["pue-allocator.monitoring.svc:8080"] {
		t.Errorf("Host headers %v", got)
	}
	if len(asked) != 1 || asked[0] != "pue-allocator.monitoring.svc" {
		t.Errorf("resolved %v", asked)
	}
	want := map[string]bool{"POST 10.1.0.4:8080 Host:pue-allocator.monitoring.svc:8080": true, "POST 10.1.0.5:8080 Host:pue-allocator.monitoring.svc:8080": true, "POST [fd00::6]:8080 Host:pue-allocator.monitoring.svc:8080": true}
	transport.mu.Lock()
	sent := append([]string(nil), transport.sent...)
	transport.mu.Unlock()
	if len(sent) != 3 {
		t.Fatalf("sent %v", sent)
	}
	for _, s := range sent {
		if !want[s] {
			t.Errorf("sent %q", s)
		}
	}
	transport.mu.Lock()
	transport.sent = nil
	transport.mu.Unlock()
	ctx := t.Context()
	go func() { _, _ = c.fetch(ctx) }()
	a.nextBundleRequest(t)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.sent) != 1 || transport.sent[0] != "GET pue-allocator.monitoring.svc:8080 Host:pue-allocator.monitoring.svc:8080" {
		t.Errorf("the bundle request went %v", transport.sent)
	}
}

// An allocator URL whose host is an IP address is heartbeated there alone,
// without a lookup.
func TestAnIPHostIsHeartbeatedAlone(t *testing.T) {
	a := newFakeAllocator(t)
	c := newTestClient(t, a, t.TempDir(), func(o *Options) {
		o.Resolve = func(context.Context, string) ([]string, error) {
			t.Error("an IP address was looked up")
			return nil, errors.New("no")
		}
	})
	c.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.host != strings.TrimPrefix(a.server.URL, "http://") {
		t.Errorf("Host %q", hb.host)
	}
	select {
	case hb := <-a.heartbeats:
		t.Errorf("a second heartbeat: %+v", hb)
	default:
	}
}

// With --allocator.token-file every request carries its token as a bearer
// token, read again for each, so a rotated token is sent from the next
// request on; without it none carries an Authorization header.
func TestTheBearerTokenIsReadAgainForEveryRequest(t *testing.T) {
	a := newFakeAllocator(t)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, a, t.TempDir(), func(o *Options) { o.TokenFile = token })
	c.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.authorization != "Bearer first" {
		t.Errorf("Authorization %q", hb.authorization)
	}
	if err := os.WriteFile(token, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.authorization != "Bearer second" {
		t.Errorf("after the rotation Authorization %q", hb.authorization)
	}
	ctx := t.Context()
	go func() { _, _ = c.fetch(ctx) }()
	if r := a.nextBundleRequest(t); r.Header.Get("Authorization") != "Bearer second" {
		t.Errorf("the bundle request's Authorization %q", r.Header.Get("Authorization"))
	}
	plain := newTestClient(t, a, t.TempDir(), nil)
	plain.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.authorization != "" {
		t.Errorf("without a token file Authorization %q", hb.authorization)
	}
}

// ShuttingDown sends a heartbeat saying so at once, before it returns, and
// every heartbeat after it says so too.
func TestShuttingDownHeartbeatsAtOnce(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	if hb := a.nextHeartbeat(t); hb.ShuttingDown {
		t.Fatal("the first heartbeat says the exporter is shutting down")
	}
	c.ShuttingDown(context.Background())
	select {
	case hb := <-a.heartbeats:
		if !hb.ShuttingDown || hb.Member != "pod-0" {
			t.Errorf("the heartbeat at the shutdown: %+v", hb.Heartbeat)
		}
	default:
		t.Fatal("ShuttingDown returned before its heartbeat was heard")
	}
	c.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); !hb.ShuttingDown {
		t.Error("a heartbeat after ShuttingDown does not say so")
	}
}

// From the shutdown on, no bundle is put in force: the allocator's next one
// for this replica holds none of its static targets, which it is to scrape
// until it stops. It neither asks for one nor takes the answer to a request
// made before, and its heartbeats go on.
func TestNoBundleIsPutInForceAfterTheShutdownBegan(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	last := a.serveFiles(map[string]string{"config.yaml": "c\n", "static-targets.yaml": "t\n"})
	if e := c.waitFor(t, EventInstalled); e.Generation != last {
		t.Fatalf("installed %q, want %q", e.Generation, last)
	}
	a.bundleRequestNaming(t, last)
	c.ShuttingDown(context.Background())
	c.ShuttingDown(context.Background())
	next := a.serveFiles(map[string]string{"config.yaml": "c\n"})
	for range 3 {
		c.heartbeat(context.Background())
	}
	if unchanged, ok, _ := c.syncOnce(context.Background()); !unchanged || !ok {
		t.Errorf("an answer that came after the shutdown began: unchanged %v, ok %v, want it dropped without a failure", unchanged, ok)
	}
	if _, reloads := c.manager.state(); c.manager.Generation() != last || len(reloads) != 1 {
		t.Errorf("in force %q after %d reloads, want %q after one, and not %q", c.manager.Generation(), len(reloads), last, next)
	}
	if st := c.Status(); st.SyncErrors[StageFetch] != 0 {
		t.Errorf("the bundle request the shutdown ended was counted as a failure: %+v", st)
	}
}

// A heartbeat names the generation in force from the moment its
// configuration answers probes, which is before the reload that put it in
// force has returned to the client: the heartbeat a shutdown sends at once
// in that while said no generation, of an exporter that was answering with
// the bundle's configuration.
func TestAHeartbeatNamesTheGenerationInForceBeforeItsReloadHasReturned(t *testing.T) {
	a := newFakeAllocator(t)
	held, release := make(chan struct{}), make(chan struct{})
	c := startClient(t, a, nil)
	c.manager.mu.Lock()
	c.manager.held, c.manager.release = held, release
	c.manager.mu.Unlock()
	if hb := a.nextHeartbeat(t); hb.Generation != "" {
		t.Fatalf("the first heartbeat: %+v", hb.Heartbeat)
	}
	generation := a.serveFiles(map[string]string{"config.yaml": "collectors: first\n"})
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the bundle was not put in force")
	}
	// The configuration is in force, and its reload has not returned.
	c.ShuttingDown(context.Background())
	hb := a.heartbeatWhere(t, "a heartbeat that says the exporter is shutting down", func(hb sentHeartbeat) bool { return hb.ShuttingDown })
	close(release)
	if hb.Generation != generation {
		t.Errorf("the heartbeat of a shutdown while the reload was returning names generation %q, want %q, which was in force", hb.Generation, generation)
	}
	if e := c.waitFor(t, EventInstalled); e.Generation != generation {
		t.Fatalf("installed %q, want %q", e.Generation, generation)
	}
}

// An allocator that answers a bundle request without a change at once, as
// one that does not hold requests would, is not asked again at once: each
// next request waits the least backoff, so the loop never spins. An answer
// that took as long as the backoff is one the allocator held, and is asked
// again at once; the requests are answered in memory, on synctest's clock, so
// that none is taken for one on a busy machine.
func TestAnAnswerWithoutAChangeIsNotAskedAgainAtOnce(t *testing.T) {
	a := newFakeAllocator(t)
	a.noWait = true
	synctest.Test(t, func(t *testing.T) {
		const least = 20 * time.Millisecond
		unchanged := make(chan time.Time, 256)
		startClient(t, a, func(o *Options) {
			o.Transport = a.inMemory()
			o.MinBackoff = least
			o.Event = func(e Event) {
				if e.Kind == EventUnchanged {
					unchanged <- time.Now()
				}
			}
		})
		a.serveFiles(map[string]string{"config.yaml": "c\n"})
		next := func() time.Time {
			select {
			case at := <-unchanged:
				return at
			case <-time.After(30 * time.Second):
				t.Fatal("timed out waiting for an answer without a change")
			}
			return time.Time{}
		}
		last := next()
		for range 4 {
			at := next()
			if gap := at.Sub(last); gap != least {
				t.Errorf("an answer without a change was asked for again after %s, want %s", gap, least)
			}
			last = at
		}
	})
}

// A wake that brings no news, as from a heartbeat reply checked against the
// bundle loop's last bundle just before the loop fetched the one it names,
// does not cut short the wait after an answer without a change; one whose
// reply named a bundle not yet fetched does. Each wake is sent once the loop
// waits: one sent while the answer is still being handled is older than it,
// and the loop drops it.
func TestAWakeWithoutNewsDoesNotCutTheWaitShort(t *testing.T) {
	a := newFakeAllocator(t)
	a.noWait = true
	synctest.Test(t, func(t *testing.T) {
		const least = 300 * time.Millisecond
		unchanged := make(chan time.Time, 256)
		c := newTestClient(t, a, t.TempDir(), func(o *Options) {
			o.Transport = a.inMemory()
			o.MinBackoff = least
			o.Event = func(e Event) {
				if e.Kind == EventUnchanged {
					unchanged <- time.Now()
				}
			}
		})
		// The loop's own timer, which says when the loop begins to wait.
		waiting, timer := make(chan struct{}, 64), c.newTimer
		c.newTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
			fired, stop := timer(d)
			waiting <- struct{}{}
			return fired, stop
		}
		runClient(t, c)
		await := func(what string, ch <-chan time.Time) time.Time {
			t.Helper()
			select {
			case at := <-ch:
				return at
			case <-time.After(30 * time.Second):
				t.Fatal("timed out waiting for " + what)
			}
			return time.Time{}
		}
		waits := func() {
			t.Helper()
			select {
			case <-waiting:
			case <-time.After(30 * time.Second):
				t.Fatal("timed out waiting for the bundle loop to wait")
			}
		}
		generation := a.serveFiles(map[string]string{"config.yaml": "c\n"})
		at := await("an answer without a change", unchanged)
		waits()
		// The reply named the bundle the loop has, and woke it all the same.
		c.mu.Lock()
		c.heard = generation
		c.mu.Unlock()
		signal(c.wake)
		if gap := await("the next answer without a change", unchanged).Sub(at); gap != least {
			t.Fatalf("a wake without news asked again after %s, not the least backoff of %s", gap, least)
		}
		waits()
		// A reply naming a bundle the loop has not fetched wakes it at once.
		at = time.Now()
		c.mu.Lock()
		c.heard = "newer"
		c.mu.Unlock()
		signal(c.wake)
		if gap := await("the request a wake with news makes", unchanged).Sub(at); gap != 0 {
			t.Errorf("a wake with news waited %s", gap)
		}
	})
}

// A heartbeat whose reply names the generation the bundle loop fetched while
// the reply was on its way does not wake the loop: the bundle is no news,
// and a wake would cut short the wait after an answer without a change.
func TestAHeartbeatReplyAlreadySeenDoesNotWakeTheBundleLoop(t *testing.T) {
	const generation = "g1"
	received, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(received)
		<-release
		_ = json.NewEncoder(w).Encode(allocapi.HeartbeatReply{Generation: generation})
	}))
	t.Cleanup(server.Close)
	c := newTestClient(t, newFakeAllocator(t), t.TempDir(), func(o *Options) { o.URL = server.URL })
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.heartbeat(context.Background())
	}()
	<-received
	c.mu.Lock()
	c.seen, c.inForce = generation, generation
	c.mu.Unlock()
	close(release)
	<-done
	select {
	case <-c.wake:
		t.Error("a heartbeat reply naming the generation already fetched woke the bundle loop")
	default:
	}
}

// A heartbeat reply naming the bundle in force says it is still this
// replica's, as an answer to a bundle request does: the allocator holds such
// a request for up to 30s, and the status page said for as long that it was
// last heard from before it. One naming another bundle says nothing of when
// the two last agreed.
func TestAHeartbeatReplyNamingTheBundleInForceIsASync(t *testing.T) {
	a := newFakeAllocator(t)
	c := newTestClient(t, a, t.TempDir(), nil)
	c.mu.Lock()
	c.seen, c.inForce = "g1", "g1"
	c.mu.Unlock()
	a.serveBundle(allocapi.Bundle{Generation: "g2"})
	c.heartbeat(context.Background())
	if at := c.Status().LastSync; !at.IsZero() {
		t.Errorf("a reply naming another bundle set the last sync to %v", at)
	}
	a.serveBundle(allocapi.Bundle{Generation: "g1"})
	c.heartbeat(context.Background())
	if at := c.Status().LastSync; time.Since(at) > time.Minute {
		t.Errorf("after a reply naming the bundle in force the last sync is %v, want now", at)
	}
}

// A bundle request that fails, and a bundle that cannot be written into the
// cache directory, are counted by stage and tried again.
func TestFailuresAreCountedByStageAndTriedAgain(t *testing.T) {
	a := newFakeAllocator(t)
	a.failBundle = http.StatusServiceUnavailable
	c := startClient(t, a, nil)
	c.waitFor(t, EventError)
	c.waitFor(t, EventError)
	if st := c.Status(); st.SyncErrors[StageFetch] < 2 || st.SyncErrors[StageWrite] != 0 {
		t.Errorf("status %+v", st)
	}
	notADirectory := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADirectory, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b := newFakeAllocator(t)
	b.serveFiles(map[string]string{"config.yaml": "c\n"})
	w := startClient(t, b, func(o *Options) { o.CacheDir = notADirectory })
	w.waitFor(t, EventError)
	w.waitFor(t, EventError)
	if st := w.Status(); st.SyncErrors[StageWrite] < 2 || st.Generation != "" {
		t.Errorf("status %+v", st)
	}
	down := newTestClient(t, a, t.TempDir(), func(o *Options) { o.URL = "http://127.0.0.1:1" })
	down.heartbeat(context.Background())
	if st := down.Status(); st.SyncErrors[StageHeartbeat] != 1 {
		t.Errorf("status after a heartbeat nobody heard: %+v", st)
	}
}

// An allocator whose member list has not formed answers 503 with
// Retry-After, which is no failure: nothing is counted, and the next request
// waits Retry-After, bounded by the most backoff, here 40ms of the
// allocator's 1s. Once the allocator serves the bundle, it is put in force.
func TestAnAllocatorWithoutAMemberListIsAskedAgainAfterRetryAfter(t *testing.T) {
	a := newFakeAllocator(t)
	a.failBundle, a.retryAfter = http.StatusServiceUnavailable, "1"
	const most = 40 * time.Millisecond
	// The answers are timed where the client gives them, before it waits,
	// rather than where this test reads them: a test goroutine scheduled
	// late reads one event late and sees the next gap that much shorter
	// than the client waited.
	var mu sync.Mutex
	var answered []time.Time
	c := startClient(t, a, func(o *Options) {
		o.MaxBackoff = most
		given := o.Event
		o.Event = func(e Event) {
			if e.Kind == EventNotSettled {
				mu.Lock()
				answered = append(answered, time.Now())
				mu.Unlock()
			}
			given(e)
		}
	})
	for range 3 {
		if e := c.waitFor(t, EventNotSettled); e.Err == nil || !strings.Contains(e.Err.Error(), "the allocator is not ready") {
			t.Errorf("event %+v", e)
		}
	}
	mu.Lock()
	for i := 1; i < len(answered); i++ {
		if gap := answered[i].Sub(answered[i-1]); gap < most {
			t.Errorf("asked again after %s, want Retry-After bounded by %s", gap, most)
		}
	}
	mu.Unlock()
	if st := c.Status(); st.SyncErrors[StageFetch] != 0 {
		t.Errorf("an allocator without a member list was counted as a failure: %+v", st)
	}
	a.mu.Lock()
	a.failBundle = 0
	a.mu.Unlock()
	generation := a.serveFiles(map[string]string{"config.yaml": "c\n"})
	if e := c.waitFor(t, EventInstalled); e.Generation != generation {
		t.Errorf("installed %q, want %q", e.Generation, generation)
	}
}

// A client made with the generation found in the cache directory, as a
// restart is, says it in its first heartbeat and names it in its first
// bundle request, so the allocator holds it rather than sending the same
// bundle again.
func TestARestartResumesFromTheCacheDirectory(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	generation := a.serveFiles(map[string]string{"config.yaml": "c\n"})
	c.waitFor(t, EventInstalled)
	again := newTestClient(t, a, c.dir, func(o *Options) { o.Generation = CachedGeneration(c.dir) })
	if again.Status().Generation != generation || again.Status().InForceAt.IsZero() {
		t.Fatalf("resumed with %+v, want %q in force since the start", again.Status(), generation)
	}
	if fresh := newTestClient(t, a, t.TempDir(), nil); !fresh.Status().InForceAt.IsZero() {
		t.Errorf("a client with no bundle has one in force since %v", fresh.Status().InForceAt)
	}
	again.heartbeat(context.Background())
	if hb := a.heartbeatWhere(t, "from the restart", func(hb sentHeartbeat) bool { return hb.Generation == generation }); hb.Refused != nil {
		t.Errorf("heartbeat %+v", hb.Heartbeat)
	}
	ctx := t.Context()
	go func() { _, _ = again.fetch(ctx) }()
	a.bundleRequestNaming(t, generation)
}

// A restart takes the share of the cluster's rate limits of the bundle it
// resumes from, which the allocator, holding the same generation, does not
// send again.
func TestARestartTakesTheRateShareOfTheCachedBundle(t *testing.T) {
	a := newFakeAllocator(t)
	c := startClient(t, a, nil)
	a.serveFiles(map[string]string{"config.yaml": "c\n", allocapi.RateShareFile: allocapi.RateShareText(0.5)})
	c.waitFor(t, EventInstalled)
	var shares []float64
	newTestClient(t, a, c.dir, func(o *Options) {
		o.Generation = CachedGeneration(c.dir)
		o.RateShare = func(share float64) { shares = append(shares, share) }
	})
	if !slices.Equal(shares, []float64{0.5}) {
		t.Errorf("shares %v at the restart, want 0.5", shares)
	}
}

// --allocator.url is an http URL with a host and nothing after its path.
func TestTheAllocatorURLMustBeAPlainHTTPURL(t *testing.T) {
	for _, ok := range []string{"http://pue-allocator:8080", "http://10.0.0.1:8080/prefix", "http://[fd00::1]:8080"} {
		if _, err := ParseURL(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "pue-allocator:8080", "https://pue-allocator", "http://", "http://u:p@a:1", "http://a:1/?x=1", "http://a:1/#f", "ftp://a"} {
		if _, err := ParseURL(bad); err == nil || !strings.Contains(err.Error(), "--allocator.url") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// A heartbeat built before ShuttingDown, and still on its way, is waited for
// before the one saying the replica is shutting down is sent: the allocator
// keeps the last heartbeat it hears, and the earlier one arriving after
// would put the replica back in the member list. The allocator here holds
// the earlier heartbeat, unheard, until the later one arrives or 100ms have
// passed; the last it hears must say the replica is shutting down.
func TestAHeartbeatOnItsWayIsNotHeardAfterTheShutdownOne(t *testing.T) {
	var mu sync.Mutex
	var heard []bool
	first, arrived, held := make(chan struct{}), make(chan struct{}, 8), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	n := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var hb allocapi.Heartbeat
		_ = json.NewDecoder(r.Body).Decode(&hb)
		mu.Lock()
		n++
		earliest := n == 1
		mu.Unlock()
		if earliest {
			close(first)
			<-held
		} else {
			arrived <- struct{}{}
		}
		mu.Lock()
		heard = append(heard, hb.ShuttingDown)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(allocapi.HeartbeatReply{})
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	c := newTestClient(t, newFakeAllocator(t), t.TempDir(), func(o *Options) { o.URL = server.URL })
	periodic := make(chan struct{})
	go func() {
		defer close(periodic)
		c.heartbeat(context.Background())
	}()
	<-first
	shutdown := make(chan struct{})
	go func() {
		defer close(shutdown)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.ShuttingDown(ctx)
	}()
	select {
	case <-arrived:
	case <-time.After(100 * time.Millisecond):
	}
	release()
	<-periodic
	<-shutdown
	mu.Lock()
	defer mu.Unlock()
	if len(heard) != 2 || !heard[1] {
		t.Errorf("the allocator heard shutting_down %v; the last must be true", heard)
	}
}

// fakeTimer stands in for the timer of the bundle loop's waits: each wait
// is told on waits, and ends when the test sends on fire.
type fakeTimer struct {
	waits chan time.Duration
	fire  chan time.Time
}

func useFakeTimer(c *testClient) *fakeTimer {
	f := &fakeTimer{waits: make(chan time.Duration, 64), fire: make(chan time.Time)}
	c.jitter = func(d time.Duration) time.Duration { return d }
	c.newTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		f.waits <- d
		return f.fire, func() bool { return true }
	}
	return f
}

// next is the wait the bundle loop starts next.
func (f *fakeTimer) next(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-f.waits:
		return d
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the bundle loop to wait")
	}
	return 0
}

// A failing bundle request is tried again after a backoff that doubles from
// the least to the most, with the defaults 1s to 30s.
func TestTheFailureBackoffDoublesFromTheLeastToTheMost(t *testing.T) {
	a := newFakeAllocator(t)
	a.failBundle = http.StatusInternalServerError
	c := newTestClient(t, a, t.TempDir(), func(o *Options) { o.MinBackoff, o.MaxBackoff = 0, 0 })
	timer := useFakeTimer(c)
	runClient(t, c)
	for _, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second} {
		if got := timer.next(t); got != want {
			t.Fatalf("waited %s, want %s", got, want)
		}
		timer.fire <- time.Now()
	}
}

// Each failure backoff is a random time from half to all of it, so replicas
// that lost the allocator together do not all ask again at once.
func TestTheFailureBackoffIsJittered(t *testing.T) {
	for _, d := range []time.Duration{0, 1, 2, time.Millisecond, time.Second, 30 * time.Second} {
		for range 200 {
			if got := halfToAll(d); got < d/2 || got > d {
				t.Fatalf("halfToAll(%s) = %s, outside %s to %s", d, got, d/2, d)
			}
		}
	}
	seen := map[time.Duration]bool{}
	for range 50 {
		seen[halfToAll(30*time.Second)] = true
	}
	if len(seen) < 2 {
		t.Error("halfToAll(30s) gave the same wait every time")
	}
}

// A heartbeat reply naming a new generation does not cut short the backoff
// after a failure: a failure that persists would otherwise fetch the whole
// bundle at every heartbeat. It does cut short the wait for Retry-After.
func TestAHeartbeatReplyDoesNotCutAFailureBackoffShort(t *testing.T) {
	a := newFakeAllocator(t)
	a.failBundle = http.StatusInternalServerError
	a.serveFiles(map[string]string{"config.yaml": "c\n"})
	c := newTestClient(t, a, t.TempDir(), nil)
	timer := useFakeTimer(c)
	runClient(t, c)
	if got := timer.next(t); got != time.Millisecond {
		t.Fatalf("the first backoff is %s", got)
	}
	c.heartbeat(context.Background())
	select {
	case d := <-timer.waits:
		t.Fatalf("a heartbeat reply cut the backoff short; the next wait, %s, began", d)
	case <-time.After(200 * time.Millisecond):
	}
	a.mu.Lock()
	a.retryAfter = "1"
	a.failBundle = http.StatusServiceUnavailable
	a.mu.Unlock()
	timer.fire <- time.Now()
	if got := timer.next(t); got != 10*time.Millisecond {
		t.Fatalf("the wait for Retry-After is %s", got)
	}
	c.heartbeat(context.Background())
	if got := timer.next(t); got != 10*time.Millisecond {
		t.Fatalf("after the heartbeat reply the next wait is %s", got)
	}
}

// syncBuffer is a log written by the client and read by the test.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A heartbeat error repeated at every heartbeat is logged once for each
// allocator address, though the addresses fail in turn with errors that
// name them.
func TestARepeatedHeartbeatErrorIsLoggedOncePerAddress(t *testing.T) {
	// A server that holds its port, so no other process's listener can
	// take it as a closed one's could, and answers every heartbeat at
	// 127.0.0.1 with a failure; 127.0.0.2, where nothing may listen on the
	// port while it holds it, refuses the connection.
	failing := testutil.Failing(t, http.StatusServiceUnavailable, "down")
	port := failing.URL[strings.LastIndex(failing.URL, ":")+1:]
	var logs syncBuffer
	c := newTestClient(t, newFakeAllocator(t), t.TempDir(), func(o *Options) {
		o.URL = "http://allocator.test:" + port
		o.Resolve = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1", "127.0.0.2"}, nil }
		o.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	})
	for range 3 {
		c.heartbeat(context.Background())
	}
	lines := strings.Count(logs.String(), "sync with the target allocator failed")
	if lines != 2 || !strings.Contains(logs.String(), "address=127.0.0.1") || !strings.Contains(logs.String(), "address=127.0.0.2") {
		t.Errorf("%d failures logged, want one per address:\n%s", lines, logs.String())
	}
	if st := c.Status(); st.SyncErrors[StageHeartbeat] != 6 {
		t.Errorf("status %+v", st)
	}
}

// Every heartbeat names the client's instance and the next sequence, from
// 1, so the allocator knows one arriving after a later one for an old one;
// the shutting-down heartbeat is numbered after every heartbeat before it.
// A restarted client, another process, has an instance of its own and
// counts from 1 again.
func TestHeartbeatsCarryTheInstanceAndASequence(t *testing.T) {
	a := newFakeAllocator(t)
	dir := t.TempDir()
	c := newTestClient(t, a, dir, nil)
	for want := uint64(1); want <= 3; want++ {
		c.heartbeat(context.Background())
		if hb := a.nextHeartbeat(t); hb.Instance == "" || hb.Instance != c.instance || hb.Sequence != want {
			t.Fatalf("heartbeat %d: instance %q sequence %d, want instance %q sequence %d", want, hb.Instance, hb.Sequence, c.instance, want)
		}
	}
	c.ShuttingDown(context.Background())
	if hb := a.nextHeartbeat(t); !hb.ShuttingDown || hb.Sequence != 4 {
		t.Errorf("the shutting-down heartbeat: shutting down %v sequence %d, want sequence 4", hb.ShuttingDown, hb.Sequence)
	}
	restarted := newTestClient(t, a, dir, nil)
	restarted.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.Instance == "" || hb.Instance == c.instance || hb.Sequence != 1 {
		t.Errorf("the restarted client's first heartbeat: instance %q (the old one's %q) sequence %d, want a new instance and sequence 1", hb.Instance, c.instance, hb.Sequence)
	}
}

// The client heartbeats at the interval the allocator's reply says from the
// heartbeat after it on, though it started with another, and each heartbeat
// built after the reply says it; the first, before any instance said one, says
// none.
func TestTheClientHeartbeatsAtTheIntervalTheAllocatorSays(t *testing.T) {
	a := newFakeAllocator(t)
	a.mu.Lock()
	a.announce = 1
	a.mu.Unlock()
	c := startClient(t, a, nil)
	first := a.nextHeartbeat(t)
	start := time.Now()
	second := a.nextHeartbeat(t)
	if second.Sequence != first.Sequence+1 || time.Since(start) > 20*time.Second {
		t.Errorf("the heartbeat after the first came %s later with sequence %d", time.Since(start), second.Sequence)
	}
	if got := c.heartbeatInterval(); got != time.Second {
		t.Errorf("the heartbeat interval in force is %s, want 1s", got)
	}
	if first.IntervalSeconds != 0 || second.IntervalSeconds != 1 {
		t.Errorf("the heartbeats said the intervals %v and %v, want none and 1", first.IntervalSeconds, second.IntervalSeconds)
	}
}

// A replica says no interval_seconds until an instance of the allocator has
// said an interval: the one it starts with is the client's default, or
// Options', no instance's, and an instance that has just started would take
// it for the interval the replicas told by the instances before it heartbeat
// at. Once an instance has said one, every heartbeat says the longest said,
// also while no instance says one any more.
func TestAReplicaSaysNoIntervalUntilAnInstanceDoes(t *testing.T) {
	for _, configured := range []time.Duration{0, 4 * time.Second} {
		a := newFakeAllocator(t)
		c := newTestClient(t, a, t.TempDir(), func(o *Options) { o.HeartbeatInterval = configured })
		for range 2 {
			c.heartbeat(context.Background())
			if hb := a.nextHeartbeat(t); hb.IntervalSeconds != 0 {
				t.Errorf("started with %s, before any instance said an interval a heartbeat said interval_seconds %v", configured, hb.IntervalSeconds)
			}
		}
		a.mu.Lock()
		a.announce = 5
		a.mu.Unlock()
		c.heartbeat(context.Background())
		if hb := a.nextHeartbeat(t); hb.IntervalSeconds != 0 {
			t.Errorf("started with %s, the heartbeat answered with the first interval said interval_seconds %v, built before", configured, hb.IntervalSeconds)
		}
		a.mu.Lock()
		a.announce = 0
		a.mu.Unlock()
		for range 2 {
			c.heartbeat(context.Background())
			if hb := a.nextHeartbeat(t); hb.IntervalSeconds != 5 {
				t.Errorf("started with %s, after an instance said 5s a heartbeat said interval_seconds %v, want 5", configured, hb.IntervalSeconds)
			}
		}
	}
}

// An interval the allocator says outside allocapi's bounds is taken as the
// nearest bound, so a bogus reply can make the client neither heartbeat
// without pause nor fall silent.
func TestABogusHeartbeatIntervalIsKeptWithinTheBounds(t *testing.T) {
	a := newFakeAllocator(t)
	c := newTestClient(t, a, t.TempDir(), nil)
	for announce, want := range map[float64]time.Duration{0.001: allocapi.MinHeartbeatInterval, -5: allocapi.MinHeartbeatInterval,
		1e300: allocapi.MaxHeartbeatInterval, 121: allocapi.MaxHeartbeatInterval, 2.5: 2500 * time.Millisecond} {
		a.mu.Lock()
		a.announce = announce
		a.mu.Unlock()
		c.heartbeat(context.Background())
		a.nextHeartbeat(t)
		if got := c.heartbeatInterval(); got != want {
			t.Errorf("announced %v seconds: the interval in force is %s, want %s", announce, got, want)
		}
	}
}

// instances is the allocator's instances at their addresses, as a transport:
// each answers a heartbeat with the reply or the status its address has.
type instances struct {
	mu      sync.Mutex
	replies map[string]string
}

func (c *instances) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	c.mu.Lock()
	reply, ok := c.replies[req.URL.Hostname()]
	c.mu.Unlock()
	rec := httptest.NewRecorder()
	if ok {
		_, _ = io.WriteString(rec, reply)
	} else {
		http.Error(rec, "down", http.StatusServiceUnavailable)
	}
	return rec.Result(), nil
}

func (c *instances) set(replies map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replies = replies
}

// With several instances of the allocator the client heartbeats at the
// shortest interval those that answered say, so each hears it within its own;
// an instance that says none, from a release without it, or does not answer
// changes nothing, and a client told nothing heartbeats every 10s.
func TestTheShortestIntervalOfTheInstancesIsTaken(t *testing.T) {
	a := newFakeAllocator(t)
	transport := &instances{}
	c := newTestClient(t, a, t.TempDir(), func(o *Options) {
		o.URL = "http://pue-allocator.monitoring.svc:9116"
		o.Transport = transport
		o.HeartbeatInterval = 0
		o.Resolve = func(context.Context, string) ([]string, error) {
			return []string{"10.1.0.4", "10.1.0.5", "10.1.0.6"}, nil
		}
	})
	for _, step := range []struct {
		what    string
		replies map[string]string
		want    time.Duration
	}{
		{"no instance says an interval", map[string]string{"10.1.0.4": `{"generation":""}`, "10.1.0.5": `{"generation":""}`}, 10 * time.Second},
		{"three instances, one saying none", map[string]string{"10.1.0.4": `{"heartbeat_interval_seconds":7}`, "10.1.0.5": `{"heartbeat_interval_seconds":3}`, "10.1.0.6": `{}`}, 3 * time.Second},
		{"the instance saying 3s down", map[string]string{"10.1.0.4": `{"heartbeat_interval_seconds":7}`, "10.1.0.6": `{}`}, 7 * time.Second},
		{"every instance down", map[string]string{}, 7 * time.Second},
		{"an instance saying none alone", map[string]string{"10.1.0.6": `{}`}, 7 * time.Second},
	} {
		transport.set(step.replies)
		c.heartbeat(context.Background())
		if got := c.heartbeatInterval(); got != step.want {
			t.Errorf("%s: the interval in force is %s, want %s", step.what, got, step.want)
		}
	}
}

// hungInstance is a transport of two allocator instances: the one at hung takes
// every heartbeat and never answers, until the request is given up on; the
// other answers at once with a 1s interval, and notes when it heard each.
// A bundle request is answered 503.
type hungInstance struct {
	hung  string
	mu    sync.Mutex
	heard []time.Time
	given []time.Duration
}

func (h *hungInstance) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	rec := httptest.NewRecorder()
	if req.URL.Path != allocapi.HeartbeatPath {
		http.Error(rec, "no bundle here", http.StatusServiceUnavailable)
		return rec.Result(), nil
	}
	if req.URL.Hostname() == h.hung {
		start := time.Now()
		<-req.Context().Done()
		h.mu.Lock()
		h.given = append(h.given, time.Since(start))
		h.mu.Unlock()
		return nil, req.Context().Err()
	}
	h.mu.Lock()
	h.heard = append(h.heard, time.Now())
	h.mu.Unlock()
	_, _ = io.WriteString(rec, `{"heartbeat_interval_seconds":1}`)
	return rec.Result(), nil
}

// An instance of the allocator that hangs delays only the heartbeats to itself:
// at a 1s interval, a member TTL of 3s, the instance beside it hears the
// replica every second, and each heartbeat to the hung instance, and each
// lookup of the instances' addresses, is given up on within the interval
// rather than after 5s.
func TestAHungInstanceDoesNotDelayTheHeartbeatsToTheOthers(t *testing.T) {
	a := newFakeAllocator(t)
	synctest.Test(t, func(t *testing.T) {
		transport := &hungInstance{hung: "10.1.0.4"}
		var mu sync.Mutex
		var lookups []time.Duration
		c := startClient(t, a, func(o *Options) {
			o.URL = "http://pue-allocator.monitoring.svc:9116"
			o.Transport = transport
			o.HeartbeatInterval = time.Second
			o.Resolve = func(ctx context.Context, _ string) ([]string, error) {
				if deadline, ok := ctx.Deadline(); ok {
					mu.Lock()
					lookups = append(lookups, time.Until(deadline))
					mu.Unlock()
				}
				return []string{"10.1.0.4", "10.1.0.5"}, nil
			}
			// The bundle requests all fail; at the test client's backoff of
			// milliseconds their events would fill the events channel, and the
			// next event would hold up a heartbeat.
			o.MinBackoff, o.MaxBackoff = time.Second, time.Second
		})
		time.Sleep(4500 * time.Millisecond)
		if got := c.heartbeatInterval(); got != time.Second {
			t.Errorf("the interval in force is %s, want 1s", got)
		}
		transport.mu.Lock()
		heard, given := append([]time.Time(nil), transport.heard...), append([]time.Duration(nil), transport.given...)
		transport.mu.Unlock()
		if len(heard) < 5 {
			t.Fatalf("the instance that answers heard %d heartbeats in 4.5s at a 1s interval", len(heard))
		}
		for i := 1; i < len(heard); i++ {
			if gap := heard[i].Sub(heard[i-1]); gap > time.Second {
				t.Errorf("the instance that answers heard heartbeat %d %s after the one before", i+1, gap)
			}
		}
		if len(given) == 0 {
			t.Error("no heartbeat to the hung instance was given up on in 4.5s")
		}
		for _, d := range given {
			if d > time.Second {
				t.Errorf("a heartbeat to the hung instance was given up on after %s, more than the 1s interval", d)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, d := range lookups {
			if d > time.Second {
				t.Errorf("a lookup of the instances' addresses was bounded by %s, more than the 1s interval", d)
			}
		}
	})
}

// slowAnnouncer is a transport of two allocator instances: the one at
// announcer answers heartbeats after 200ms saying a 1s interval, the other
// at once saying none, noting how many it heard. A bundle request is
// answered 503.
type slowAnnouncer struct {
	announcer string
	heard     atomic.Int32
}

func (s *slowAnnouncer) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	rec := httptest.NewRecorder()
	switch {
	case req.URL.Path != allocapi.HeartbeatPath:
		http.Error(rec, "no bundle here", http.StatusServiceUnavailable)
	case req.URL.Hostname() == s.announcer:
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(rec, `{"heartbeat_interval_seconds":1}`)
	default:
		s.heard.Add(1)
		_, _ = io.WriteString(rec, `{}`)
	}
	return rec.Result(), nil
}

// An interval one instance says takes effect at once for the heartbeats to
// every instance, though each has a schedule of its own: the instance that
// says none, and whose schedule waited the hour the client started with, is
// heartbeated every second from then on.
func TestAnAnnouncedIntervalReachesTheScheduleOfEveryInstance(t *testing.T) {
	a := newFakeAllocator(t)
	synctest.Test(t, func(t *testing.T) {
		transport := &slowAnnouncer{announcer: "10.1.0.4"}
		c := startClient(t, a, func(o *Options) {
			o.URL = "http://pue-allocator.monitoring.svc:9116"
			o.Transport = transport
			o.Resolve = func(context.Context, string) ([]string, error) { return []string{"10.1.0.4", "10.1.0.5"}, nil }
			// The bundle requests all fail; at the test client's backoff of
			// milliseconds their events would fill the events channel, and the
			// next event would hold up a heartbeat.
			o.MinBackoff, o.MaxBackoff = time.Second, time.Second
		})
		time.Sleep(3500 * time.Millisecond)
		if got := c.heartbeatInterval(); got != time.Second {
			t.Errorf("the interval in force is %s, want 1s", got)
		}
		if n := transport.heard.Load(); n < 4 {
			t.Errorf("the instance saying no interval heard %d heartbeats in 3.5s, want one each second", n)
		}
	})
}

// A lookup of the allocator's addresses that fails is counted and logged as
// a heartbeat failure, and the addresses it resolved to last are
// heartbeated still: a name server that is down for a while does not make
// the replica fall silent to instances that are up.
func TestAFailedLookupHeartbeatsTheAddressesResolvedLast(t *testing.T) {
	a := newFakeAllocator(t)
	port := a.server.URL[strings.LastIndex(a.server.URL, ":")+1:]
	var failing atomic.Bool
	c := newTestClient(t, a, t.TempDir(), func(o *Options) {
		o.URL = "http://allocator.test:" + port
		o.Resolve = func(context.Context, string) ([]string, error) {
			if failing.Load() {
				return nil, errors.New("no name server")
			}
			return []string{"127.0.0.1"}, nil
		}
	})
	c.heartbeat(context.Background())
	a.nextHeartbeat(t)
	failing.Store(true)
	c.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.Sequence != 2 {
		t.Errorf("the heartbeat after the failed lookup has sequence %d, want 2", hb.Sequence)
	}
	if st := c.Status(); st.SyncErrors[StageHeartbeat] != 1 {
		t.Errorf("status %+v, want the failed lookup counted", st)
	}
	fresh := newTestClient(t, a, t.TempDir(), func(o *Options) {
		o.URL = "http://allocator.test:" + port
		o.Resolve = func(context.Context, string) ([]string, error) { return nil, errors.New("no name server") }
	})
	if fresh.heartbeat(context.Background()) {
		t.Error("a heartbeat without an address resolved was sent")
	}
}

// firstHeard is a transport of allocator instances that answer every heartbeat
// at once saying a 1s interval, noting when each address first heard one
// and the interval that heartbeat said. A bundle request is answered 503.
type firstHeard struct {
	mu   sync.Mutex
	at   map[string]time.Time
	said map[string]float64
}

func (f *firstHeard) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if req.URL.Path != allocapi.HeartbeatPath {
		http.Error(rec, "no bundle here", http.StatusServiceUnavailable)
		return rec.Result(), nil
	}
	var hb allocapi.Heartbeat
	b, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()
	_ = json.Unmarshal(b, &hb)
	f.mu.Lock()
	if host := req.URL.Hostname(); f.at[host].IsZero() {
		f.at[host], f.said[host] = time.Now(), hb.IntervalSeconds
	}
	f.mu.Unlock()
	_, _ = io.WriteString(rec, `{"heartbeat_interval_seconds":1}`)
	return rec.Result(), nil
}

// A replica on a 4s interval, standing in for the longer interval of the
// instances before a rollout, is told 1s by the instance it reaches, and from
// then on looks up the instances' addresses every second, as it heartbeats:
// an instance whose address appears 300ms after the start is heartbeated
// within about a second, saying 1s, not at the lookup the old interval had
// set, 4s in. An instance told 1s waits no longer than that for the replicas
// to reach it.
func TestTheLookupFollowsAShortenedInterval(t *testing.T) {
	a := newFakeAllocator(t)
	synctest.Test(t, func(t *testing.T) {
		transport := &firstHeard{at: map[string]time.Time{}, said: map[string]float64{}}
		var second atomic.Bool
		start := time.Now()
		startClient(t, a, func(o *Options) {
			o.URL = "http://pue-allocator.monitoring.svc:9116"
			o.Transport = transport
			o.HeartbeatInterval = 4 * time.Second
			o.Resolve = func(context.Context, string) ([]string, error) {
				if second.Load() {
					return []string{"10.1.0.4", "10.1.0.5"}, nil
				}
				return []string{"10.1.0.4"}, nil
			}
			// The bundle requests all fail; at the test client's backoff of
			// milliseconds their events would fill the events channel, and the
			// next event would hold up a heartbeat.
			o.MinBackoff, o.MaxBackoff = time.Second, time.Second
		})
		time.Sleep(300 * time.Millisecond)
		second.Store(true)
		time.Sleep(4500 * time.Millisecond)
		transport.mu.Lock()
		defer transport.mu.Unlock()
		at, ok := transport.at["10.1.0.5"]
		if !ok {
			t.Fatal("the instance appearing at 0.3s heard no heartbeat in 4.8s")
		}
		// The lookup is due 1s after the one at the start.
		if found := at.Sub(start); found > time.Second {
			t.Errorf("the instance appearing at 0.3s was first heartbeated %s after the start, at a 1s interval", found.Round(time.Millisecond))
		}
		if said := transport.said["10.1.0.5"]; said != 1 {
			t.Errorf("the first heartbeat to the new instance said interval_seconds %v, want 1", said)
		}
	})
}

// saidAt is a heartbeat an instance heard: when, and the interval it said.
type saidAt struct {
	at   time.Duration
	said float64
}

// twoIntervals is a transport of two allocator instances, the one at
// 10.1.0.4 saying a 2s interval and the one at 10.1.0.5 4s, noting each
// heartbeat each heard, since start. A bundle request is answered 503.
type twoIntervals struct {
	start time.Time
	mu    sync.Mutex
	heard map[string][]saidAt
}

func (f *twoIntervals) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	if req.URL.Path != allocapi.HeartbeatPath {
		http.Error(rec, "no bundle here", http.StatusServiceUnavailable)
		return rec.Result(), nil
	}
	var hb allocapi.Heartbeat
	b, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()
	_ = json.Unmarshal(b, &hb)
	host := req.URL.Hostname()
	f.mu.Lock()
	f.heard[host] = append(f.heard[host], saidAt{time.Since(f.start), hb.IntervalSeconds})
	f.mu.Unlock()
	interval := map[string]string{"10.1.0.4": "2", "10.1.0.5": "4"}[host]
	_, _ = io.WriteString(rec, `{"heartbeat_interval_seconds":`+interval+`}`)
	return rec.Result(), nil
}

// A replica told 2s by one instance and 4s by another heartbeats each
// every 2s, the shortest, and says 4s, the longest, to both: an instance
// that has just started, with an interval shorter than the instances before
// it said, waits that long for the replicas still on the longer one. Its
// first heartbeats, sent before any instance answered, say none, or 2s
// while the 4s instance's answer is on its way; each change of what it says
// is sent to every instance at once, not at the next turn of the interval,
// so an instance that heard none first hears the longest within moments. The
// clock is synctest's, which moves only while every goroutine waits, so the
// times are exact however busy the machine is; so it is in the tests of the
// schedule above. The fake allocator, whose server waits on the network, is
// made outside.
func TestAReplicaHeartbeatsAtTheShortestAndSaysTheLongest(t *testing.T) {
	a := newFakeAllocator(t)
	synctest.Test(t, func(t *testing.T) {
		transport := &twoIntervals{start: time.Now(), heard: map[string][]saidAt{}}
		c := startClient(t, a, func(o *Options) {
			o.URL = "http://pue-allocator.monitoring.svc:9116"
			o.Transport = transport
			o.HeartbeatInterval = 0
			o.Resolve = func(context.Context, string) ([]string, error) {
				return []string{"10.1.0.4", "10.1.0.5"}, nil
			}
			// The transport fails every bundle request. At the test client's
			// backoff of milliseconds, the bundle loop's error events would
			// fill the events channel within the 5s, and the next event, a
			// heartbeat's, would then block that address's schedule.
			o.MinBackoff, o.MaxBackoff = time.Second, time.Second
		})
		time.Sleep(5 * time.Second)
		if got := c.heartbeatInterval(); got != 2*time.Second {
			t.Errorf("the interval in force is %s, want 2s, the shortest said", got)
		}
		transport.mu.Lock()
		defer transport.mu.Unlock()
		for _, host := range []string{"10.1.0.4", "10.1.0.5"} {
			heard := transport.heard[host]
			longest := slices.IndexFunc(heard, func(h saidAt) bool { return h.said == 4 })
			if longest < 0 {
				t.Errorf("%s heard no heartbeat saying 4s, the longest said, in 5s: %v", host, heard)
				continue
			}
			if heard[longest].at != 0 {
				t.Errorf("%s first heard 4s %s after the start, at the interval's turn rather than at once: %v", host, heard[longest].at.Round(time.Millisecond), heard)
			}
			for _, h := range heard[:longest] {
				if h.said != 0 && h.said != 2 {
					t.Errorf("%s heard interval_seconds %v before 4, which no instance said: %v", host, h.said, heard)
				}
			}
			var later []time.Duration
			for _, h := range heard[longest+1:] {
				if h.said != 4 {
					t.Errorf("%s heard interval_seconds %v after 4, want 4, the longest said: %v", host, h.said, heard)
					break
				}
				if h.at > 0 {
					later = append(later, h.at)
				}
			}
			// Every 2s after it, where 4s would give one.
			if want := []time.Duration{2 * time.Second, 4 * time.Second}; !slices.Equal(later, want) {
				t.Errorf("%s heard heartbeats at %v after those at the start, want %v: %v", host, later, want, heard)
			}
		}
	})
}

// Every heartbeat says the replica's capacity, and one of a client given
// none says none, which the allocator takes for 1.
func TestHeartbeatsCarryTheCapacity(t *testing.T) {
	a := newFakeAllocator(t)
	c := newTestClient(t, a, t.TempDir(), func(o *Options) { o.Capacity = 2.5 })
	c.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.Capacity != 2.5 {
		t.Errorf("the heartbeat says the capacity %v, want 2.5", hb.Capacity)
	}
	plain := newTestClient(t, a, t.TempDir(), nil)
	plain.heartbeat(context.Background())
	if hb := a.nextHeartbeat(t); hb.Capacity != 0 {
		t.Errorf("a client of no capacity says %v", hb.Capacity)
	}
}

// What an allocator that fails a bundle request says is shown as a
// broker's is, its control characters replaced and at most 200 bytes of it,
// as it is logged.
func TestWhatAFailingAllocatorSaysIsCleanedForTheLog(t *testing.T) {
	a := newFakeAllocator(t)
	a.failBundle, a.failText = http.StatusInternalServerError, "\x1b[2Jcleared "+strings.Repeat("x", 1000)
	c := newTestClient(t, a, t.TempDir(), nil)
	_, err := c.fetch(context.Background())
	if err == nil {
		t.Fatal("no error")
	}
	_, said, _ := strings.Cut(err.Error(), "500 Internal Server Error: ")
	if strings.ContainsRune(said, 0x1b) || len(said) > 200 || !strings.Contains(said, "cleared") {
		t.Errorf("%q", err)
	}
}
