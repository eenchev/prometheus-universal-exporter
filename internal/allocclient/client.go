// Package allocclient is the exporter's side of the target allocator
// (internal/allocapi). In allocator mode (--allocator.url) it heartbeats to
// every allocator instance, long-polls the allocator for its bundle, writes a
// new bundle into the cache directory where the configuration manager loads
// it, and has the manager reload it.
//
// A bundle is written beside the one in force and put in place by swapping
// one symbolic link, so whatever reads the cache directory finds one bundle
// or the other, never a mix of both (cache.go). It is checked first, as the
// reload would check it: a bundle that does not load is refused, the files
// in force stay, and the refusal is reported in the next heartbeat.
package allocclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The stages a sync with the allocator can fail at, the stage label of
// http_exporter_allocator_sync_errors_total: a heartbeat to one instance of the
// allocator, the fetch of the bundle, writing it into the cache directory, or
// the post of the views to the instance that leads.
const (
	StageHeartbeat = "heartbeat"
	StageFetch     = "fetch"
	StageWrite     = "write"
	StageViews     = "views"
)

// ReloadTrigger is the trigger the reload of a new bundle is logged with.
const ReloadTrigger = "allocator"

// DefaultWait is how long the allocator holds a bundle request that already
// has the generation it would answer, the wait parameter of BundlePath.
const DefaultWait = 30 * time.Second

// The bounds of the wait between two attempts after an error: the first
// retry after DefaultMinBackoff, each next one after twice as long, up to
// DefaultMaxBackoff. Each wait is a random time from half to all of that
// (jitter), as a collector's retry.backoff is, so replicas that all lost the
// allocator at once (it restarted, or the network between them failed) do
// not all ask again at the same moment. A bundle request answered at once
// without a change also waits DefaultMinBackoff, so an allocator that does
// not hold requests is not asked as fast as it answers.
const (
	DefaultMinBackoff = time.Second
	DefaultMaxBackoff = 30 * time.Second
)

// heartbeatTimeout bounds one heartbeat to one allocator instance, and one
// lookup of the allocator's addresses, when the heartbeat interval is not
// shorter (heartbeatBound). bundleGrace bounds how much longer than its wait
// a bundle request may take.
const (
	heartbeatTimeout = 5 * time.Second
	bundleGrace      = 15 * time.Second
)

// maxBundleBytes and maxReplyBytes bound what is read of an answer.
const (
	maxBundleBytes = 64 << 20
	maxReplyBytes  = 1 << 20
)

// Reloader is the configuration manager as the client uses it
// (config.Manager).
type Reloader interface {
	// CheckReplacement checks the files at the two paths as a reload
	// would, without putting them in force.
	CheckReplacement(configPath, targetsPath string) error
	// ReloadReplacing runs replace and reloads under the reload lock, and,
	// when the reload is refused, runs restore and reloads again. generation
	// is that of the files that replace puts in place, which the
	// configuration put in force from them carries.
	ReloadReplacing(trigger, generation string, replace func() (restore func() error, err error)) error
	// Generation is the generation of the bundle whose configuration is in
	// force, or "" before the first. It is the one ReloadReplacing was
	// given, from the moment the configuration that it put in force answers
	// probes, and never that of a refused bundle.
	Generation() string
}

// Options are what a Client is made with. URL, CacheDir, Member, Advertise
// and Manager are required.
type Options struct {
	// URL is the allocator's base URL, http://host:port.
	URL string
	// CacheDir is where bundles are written (cache.go).
	CacheDir string
	// Member and Advertise are what the heartbeats say of this replica,
	// and Capacity its --allocator.capacity, which they say too; 0 says
	// none, which the allocator takes for allocapi.DefaultCapacity.
	Member, Advertise string
	Capacity          float64
	// Version is the exporter's build version, which the heartbeats say:
	// an allocator run with --members.same-version keeps an exporter of
	// another version out of its members.
	Version string
	// StaticTargetsPath is the exporter's --web.static-targets-path, which
	// the heartbeats say, for the allocator's page to link.
	StaticTargetsPath string
	// TokenFile, when set, holds the bearer token sent with every request,
	// read again for each, so a rotated Secret is used from the next.
	TokenFile string
	Manager   Reloader
	Logger    *slog.Logger
	// Generation is the generation of the bundle in force at the start,
	// found in the cache directory (CachedGeneration), empty for none.
	Generation string
	// RateShare, when set, is given this member's share of the cluster's
	// rate limits each time a bundle is put in force, and at the start for
	// the bundle of Generation: its allocapi.RateShareFile's, or 1, the
	// whole rate, for a bundle without one (fetch.SetRateShare).
	RateShare func(share float64)
	// OTLPIdentity, when set, is what the exporter's OTLP export is sent as
	// now (model.OTLPConfig.Identity), which each heartbeat says.
	OTLPIdentity func() string
	// Results, when set, is how the static targets' last scrapes went, which
	// each heartbeat says once a bundle is in force.
	Results func() *allocapi.TargetResults
	// Views, when set, are the parts of the exporter's views, by name, which
	// are posted to the instance that asks for them (allocapi.Views).
	Views func() map[string]any

	// The rest are for tests; left zero they are the defaults.

	// Resolve gives the addresses the allocator URL's host name resolves
	// to; net.DefaultResolver.LookupHost by default.
	Resolve func(ctx context.Context, host string) ([]string, error)
	// HeartbeatInterval is the interval heartbeated at until an allocator
	// says its own, allocapi.DefaultHeartbeatInterval by default. The
	// exporter has no setting of it: the allocator's is the one in force.
	HeartbeatInterval time.Duration
	// Wait is DefaultWait by default.
	Wait time.Duration
	// MinBackoff and MaxBackoff are DefaultMinBackoff and DefaultMaxBackoff
	// by default.
	MinBackoff, MaxBackoff time.Duration
	// Transport is http.DefaultTransport's clone by default.
	Transport http.RoundTripper
	// Event, when set, is told of what the client did, once it is done.
	Event func(Event)
	// Step, when set, is called after each change made to the cache
	// directory, naming it, while the change after it has not been made.
	Step func(change string)
}

// Event is something the client did, for Options.Event.
type Event struct {
	// Kind is one of the Event... kinds.
	Kind string
	// Generation is the bundle's, for a bundle event.
	Generation string
	// Err is the error or refusal, when there was one.
	Err error
}

// The kinds of Event.
const (
	// EventHeartbeat is a heartbeat sent to one instance of the allocator, or a
	// lookup of the instances' addresses that failed; Err is the failure.
	EventHeartbeat = "heartbeat"
	// EventInstalled is a new bundle put in force.
	EventInstalled = "installed"
	// EventRefused is a new bundle refused.
	EventRefused = "refused"
	// EventUnchanged is a bundle request answered without a new bundle.
	EventUnchanged = "unchanged"
	// EventNotSettled is a bundle request the allocator answered 503 with
	// Retry-After, as it does until its member list has formed; it is
	// asked again after Retry-After, and is no failure.
	EventNotSettled = "not_settled"
	// EventError is a bundle that could not be fetched or written; it is
	// tried again after a backoff.
	EventError = "error"
)

// Status is how the client is keeping up with the allocator, for the
// self-metrics. Generation is the bundle that the client last saw put in
// force, which it learns once the reload has returned. The self-metric that
// names the generation in force reads it from the manager instead
// (config.Manager.Generation), where it is stored with the configuration.
type Status struct {
	Generation string
	// InForceAt is when Generation was put in force: when the reload that
	// put it in force returned, or, for the bundle of the cache directory
	// the exporter started with, when the client was made.
	InForceAt time.Time
	// LastSync is when the allocator last said which bundle is this
	// replica's: an answer to a bundle request, or a heartbeat reply naming
	// the bundle in force.
	LastSync   time.Time
	SyncErrors map[string]uint64
	Refused    uint64
	// MissingRequestTypes are the request types the allocator instances'
	// last answers said this build lacks, which keep it out of the members.
	MissingRequestTypes []string
	// RequiredVersion is the version an allocator instance's last answer
	// said it requires, which keeps this exporter, of another, out of the
	// members (--members.same-version); empty while none does.
	RequiredVersion string
	// OTLPShared are the other members that push over OTLP under this
	// exporter's identity, as the allocator instances' last answers said;
	// nil while there are none. It is not logged: the status page shows it.
	OTLPShared *allocapi.OTLPShared
	// ReloadError says why the allocator's latest bundle is not in force:
	// it was refused, or it could not be written to the cache directory.
	// It is empty while the latest bundle is in force.
	ReloadError string
}

// Client heartbeats to the allocator and keeps the bundle in the cache
// directory up to date. Make it with New.
type Client struct {
	o      Options
	base   *url.URL
	client *http.Client
	// wake asks the bundle loop to stop waiting for Retry-After or after an
	// answer without a change, and beat the heartbeat loop to heartbeat now.
	wake, beat chan struct{}
	// instance names this process in its heartbeats, and sequence is the
	// last heartbeat's number (allocapi.Heartbeat). A heartbeat given up on
	// may still reach the allocator after the next one, which then
	// recognises it as old.
	instance string
	sequence uint64
	// newTimer starts the wait between two bundle requests; a test makes
	// it a timer of its own.
	newTimer func(time.Duration) (<-chan time.Time, func() bool)
	// jitter makes a failure backoff a random time from half to all of it
	// (halfToAll); a test that counts the waits makes it the backoff itself.
	jitter func(time.Duration) time.Duration
	// now is the time what an instance said is stamped and aged by
	// (takeAnnounced); a test gives a clock of its own.
	now func() time.Time

	mu sync.Mutex
	// inForce is the generation of the bundle in force, and seen that of
	// the last bundle fetched, put in force or refused. The bundle request
	// states seen, so a refused bundle is not fetched again until the
	// allocator has another. inForce is set once the reload that put the
	// bundle in force has returned, so a heartbeat built while the reload
	// runs still names the previous bundle, for as long as the reload's end
	// takes; the next heartbeat, sent at once, names the new one.
	inForce, seen string
	// heard is the generation the last heartbeat reply named. The bundle
	// loop, woken while it waits, asks again only when heard is news:
	// neither seen nor in force (newsHeard).
	heard string
	// inForceAt is when inForce was put in force (Status.InForceAt).
	inForceAt time.Time
	// interval is the heartbeat interval in force: Options' value at
	// startup, then the shortest of those announced, while one is.
	// intervalChanged is closed, and made anew, when it changes, so each
	// address's schedule picks it up at once.
	interval        time.Duration
	intervalChanged chan struct{}
	// reported is the interval that the heartbeats state
	// (allocapi.Heartbeat's IntervalSeconds): the longest of those the
	// instances said (says), where interval is the shortest. It is 0, and
	// left out of the heartbeats, until an allocator instance has announced
	// one. Options' default belongs to no instance, and would tell a newly
	// started instance nothing about how long the replicas take to reach it.
	// Such an instance needs the longest, not the interval in force: while
	// an earlier instance still announces a longer interval, the replicas
	// that it has not reached yet may still be on that one, and find the new
	// instance only at their next lookup on it. highest is the longest that
	// reported has been, and earlyBeat is when a change of it last
	// heartbeated every instance at once (takeAnnounced).
	reported, highest time.Duration
	earlyBeat         time.Time
	// says is what each allocator instance said in its last answer, keyed by
	// the instance's name (allocapi.HeartbeatReply's Instance), or by the
	// address that it answered at when its answer names none: one address
	// may be answered by several instances in turn.
	says map[string]*said
	// sending holds, for each allocator address, the slot of the heartbeat
	// on its way there, one at a time. An allocator instance keeps the last
	// heartbeat that it hears, so the one that ShuttingDown sends must not be
	// overtaken by one built before it. A slot is kept once made, for an
	// address that comes back, so there are as many as addresses ever seen.
	sending map[string]chan struct{}
	// known are the addresses the allocator's host resolved to last, which
	// a failed lookup keeps heartbeating.
	known   []string
	refused *allocapi.Refusal
	// shuttingDown and leaving, closed as it is set, end the bundle loop
	// (ShuttingDown).
	shuttingDown bool
	leaving      chan struct{}
	lastSync     time.Time
	syncErrors   map[string]uint64
	refusedTotal uint64
	// lastLogged is the failure in force at each stage and allocator
	// address, so an error repeated at every try is logged once, until it
	// changes or ends: with several addresses failing, each has its own. A
	// repeat is told by the text it is recognised by (fetch.FailureOnce), so
	// one naming another local port at each try, as a lookup that times out
	// or a connection reset does, is a repeat too.
	lastLogged map[logKey]*fetch.FailureOnce
	// sameNameAt is when a heartbeat's answer last said another process
	// heartbeats under this replica's name (allocapi.HeartbeatReply).
	sameNameAt time.Time
	// missing are the request types the instances' last answers (says)
	// said this build lacks, comma-separated, so a change is logged once.
	missing string
	// required is the version an instance's last answer requires of this
	// exporter, so a change is logged once.
	required string
}

// said is what an allocator instance said in its last answer: the interval
// (0 for none), the address the answer came from, and when.
//
// answered is false once a heartbeat to that address failed afterwards. The
// instance then has no say in the interval in force until it answers again,
// because whichever instance the address leads to did not answer. It keeps
// its say in the reported interval, the longest, while its address resolves
// and it is not older than the member TTL of the longest interval said. An
// instance that is slow or restarting still has replicas on the interval
// that it said, and one behind an address that several instances answer is
// not heard at every heartbeat.
type said struct {
	interval time.Duration
	address  string
	at       time.Time
	answered bool
	// missing are the request types it said this build lacks, and
	// required the version it requires, which this exporter does not run.
	missing  []string
	required string
	// otlpShared are the other members of this exporter's OTLP identity.
	otlpShared *allocapi.OTLPShared
}

// logKey is what an error is logged once for: a stage, and for a heartbeat
// the allocator address it went to, empty for the lookup of the addresses.
type logKey struct{ stage, address string }

// New checks o and returns a client for it.
func New(o Options) (*Client, error) {
	base, err := ParseURL(o.URL)
	if err != nil {
		return nil, err
	}
	if o.CacheDir == "" || o.Member == "" || o.Advertise == "" || o.Manager == nil {
		return nil, errors.New("the allocator client needs a cache directory, a member, an address to advertise and a configuration manager")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Resolve == nil {
		o.Resolve = net.DefaultResolver.LookupHost
	}
	if o.HeartbeatInterval <= 0 {
		o.HeartbeatInterval = allocapi.DefaultHeartbeatInterval
	}
	if o.Wait <= 0 {
		o.Wait = DefaultWait
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = DefaultMinBackoff
	}
	if o.MaxBackoff < o.MinBackoff {
		o.MaxBackoff = max(DefaultMaxBackoff, o.MinBackoff)
	}
	if o.Transport == nil {
		o.Transport = http.DefaultTransport.(*http.Transport).Clone()
	}
	c := &Client{
		o: o, base: base, client: &http.Client{Transport: o.Transport},
		wake: make(chan struct{}, 1), beat: make(chan struct{}, 1),
		leaving:  make(chan struct{}),
		instance: rand.Text(),
		newTimer: func(d time.Duration) (<-chan time.Time, func() bool) {
			t := time.NewTimer(d)
			return t.C, t.Stop
		},
		now:     time.Now,
		jitter:  halfToAll,
		inForce: o.Generation, seen: o.Generation, interval: o.HeartbeatInterval, intervalChanged: make(chan struct{}),
		says: map[string]*said{}, sending: map[string]chan struct{}{},
		syncErrors: map[string]uint64{StageHeartbeat: 0, StageFetch: 0, StageWrite: 0, StageViews: 0},
		lastLogged: map[logKey]*fetch.FailureOnce{},
	}
	if o.Generation != "" {
		c.inForceAt = c.now()
	}
	c.takeCachedRateShare()
	return c, nil
}

// ParseURL checks --allocator.url: an http URL with a host, and nothing
// after its path. The allocator is served over plain HTTP.
func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("--allocator.url %q must be the allocator's http:// URL, such as http://pue-allocator:9116", raw)
	}
	return u, nil
}

// Run heartbeats until ctx ends, and keeps the bundle up to date until then
// or until ShuttingDown is called.
func (c *Client) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { c.heartbeatLoop(ctx) })
	bundles, stop := context.WithCancel(ctx)
	wg.Go(func() {
		defer stop()
		c.bundleLoop(bundles)
	})
	wg.Go(func() {
		defer stop()
		select {
		case <-c.leaving:
		case <-bundles.Done():
		}
	})
	wg.Wait()
}

// ShuttingDown makes every heartbeat from now on say that the replica is
// shutting down, and sends one at once, within ctx, so that the allocator
// takes the replica out of the member list now instead of when its
// heartbeats stop. A heartbeat already on its way, built earlier and so not
// saying it, is waited for first: the allocator keeps the last heartbeat
// that it hears, and that one arriving later would put the replica back.
// When ctx ends before it is back, the heartbeat loop sends the shutdown
// heartbeat as soon as it is.
//
// No bundle is put in force from here on. The allocator hands this replica's
// static targets to the others at once, and the bundle it then has for this
// one holds none. The replica keeps the one in force instead, and so scrapes
// and serves its last share until the process stops, while the new owners
// begin.
func (c *Client) ShuttingDown(ctx context.Context) {
	c.mu.Lock()
	if !c.shuttingDown {
		c.shuttingDown = true
		close(c.leaving)
	}
	c.mu.Unlock()
	if !c.heartbeat(ctx) {
		signal(c.beat)
	}
}

// Status returns how the client is keeping up with the allocator.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	errs := make(map[string]uint64, len(c.syncErrors))
	maps.Copy(errs, c.syncErrors)
	var missing []string
	if c.missing != "" {
		missing = strings.Split(c.missing, ",")
	}
	var reloadError string
	if c.refused != nil {
		reloadError = "bundle " + c.refused.Generation + " refused: " + c.refused.Error
	} else if _, failing := c.lastLogged[logKey{StageWrite, ""}]; failing {
		reloadError = "the latest bundle could not be written to the cache directory"
	}
	return Status{Generation: c.inForce, InForceAt: c.inForceAt, LastSync: c.lastSync, SyncErrors: errs, Refused: c.refusedTotal, MissingRequestTypes: missing, RequiredVersion: c.required, OTLPShared: c.otlpSharedSaid(), ReloadError: reloadError}
}

// event tells Options.Event of e.
func (c *Client) event(e Event) {
	if c.o.Event != nil {
		c.o.Event(e)
	}
}

// signal sends on a channel of one without waiting: a signal already
// pending is the same signal.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// failed counts a failure at stage and logs it, unless the last failure
// logged at that stage, for a heartbeat to the same allocator address, said
// the same.
func (c *Client) failed(stage, address string, err error) {
	key := logKey{stage, address}
	c.mu.Lock()
	c.syncErrors[stage]++
	failure := c.lastLogged[key]
	if failure == nil {
		failure = &fetch.FailureOnce{}
		c.lastLogged[key] = failure
	}
	repeated := !failure.New(err)
	c.mu.Unlock()
	if !repeated {
		c.o.Logger.Warn("sync with the target allocator failed; trying again", c.logAttrs(key, "error", err.Error())...)
	}
}

// recovered logs that stage, for a heartbeat to address, works again after a
// failure was logged.
func (c *Client) recovered(stage, address string) {
	key := logKey{stage, address}
	c.mu.Lock()
	_, was := c.lastLogged[key]
	delete(c.lastLogged, key)
	c.mu.Unlock()
	if was {
		c.o.Logger.Info("sync with the target allocator works again", c.logAttrs(key)...)
	}
}

// logAttrs are the attributes of a failure's log line, and more after them.
func (c *Client) logAttrs(key logKey, more ...any) []any {
	attrs := []any{"stage", key.stage, "allocator", c.base.String()}
	if key.address != "" {
		attrs = append(attrs, "address", key.address)
	}
	return append(attrs, more...)
}

// forgetAddresses drops what was logged for heartbeats to addresses that the
// allocator's host no longer resolves to, and the intervals they said: an
// allocator instance that is gone neither recovers nor fails again, and has
// no say in the interval.
func (c *Client) forgetAddresses(addrs []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.lastLogged {
		if key.stage == StageHeartbeat && key.address != "" && !slices.Contains(addrs, key.address) {
			delete(c.lastLogged, key)
		}
	}
	for key, s := range c.says {
		if !slices.Contains(addrs, s.address) {
			delete(c.says, key)
		}
	}
	c.takeAnnounced()
}

// authorize sets the bearer token from the token file on req.
func (c *Client) authorize(req *http.Request) error {
	if c.o.TokenFile == "" {
		return nil
	}
	b, err := os.ReadFile(c.o.TokenFile)
	if err != nil {
		return fmt.Errorf("reading --allocator.token-file: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return fmt.Errorf("--allocator.token-file %s is empty", c.o.TokenFile)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

// heartbeatLoop looks up the allocator's addresses at once, then every
// heartbeat interval (counted from the end of the previous lookup), and at
// once after a bundle was put in force or refused. It runs a heartbeat
// schedule of its own for each address (heartbeatAddress) until ctx ends.
// An allocator instance that is slow to answer, or hangs, therefore delays
// only the heartbeats to itself: every other instance keeps hearing the
// replica every interval, where one round waiting for every instance would
// let a hung one make the replica late to all of them. An address that the
// host no longer resolves to has its schedule stopped; a lookup that fails
// keeps the schedules of the addresses that it resolved to last.
//
// A changed interval takes effect at once here too, as for the heartbeats:
// the next lookup follows the new interval after the last one, or comes at
// once when that is past. A replica told a shorter interval therefore looks
// up, and so finds a newly started allocator instance, within it. A newly
// started instance waits for the longest interval that the replicas it hears
// state (the allocator's firstSettle), which covers those still on an older,
// longer one (reported).
func (c *Client) heartbeatLoop(ctx context.Context) {
	type schedule struct {
		now  chan struct{}
		stop context.CancelFunc
	}
	schedules := map[string]*schedule{}
	var wg sync.WaitGroup
	defer wg.Wait()
	// last is when the lookup before ended, the zero time before the first,
	// so the first is made at once.
	var last time.Time
	for {
		beat := false
		for waiting := true; waiting; {
			c.mu.Lock()
			next, changed := last.Add(c.interval), c.intervalChanged
			c.mu.Unlock()
			timer := time.NewTimer(time.Until(next))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				waiting = false
			case <-c.beat:
				timer.Stop()
				beat, waiting = true, false
			case <-changed:
				timer.Stop()
			}
		}
		addrs := c.lookup(ctx)
		last = time.Now()
		for addr, s := range schedules {
			if !slices.Contains(addrs, addr) {
				s.stop()
				delete(schedules, addr)
			}
		}
		for _, addr := range addrs {
			if s := schedules[addr]; s != nil {
				if beat {
					signal(s.now)
				}
				continue
			}
			sctx, stop := context.WithCancel(ctx)
			s := &schedule{now: make(chan struct{}, 1), stop: stop}
			schedules[addr] = s
			wg.Go(func() { c.heartbeatAddress(sctx, addr, s.now) })
		}
	}
}

// heartbeatAddress heartbeats the allocator instance at addr at once, then
// every heartbeat interval (counted from when the previous heartbeat was
// sent), and at once on now, until ctx ends. A changed interval takes effect
// at once: the next heartbeat follows the new interval after the last.
func (c *Client) heartbeatAddress(ctx context.Context, addr string, now <-chan struct{}) {
	for {
		sent := time.Now()
		if !c.heartbeatOne(ctx, addr) {
			return
		}
		for waiting := true; waiting; {
			c.mu.Lock()
			next, changed := sent.Add(c.interval), c.intervalChanged
			c.mu.Unlock()
			timer := time.NewTimer(time.Until(next))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				waiting = false
			case <-now:
				timer.Stop()
				waiting = false
			case <-changed:
				timer.Stop()
			}
		}
	}
}

// heartbeatInterval is the heartbeat interval in force.
func (c *Client) heartbeatInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.interval
}

// heartbeatBound bounds a heartbeat to one instance, and a lookup of the
// instances' addresses: heartbeatTimeout, or the heartbeat interval when that
// is shorter, so one that hangs is given up on by the time the next is due.
func (c *Client) heartbeatBound() time.Duration {
	return min(heartbeatTimeout, c.heartbeatInterval())
}

// heartbeat sends one heartbeat to every address that the allocator URL's
// host resolves to, at once, and waits for them; ShuttingDown and tests use
// it. sent is false when there was no address to send to, or when ctx ended
// before the turn of one of them came (heartbeatOne).
func (c *Client) heartbeat(ctx context.Context) (sent bool) {
	addrs := c.lookup(ctx)
	results := make([]bool, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		wg.Go(func() { results[i] = c.heartbeatOne(ctx, addr) })
	}
	wg.Wait()
	return len(addrs) > 0 && !slices.Contains(results, false)
}

// heartbeatOne sends a heartbeat to the allocator instance at addr, built
// once the previous one to addr is back, and takes its reply.
//   - A reply naming a generation other than the last one that the bundle
//     loop has seen, by the time the reply is in, wakes the bundle loop from
//     its wait.
//   - The interval that the reply states, kept within allocapi's bounds, or
//     none, becomes the say of the instance that answered (said). The
//     interval in force is the shortest that any instance whose last
//     heartbeat was answered states (takeAnnounced), so every instance hears
//     the replica within its own interval, which a longer one would not
//     ensure.
//   - The instances last heard at an address that fails lose their say, and
//     when no instance states an interval it stays as it is, so an instance
//     that cannot be reached for a while does not undo what the others said.
//     Their say in the reported interval, the longest, is kept until the
//     address no longer resolves or the member TTL of the longest interval
//     has passed.
//
// sent is false when ctx ended before this heartbeat's turn came, and
// nothing was sent.
func (c *Client) heartbeatOne(ctx context.Context, addr string) (sent bool) {
	c.mu.Lock()
	slot := c.sending[addr]
	if slot == nil {
		slot = make(chan struct{}, 1)
		c.sending[addr] = slot
	}
	c.mu.Unlock()
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-slot }()
	// The generation is the one that the manager has in force, which it has
	// from the moment the bundle's configuration answers probes. The
	// client's own record of it is made when the reload has returned, a
	// while later on a busy machine. A heartbeat built in between, as the
	// one that a shutdown sends at once may be, used to state no generation,
	// or the previous one, for an exporter already answering with the new one.
	generation := c.o.Manager.Generation()
	identity := ""
	if c.o.OTLPIdentity != nil {
		identity = c.o.OTLPIdentity()
	}
	// Read after the generation: a bundle put in force in between has the
	// results of its targets said under the generation before it, which the
	// allocator then knows to be behind, not the other way round.
	var results *allocapi.TargetResults
	if c.o.Results != nil && generation != "" {
		results = c.o.Results()
	}
	c.mu.Lock()
	if generation == "" {
		generation = c.inForce
	}
	c.sequence++
	hb := allocapi.Heartbeat{Member: c.o.Member, Advertise: c.o.Advertise, Instance: c.instance, Sequence: c.sequence,
		ShuttingDown: c.shuttingDown, Generation: generation, Refused: c.refused, IntervalSeconds: c.reported.Seconds(), Capacity: c.o.Capacity, StaticTargetsPath: c.o.StaticTargetsPath,
		RequestTypes: fetch.BuiltRequestTypes(), Version: c.o.Version, OTLPIdentity: identity, Results: results}
	c.mu.Unlock()
	var reply allocapi.HeartbeatReply
	body, err := json.Marshal(hb)
	if err == nil {
		reply, err = c.heartbeatTo(ctx, addr, body, c.heartbeatBound())
	}
	if err != nil {
		c.failed(StageHeartbeat, addr, err)
	} else {
		c.recovered(StageHeartbeat, addr)
	}
	// What the bundle loop has seen is read now, not when the heartbeat
	// went out: a bundle it fetched while the reply was on its way is no
	// news, and waking it for one would ask again without waiting.
	c.mu.Lock()
	seen, inForce := c.seen, c.inForce
	if err == nil && reply.Generation != "" {
		c.heard = reply.Generation
		// A reply naming the bundle this replica has says so as a bundle
		// answer does, which the allocator holds back for up to Wait.
		if c.heard == inForce {
			c.lastSync = time.Now()
		}
	}
	if err != nil {
		for _, s := range c.says {
			if s.address == addr {
				s.answered = false
			}
		}
	} else {
		key := reply.Instance
		if key == "" {
			key = "address " + addr
		}
		s := &said{address: addr, at: c.now(), answered: true, missing: reply.MissingRequestTypes, required: reply.RequiredVersion, otlpShared: reply.OTLPShared}
		if reply.HeartbeatIntervalSeconds != 0 {
			s.interval = allocapi.ClampHeartbeatInterval(reply.HeartbeatIntervalSeconds)
		}
		c.says[key] = s
	}
	c.takeAnnounced()
	// The allocator hears another process under this replica's name: said
	// once while it lasts, which is until no answer has said so for a
	// member TTL.
	sameName := false
	if err == nil && reply.SameName {
		now := c.now()
		sameName = c.sameNameAt.IsZero() || now.Sub(c.sameNameAt) > allocapi.MemberTTL(c.interval)
		c.sameNameAt = now
	}
	// A build that lacks a type of the configuration's collectors: said
	// once each time the types it lacks change. They are those of every
	// instance's last answer, so instances whose configurations differ for
	// a while, as during a rollout, do not flip it at every answer.
	missing := c.missingSaid()
	missingNews := missing != c.missing
	if missingNews {
		c.missing = missing
	}
	// Another version than the allocator's, under --members.same-version:
	// said once each time it changes.
	required := c.requiredSaid()
	requiredNews := required != c.required
	if requiredNews {
		c.required = required
	}
	c.mu.Unlock()
	if requiredNews && required != "" {
		c.o.Logger.Error("the target allocator keeps this exporter out of its members: it takes only exporters of its own version (--members.same-version), and this exporter runs another; run it at the allocator's version", "version", c.o.Version, "allocator_version", required, "allocator", c.base.String())
	}
	if requiredNews && required == "" {
		c.o.Logger.Info("the target allocator no longer requires another version of this exporter; it takes it as a member again", "version", c.o.Version, "allocator", c.base.String())
	}
	if missingNews && missing != "" {
		c.o.Logger.Error("the target allocator keeps this exporter out of its members: the configuration it serves has collectors of request types this build does not include, so it would refuse the bundle; build it with those types (OPT_IN_REQUEST_TYPES for an opt-in type)", "missing_request_types", missing, "built_request_types", strings.Join(fetch.BuiltRequestTypes(), ","), "allocator", c.base.String())
	}
	if missingNews && missing == "" {
		c.o.Logger.Info("the target allocator takes this exporter as a member again: its build has every request type of the configuration's collectors", "allocator", c.base.String())
	}
	if sameName {
		c.o.Logger.Warn("the target allocator hears another exporter under this one's member name: both have the member's bundle and scrape its share of the static targets; give each exporter a name of its own with --allocator.member", "member", c.o.Member, "allocator", c.base.String())
	}
	if generation := reply.Generation; err == nil && generation != "" && generation != seen && generation != inForce {
		signal(c.wake)
	}
	c.event(Event{Kind: EventHeartbeat, Err: err})
	if err == nil {
		c.answerViews(ctx, addr, hb, reply.Views)
	}
	return true
}

// answerViews posts the exporter's views to the instance at addr when its
// reply to hb asks for them, held not being nil. An exporter without a
// configuration has none yet, and one that shuts down is about to go.
func (c *Client) answerViews(ctx context.Context, addr string, hb allocapi.Heartbeat, held map[string]string) {
	if held == nil || c.o.Views == nil || hb.Generation == "" || hb.ShuttingDown {
		return
	}
	if err := c.postViews(ctx, addr, hb, held); err != nil {
		c.failed(StageViews, addr, err)
		return
	}
	c.recovered(StageViews, addr)
}

// postViews posts the exporter's views to the instance at addr, which answered
// hb and has the parts of the digests held: the parts that differ, compressed,
// or nothing when none does.
func (c *Client) postViews(ctx context.Context, addr string, hb allocapi.Heartbeat, held map[string]string) error {
	views := allocapi.Views{Member: hb.Member, Instance: hb.Instance, Sequence: hb.Sequence, Parts: map[string]allocapi.ViewPart{}}
	news := false
	for name, v := range c.o.Views() {
		part, err := allocapi.PackPart(v, held[name])
		if err != nil {
			return fmt.Errorf("the part %s of the views: %w", name, err)
		}
		news = news || part.Data != nil
		views.Parts[name] = part
	}
	if !news && len(views.Parts) == len(held) {
		return nil
	}
	body, err := json.Marshal(views)
	if err != nil {
		return err
	}
	_, err = c.post(ctx, addr, c.base.JoinPath(allocapi.ViewsPath), "views", body, c.heartbeatBound())
	return err
}

// requiredSaid is the version an instance's last answer requires of this
// exporter, the least of them when instances differ, and empty when none
// requires one. Called under mu.
func (c *Client) requiredSaid() string {
	required := ""
	for _, s := range c.says {
		if s.required != "" && (required == "" || s.required < required) {
			required = s.required
		}
	}
	return required
}

// otlpSharedSaid are the other members of this exporter's OTLP identity, by
// the answer that named the most: an instance that has just started hears
// the members one after another. Called under mu.
func (c *Client) otlpSharedSaid() *allocapi.OTLPShared {
	var shared *allocapi.OTLPShared
	for _, s := range c.says {
		if s.otlpShared != nil && s.answered && (shared == nil || s.otlpShared.Others > shared.Others) {
			shared = s.otlpShared
		}
	}
	return shared
}

// missingSaid are the request types that any instance's last answer said
// this build lacks, sorted and comma-separated. Called under mu.
func (c *Client) missingSaid() string {
	var missing []string
	for _, s := range c.says {
		missing = append(missing, s.missing...)
	}
	slices.Sort(missing)
	return strings.Join(slices.Compact(missing), ",")
}

// takeAnnounced makes the shortest interval announced by the instances whose
// last heartbeat was answered the interval in force, and the longest that any
// instance said the one that the heartbeats state (reported), when there is
// one. It first drops what an instance said that is older than the member TTL
// of the longest said.
//
// When the reported interval grows (including when the replica is first told
// one), every instance is heartbeated at once (beat) instead of at its next
// turn. The heartbeats that a new replica sent before it heard any instance
// stated none, and a newly started instance would otherwise form its first
// member list from the replicas that came first, before it hears from them
// how long the others may take. This happens at once for a value longer than
// any said before, and at most once an interval for a value said before (one
// that comes back once an instance that was not heard for a while answers
// again). A value that shrinks waits for the next turn, since it makes no
// instance wait longer. Called under mu.
func (c *Client) takeAnnounced() {
	now := c.now()
	var longest time.Duration
	for _, s := range c.says {
		longest = max(longest, s.interval)
	}
	window := allocapi.MemberTTL(max(longest, c.interval))
	longest = 0
	var shortest time.Duration
	for key, s := range c.says {
		if now.Sub(s.at) >= window {
			delete(c.says, key)
			continue
		}
		longest = max(longest, s.interval)
		if s.answered && s.interval != 0 && (shortest == 0 || s.interval < shortest) {
			shortest = s.interval
		}
	}
	if longest != 0 && longest != c.reported {
		grew := longest > c.reported
		c.reported = longest
		if grew && (longest > c.highest || now.Sub(c.earlyBeat) >= c.interval) {
			c.highest = max(c.highest, longest)
			c.earlyBeat = now
			signal(c.beat)
		}
	}
	if shortest == 0 || shortest == c.interval {
		return
	}
	c.o.Logger.Info("heartbeating at the interval the target allocator says", "interval", shortest.String(), "was", c.interval.String())
	c.interval = shortest
	close(c.intervalChanged)
	c.intervalChanged = make(chan struct{})
}

// lookup returns the addresses that the allocator URL's host resolves to, or
// the host itself when it is an IP address. A lookup is bounded as a
// heartbeat is (heartbeatBound). One that fails is counted and logged as a
// heartbeat failure, and returns the addresses resolved last (none before
// the first).
func (c *Client) lookup(ctx context.Context) []string {
	host := c.base.Hostname()
	if net.ParseIP(host) != nil {
		return []string{host}
	}
	ctx, cancel := context.WithTimeout(ctx, c.heartbeatBound())
	defer cancel()
	addrs, err := c.o.Resolve(ctx, host)
	if err == nil && len(addrs) == 0 {
		err = errors.New("no addresses")
	}
	if err != nil {
		err = fmt.Errorf("resolving the allocator's host %s: %w", host, err)
		c.failed(StageHeartbeat, "", err)
		c.event(Event{Kind: EventHeartbeat, Err: err})
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.known
	}
	c.recovered(StageHeartbeat, "")
	c.forgetAddresses(addrs)
	c.mu.Lock()
	c.known = addrs
	c.mu.Unlock()
	return addrs
}

// heartbeatTo sends the heartbeat body to the allocator at addr, with the
// URL's host as the Host header, within timeout, and returns its reply.
func (c *Client) heartbeatTo(ctx context.Context, addr string, body []byte, timeout time.Duration) (allocapi.HeartbeatReply, error) {
	var reply allocapi.HeartbeatReply
	raw, err := c.post(ctx, addr, c.base.JoinPath(allocapi.HeartbeatPath), "heartbeat", body, timeout)
	if err != nil {
		return reply, err
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &reply); err != nil {
			return reply, fmt.Errorf("heartbeat to %s: the allocator's reply is not a heartbeat reply: %w", c.hostAt(addr), err)
		}
	}
	return reply, nil
}

// hostAt is the host and port of the allocator instance at addr.
func (c *Client) hostAt(addr string) string {
	port := c.base.Port()
	if port == "" {
		port = "80"
	}
	return net.JoinHostPort(addr, port)
}

// post posts body, a JSON object, to the URL at of the allocator instance at addr
// within timeout, and returns what a 2xx answer says. what names it in an
// error.
func (c *Client) post(ctx context.Context, addr string, at *url.URL, what string, body []byte, timeout time.Duration) ([]byte, error) {
	u := *at
	u.Host = c.hostAt(addr)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Host = c.base.Host
	req.Header.Set("Content-Type", "application/json")
	if err := c.authorize(req); err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s to %s: %w", what, u.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	if err != nil {
		return nil, fmt.Errorf("%s to %s: %w", what, u.Host, err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s to %s: the allocator answered %s: %s", what, u.Host, resp.Status, fetch.BrokerSaid(strings.TrimSpace(string(raw))))
	}
	return raw, nil
}

// retryAfter is a Retry-After header of seconds as a duration, 0 when it is
// none or not a number of seconds.
func retryAfter(header string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || seconds <= 0 {
		return 0
	}
	return time.Duration(min(seconds, 3600)) * time.Second
}

// halfToAll is a random time from half to all of d.
func halfToAll(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d - mathrand.N(d/2+1) //nolint:gosec // G404: a wait's spread, no secret
}

// bundleLoop asks the allocator for this replica's bundle, and puts each new
// one in force, until ctx ends. Each request names the last generation seen,
// and the allocator holds the request for up to Wait while it has no other.
//   - A failure is retried after a backoff that doubles up to MaxBackoff,
//     each wait a random time from half to all of it.
//   - An answer without a change that came at once waits MinBackoff, so the
//     loop never asks as fast as an allocator can answer.
//   - A heartbeat reply naming a new generation cuts short the wait for
//     Retry-After and the wait after an answer without a change, but not a
//     backoff. A failure that persists, such as a cache directory that cannot
//     be written, would otherwise fetch the whole bundle at every heartbeat.
func (c *Client) bundleLoop(ctx context.Context) {
	backoff := time.Duration(0)
	for ctx.Err() == nil {
		asked := time.Now()
		unchanged, ok, retryAfter := c.syncOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		// A heartbeat reply that woke the loop before this answer is older
		// than it.
		select {
		case <-c.wake:
		default:
		}
		var wait time.Duration
		wake := c.wake
		switch {
		case retryAfter > 0:
			backoff, wait = 0, min(max(retryAfter, c.o.MinBackoff), c.o.MaxBackoff)
		case !ok:
			backoff = min(max(backoff*2, c.o.MinBackoff), c.o.MaxBackoff)
			wait, wake = c.jitter(backoff), nil
		case unchanged && time.Since(asked) < c.o.MinBackoff:
			backoff, wait = 0, c.o.MinBackoff
		default:
			backoff = 0
			continue
		}
		c.waitOrNews(ctx, wait, wake)
	}
}

// waitOrNews waits for wait to pass, or for wake to bring news. A wake is
// news only while the generation the last heartbeat reply named is neither
// seen nor in force (newsHeard): a reply checked against seen just before
// the bundle loop fetched that same bundle can wake it after it has, and
// asking again then would cut short the wait after an answer without a
// change.
func (c *Client) waitOrNews(ctx context.Context, wait time.Duration, wake <-chan struct{}) {
	fired, stop := c.newTimer(wait)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-fired:
			return
		case <-wake:
			if c.newsHeard() {
				return
			}
		}
	}
}

// newsHeard says the last heartbeat reply named a bundle the bundle loop
// has neither seen nor put in force.
func (c *Client) newsHeard() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.heard != "" && c.heard != c.seen && c.heard != c.inForce
}

// syncOnce makes one bundle request and acts on its answer. ok is false when
// the bundle could not be fetched or written, and unchanged says that the
// answer brought no new bundle. retryAfter is set when the allocator has no
// member list yet; it is the allocator's Retry-After, and not a failure.
func (c *Client) syncOnce(ctx context.Context) (unchanged, ok bool, retryAfter time.Duration) {
	b, err := c.fetch(ctx)
	var notSettled *notSettledError
	switch {
	case err != nil && ctx.Err() != nil:
		return false, false, 0
	case errors.As(err, &notSettled):
		c.recovered(StageFetch, "")
		c.event(Event{Kind: EventNotSettled, Err: err})
		return true, true, notSettled.after
	case err != nil:
		c.failed(StageFetch, "", err)
		c.event(Event{Kind: EventError, Err: err})
		return false, false, 0
	}
	c.recovered(StageFetch, "")
	c.mu.Lock()
	if c.shuttingDown {
		// The answer to a request made before the shutdown, which may hold
		// the bundle without static targets already.
		c.mu.Unlock()
		return true, true, 0
	}
	c.lastSync = time.Now()
	same := b == nil || b.Generation == c.seen || b.Generation == c.inForce
	_, unwritten := c.lastLogged[logKey{StageWrite, ""}]
	// The allocator is back at the bundle in force after one that was
	// refused. There is nothing left to report, and the next request names
	// the bundle in force, so the allocator holds it until it has another
	// instead of answering with the whole bundle each time.
	back := b != nil && b.Generation == c.inForce && c.seen != c.inForce
	if back {
		c.seen, c.refused = c.inForce, nil
	}
	c.mu.Unlock()
	if back {
		c.o.Logger.Info("the target allocator is back at the bundle in force; the refused bundle is no longer reported", "generation", b.Generation)
		signal(c.beat)
	}
	if same && unwritten {
		// The allocator no longer has the bundle that could not be written.
		// The files in force are put back, should the write have been cut
		// short past them, and there is no failure left to report.
		if err := c.repair(); err != nil {
			c.failed(StageWrite, "", fmt.Errorf("putting the bundle in force back in the cache directory: %w", err))
			c.event(Event{Kind: EventError, Err: err})
			return false, false, 0
		}
		c.recovered(StageWrite, "")
	}
	if same {
		c.event(Event{Kind: EventUnchanged})
		return true, true, 0
	}
	refusal, err := c.apply(b)
	if err != nil {
		c.failed(StageWrite, "", err)
		c.event(Event{Kind: EventError, Generation: b.Generation, Err: err})
		return false, false, 0
	}
	c.recovered(StageWrite, "")
	c.mu.Lock()
	c.seen = b.Generation
	if refusal != nil {
		c.refused = &allocapi.Refusal{Generation: b.Generation, Error: model.CutTo(refusal.Error(), allocapi.MaxRefusalBytes, false)}
		c.refusedTotal++
	} else {
		c.inForce, c.refused = b.Generation, nil
	}
	c.mu.Unlock()
	if refusal != nil {
		c.o.Logger.Error("bundle from the target allocator refused; the configuration in force stays", "generation", b.Generation, "error", refusal.Error())
		c.event(Event{Kind: EventRefused, Generation: b.Generation, Err: refusal})
	} else {
		c.o.Logger.Info("bundle from the target allocator put in force", "generation", b.Generation, "files", len(b.Files))
		c.event(Event{Kind: EventInstalled, Generation: b.Generation})
	}
	// The allocator hears of it now rather than at the next interval.
	signal(c.beat)
	return false, true, 0
}

// notSettledError is the allocator's 503 answer with Retry-After. It has no
// member list yet, so it cannot tell this replica's share, and says when to
// ask again. A newly started allocator instance answers this way during its
// settle time, while the replica keeps the bundle that it has.
type notSettledError struct {
	after time.Duration
	text  string
}

func (e *notSettledError) Error() string {
	return "the allocator has no member list yet: " + e.text
}

// fetch asks the allocator for this replica's bundle, naming the last
// generation seen in If-None-Match, and returns it, or nil when the answer
// was 304 Not Modified.
func (c *Client) fetch(ctx context.Context) (*allocapi.Bundle, error) {
	c.mu.Lock()
	seen := c.seen
	c.mu.Unlock()
	u := c.base.JoinPath(allocapi.BundlePath)
	u.RawQuery = url.Values{"member": {c.o.Member}, "wait": {c.o.Wait.String()}}.Encode()
	ctx, cancel := context.WithTimeout(ctx, c.o.Wait+bundleGrace)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if seen != "" {
		// An entity tag is quoted (RFC 9110); the allocator's ETag is.
		req.Header.Set("If-None-Match", `"`+seen+`"`)
	}
	if err := c.authorize(req); err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bundle request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return nil, fmt.Errorf("bundle request: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return nil, nil
	case resp.StatusCode == http.StatusServiceUnavailable && retryAfter(resp.Header.Get("Retry-After")) > 0:
		return nil, &notSettledError{after: retryAfter(resp.Header.Get("Retry-After")), text: fetch.BrokerSaid(strings.TrimSpace(string(raw)))}
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("bundle request: the allocator answered %s: %s", resp.Status, fetch.BrokerSaid(strings.TrimSpace(string(raw))))
	case len(raw) > maxBundleBytes:
		return nil, fmt.Errorf("bundle request: the bundle is larger than %d bytes", maxBundleBytes)
	}
	var b allocapi.Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("bundle request: the answer is not a bundle: %w", err)
	}
	return &b, nil
}

// maxOwnersBytes bounds an answer at allocapi.OwnersPath: a name and an
// owner for each static target of one collector.
const maxOwnersBytes = 8 << 20

// Owners asks the allocator which member owns each static target of
// collector (allocapi.OwnersPath). The Collectors page asks it for the targets
// that this replica's share leaves out, so ctx should be short.
func (c *Client) Owners(ctx context.Context, collector string) (allocapi.Owners, error) {
	u := c.base.JoinPath(allocapi.OwnersPath)
	u.RawQuery = url.Values{"collector": {collector}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return allocapi.Owners{}, err
	}
	if err := c.authorize(req); err != nil {
		return allocapi.Owners{}, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return allocapi.Owners{}, fmt.Errorf("owners request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOwnersBytes+1))
	switch {
	case err != nil:
		return allocapi.Owners{}, fmt.Errorf("owners request: %w", err)
	case resp.StatusCode != http.StatusOK:
		return allocapi.Owners{}, fmt.Errorf("owners request: the allocator answered %s: %s", resp.Status, fetch.BrokerSaid(strings.TrimSpace(string(raw))))
	case len(raw) > maxOwnersBytes:
		return allocapi.Owners{}, fmt.Errorf("owners request: the answer is larger than %d bytes", maxOwnersBytes)
	}
	var owners allocapi.Owners
	if err := json.Unmarshal(raw, &owners); err != nil {
		return allocapi.Owners{}, fmt.Errorf("owners request: the answer is not a list of owners: %w", err)
	}
	return owners, nil
}

// Member is the replica's member id, --allocator.member.
func (c *Client) Member() string { return c.o.Member }
