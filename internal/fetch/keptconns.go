package fetch

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The connections that the kafka, amqp, nats, redis, mongodb, ldap, opcua and
// gnmi types keep between scrapes, with request.keep_connection. Without the
// key, which is the default, a scrape makes a connection and ends it, and
// nothing here is kept.
//
// One scrape has a connection at a time: a scrape takes one that no other
// uses, or makes one, and gives it back once it has read all it asks for. So
// a type's protocol code reads and writes a kept connection as it does one of
// its own, and scrapes of one target at the same time do not wait for each
// other. A connection is kept only after a scrape that did not fail on it,
// because what a failed one left unread would be the next one's answer.
//
// While no scrape has a connection, a goroutine reads from it (rest). It
// answers what the server says unasked, sends what keeps the session alive,
// and ends the connection once the server has closed it, once it was idle for
// request.idle_timeout or once its login has run out. So a scrape seldom
// finds a connection that is gone. When it does, it makes another at once
// (KeptConns.Use).

// DefaultKeptIdle is request.idle_timeout of a kept connection when it is
// left out.
const DefaultKeptIdle = 5 * time.Minute

const (
	// defaultKeptIdlePerTarget is request.connections.max_idle_per_target
	// when it is left out.
	defaultKeptIdlePerTarget = 8
	// keptAnswerWait bounds a keepalive's round trip, or the reading of what
	// the server says unasked, on a connection no scrape uses.
	keptAnswerWait = 5 * time.Second
	// keptTakeWait is how long a scrape waits for a keepalive in progress on
	// the connection it takes. After it the scrape makes another.
	keptTakeWait = time.Second
)

// CheckKeepConnection refuses an idle_timeout or connections that have no
// connection to apply to, or are negative.
func CheckKeepConnection(c *model.Collector) error {
	r := &c.Request
	switch {
	case r.IdleTimeout != nil && !r.KeepConnection:
		return errors.New("sets request.idle_timeout without request.keep_connection; a scrape's own connection is closed when the scrape ends")
	case r.IdleTimeout != nil && *r.IdleTimeout < 0:
		return errors.New("request.idle_timeout is negative")
	case r.Connections != nil && !r.KeepConnection:
		return errors.New("sets request.connections without request.keep_connection; a scrape's own connection is closed when the scrape ends")
	}
	if err := checkKeptLimits(r.Connections); err != nil {
		return err
	}
	return nil
}

// checkKeptLimits checks request.connections of a type with kept
// connections: it takes two of the block's keys, neither below 0.
func checkKeptLimits(conns *model.Connections) error {
	if conns == nil {
		return nil
	}
	for _, own := range []struct {
		key string
		set bool
	}{{"max_targets", conns.MaxTargets != nil}, {"idle_timeout", conns.IdleTimeout != nil}, {"max_lifetime", conns.MaxLifetime != nil}, {"keepalive", conns.Keepalive != nil}} {
		if own.set {
			return fmt.Errorf("sets request.connections.%s, which only the sql type takes; this one takes max_per_target and max_idle_per_target, and request.idle_timeout beside them", own.key)
		}
	}
	for _, count := range []struct {
		key   string
		value *int
	}{{"max_per_target", conns.MaxPerTarget}, {"max_idle_per_target", conns.MaxIdlePerTarget}} {
		if count.value != nil && *count.value < 0 {
			return fmt.Errorf("request.connections.%s must not be negative", count.key)
		}
	}
	return nil
}

// checkTargetKeptLimits checks a static target's request.connections.
func checkTargetKeptLimits(c *model.Collector, t *model.StaticTarget) error {
	if t.Request.Connections != nil && !c.Request.KeepConnection {
		return fmt.Errorf("sets request.connections, and its collector %q has no request.keep_connection", c.Name)
	}
	return checkKeptLimits(t.Request.Connections)
}

// withTargetConnections is c with a static target's request.connections
// over its own, key by key.
func withTargetConnections(c *model.Collector, own *model.Connections) *model.Collector {
	if own == nil || !c.Request.KeepConnection {
		return c
	}
	var merged model.Connections
	if c.Request.Connections != nil {
		merged = *c.Request.Connections
	}
	if own.MaxPerTarget != nil {
		merged.MaxPerTarget = own.MaxPerTarget
	}
	if own.MaxIdlePerTarget != nil {
		merged.MaxIdlePerTarget = own.MaxIdlePerTarget
	}
	x := *c
	x.Request.Connections = &merged
	return &x
}

// keptLimits bound the connections to one target: those open, 0 for no
// bound, and those of them idle.
type keptLimits struct{ open, idle int }

func keptLimitsOf(c *model.Collector) keptLimits {
	limits := keptLimits{idle: defaultKeptIdlePerTarget}
	if conns := c.Request.Connections; conns != nil {
		if conns.MaxPerTarget != nil {
			limits.open = *conns.MaxPerTarget
		}
		if conns.MaxIdlePerTarget != nil {
			limits.idle = *conns.MaxIdlePerTarget
		}
	}
	return limits
}

// KeptIdle is how long c's connection is kept without a scrape, 0 for as
// long as the collector is configured.
func KeptIdle(c *model.Collector) time.Duration {
	if c.Request.IdleTimeout != nil {
		return time.Duration(*c.Request.IdleTimeout)
	}
	return DefaultKeptIdle
}

// Kept is what a type says of a connection it made, for it to be kept and
// ended (KeptConns). Net is set, or Watch and End are.
type Kept struct {
	Net *NetConn
	// Unasked reads what the server sent while no scrape uses the
	// connection, of which at least a byte has come. An error ends the
	// connection. Unset, whatever the server sends unasked ends it.
	Unasked func() error
	// Beat is called every Every while no scrape uses the connection, to
	// keep the session alive. An error ends the connection.
	Beat  func() error
	Every time.Duration
	// Expires is when the server ends the session however it is used, as a
	// Kafka broker does once a token has expired: the connection is given to
	// no scrape after it. Zero for never.
	Expires time.Time
	// Goodbye takes leave of the server before the connection is closed,
	// within ctx's deadline. It is not called on a connection that failed.
	Goodbye func(ctx context.Context)

	// Watch is for a connection that something else reads, as gRPC does: it
	// returns nil when ctx ends, and an error once the connection is gone.
	Watch func(ctx context.Context) error
	// End closes the connection of a Kept without Net, or what a type holds
	// beside it.
	End func()
}

// end closes the connection, after its goodbye, within ctx, if there is to
// be one.
func (k *Kept) end(ctx context.Context, goodbye bool) {
	if goodbye && k.Goodbye != nil {
		if k.Net != nil {
			k.Net.Parting(ctx)
		}
		k.Goodbye(ctx)
	}
	if k.End != nil {
		k.End()
	}
	if k.Net != nil {
		k.Net.End()
	}
}

// keptDefinition is all of a collector that says how its connections are
// made and kept. One made under another definition is not used.
type keptDefinition struct {
	username, passwordFile, tokenFile string
	tls                               model.TLSConfig
	policy                            *TargetPolicy
	idle                              time.Duration
	limits                            keptLimits
	own                               any
}

// KeptKey says which kept connections a scrape can use: its collector's own,
// to the address, made as the collector says now.
type KeptKey struct {
	collector  string
	address    NetAddress
	definition keptDefinition
	keep       bool
}

// keptTargetKey is a target of a collector, whose limits count across the
// accounts it is scraped with. One with limits of its own is apart.
type keptTargetKey struct {
	collector string
	address   NetAddress
	limits    keptLimits
}

func (k KeptKey) target() keptTargetKey {
	return keptTargetKey{collector: k.collector, address: k.address, limits: k.definition.limits}
}

// keptTarget is what a collector has open to a target: the connections made
// or being made and not yet closed, and how many of them are idle.
type keptTarget struct {
	key        keptTargetKey
	open, idle int
	// freed is closed once a connection of the target becomes idle or is
	// closed, for the scrapes that wait; nil while none does.
	freed chan struct{}
}

func (t *keptTarget) free() {
	if t.freed != nil {
		close(t.freed)
		t.freed = nil
	}
}

// keptCollector is a collector that keeps connections.
type keptCollector struct {
	// definitions are those in force: the collector's and those of its static
	// targets that have an account of their own. nil is any, before a
	// configuration was followed.
	definitions map[keptDefinition]bool
	open        int
	made        uint64
	// waited are the scrapes that waited at max_per_target, and failed those
	// of them that got no connection.
	waited, failed uint64
}

// KeptConns are the connections a type keeps, T being its connection.
type KeptConns[T any] struct {
	requestType string
	// own is what of the type's own keys a connection is made with, a
	// comparable value; account is c as a static target's own keys make it.
	own     func(c *model.Collector) any
	account func(c *model.Collector, overrides RequestOverrides) *model.Collector

	mu         sync.Mutex
	followed   bool
	collectors map[string]*keptCollector
	targets    map[keptTargetKey]*keptTarget
	// idle are the connections no scrape uses, the last used last; oldest
	// has the same ones, those idle for the longest first.
	idle   map[KeptKey][]*Held[T]
	oldest *list.List
}

// NewKeptConns makes the kept connections of a request type. own gives what
// of the type's own keys its connection depends on, as a comparable value,
// and may be nil.
func NewKeptConns[T any](requestType string, own func(c *model.Collector) any) *KeptConns[T] {
	return &KeptConns[T]{requestType: requestType, own: own, account: WithTargetAccount,
		collectors: map[string]*keptCollector{}, targets: map[keptTargetKey]*keptTarget{}, idle: map[KeptKey][]*Held[T]{}, oldest: list.New()}
}

// WithAccount sets how a static target's own keys apply to the collector,
// for a type that has more of them than WithTargetAccount knows.
func (p *KeptConns[T]) WithAccount(account func(*model.Collector, RequestOverrides) *model.Collector) *KeptConns[T] {
	p.account = account
	return p
}

// Register gives rt what the exporter follows and counts of the connections.
func (p *KeptConns[T]) Register(rt *RequestType) *RequestType {
	rt.Follow, rt.CloseConnections, rt.Connections, rt.ConnectionLimit = p.follow, p.closeAll, p.counts, p.limitCounts
	check := rt.CheckTargetRequest
	rt.CheckTargetRequest = func(c *model.Collector, t *model.StaticTarget) error {
		if check != nil {
			if err := check(c, t); err != nil {
				return err
			}
		}
		return checkTargetKeptLimits(c, t)
	}
	return rt
}

// Held is a connection a scrape has, or an idle one.
type Held[T any] struct {
	Conn T
	// Reused says an earlier scrape used the connection.
	Reused bool

	pool  *KeptConns[T]
	key   KeptKey
	login string
	kept  *Kept
	// owner is the collector the connection is counted for, nil for one that
	// is not kept.
	owner *keptCollector
	// target is what the connection counts against, nil for one that does
	// not. bounded says boundUnacked has been called on it.
	target  *keptTarget
	bounded bool

	// The connection while idle: its place in the pool's oldest and among
	// the idle connections of every pool (idlebudget.go), and the goroutine
	// that has it, which ends with done. gone is why it did when
	// the connection cannot be used, set before done is closed.
	place  *list.Element
	budget *IdlePlace
	done   chan struct{}
	gone   error
	cancel context.CancelFunc

	// mu orders a scrape taking the connection with the deadlines rest sets:
	// taken says one does, and busy that rest is in the middle of an
	// exchange, which is not cut short.
	mu          sync.Mutex
	taken, busy bool
}

// Key is the key of the connections of a scrape of c to address.
func (p *KeptConns[T]) Key(c *model.Collector, address NetAddress) KeptKey {
	if !c.Request.KeepConnection {
		return KeptKey{}
	}
	return KeptKey{collector: c.Name, address: address, definition: p.definition(c), keep: true}
}

func (p *KeptConns[T]) definition(c *model.Collector) keptDefinition {
	r := &c.Request
	d := keptDefinition{username: r.Username, passwordFile: r.PasswordFile, tokenFile: r.BearerTokenFile, tls: r.TLS, policy: PolicyOf(c), idle: KeptIdle(c), limits: keptLimitsOf(c)}
	if p.own != nil {
		d.own = p.own(c)
	}
	return d
}

// KeptLogin says what a connection was logged in with: the secrets, as they
// were read, and which files the tls block names were there. A kept
// connection made with another login is ended, so a changed password or
// certificate is used from the next scrape on. It is "" without
// request.keep_connection, when nothing compares it.
func KeptLogin(c *model.Collector, secrets ...string) string {
	if !c.Request.KeepConnection {
		return ""
	}
	return LoginIdentity(c, secrets...)
}

// LoginIdentity says what c logs in with now, as KeptLogin does, whether or
// not its connections are kept.
func LoginIdentity(c *model.Collector, secrets ...string) string {
	var out []byte
	for _, secret := range secrets {
		out = fmt.Appendf(out, "%d:%s", len(secret), secret)
	}
	for _, path := range []string{c.Request.TLS.CAFile, c.Request.TLS.CertFile, c.Request.TLS.KeyFile} {
		if path == "" {
			continue
		}
		st, err := os.Stat(path)
		if err != nil {
			out = append(out, "|-"...)
			continue
		}
		dev, ino, _ := FileIdentity(st)
		out = fmt.Appendf(out, "|%d,%d,%d,%d", st.ModTime().UnixNano(), st.Size(), dev, ino)
	}
	return string(out)
}

// Use runs use on a connection of key: a kept one of the same login, or one
// that open makes. When use fails on a kept one, the connection may have
// been closed as the scrape began, so use runs once more on a new one, unless
// the scrape's time is over or the answer was refused for its size. use must
// set the connection to its scrape's ctx and limits, and start over whatever
// it reads into.
func (p *KeptConns[T]) Use(ctx context.Context, key KeptKey, login string, open func(context.Context) (T, *Kept, error), use func(conn T, reused bool) error) error {
	return p.useAgain(ctx, key, login, open, use, func(error) {})
}

// UseTraced is Use for a type whose scrape is one request of its trace,
// which record records: again when the scrape starts over on a new
// connection. use says how the request ended.
func (p *KeptConns[T]) UseTraced(ctx context.Context, key KeptKey, login string, record func() TracedAt, open func(context.Context) (T, *Kept, error), use func(conn T, reused bool) (outcome string, err error)) error {
	at, outcome := record(), ""
	err := p.useAgain(ctx, key, login, open, func(conn T, reused bool) (err error) {
		outcome, err = use(conn, reused)
		return err
	}, func(err error) {
		at.Outcome("error on a kept connection, so asked again on a new one: "+err.Error(), true)
		at = record()
	})
	if err != nil {
		at.Outcome("error: "+err.Error(), true)
		return err
	}
	at.Outcome(outcome, false)
	return nil
}

// useAgain is Use, telling again of the failure on a kept connection before
// it makes a new one.
func (p *KeptConns[T]) useAgain(ctx context.Context, key KeptKey, login string, open func(context.Context) (T, *Kept, error), use func(conn T, reused bool) error, again func(error)) error {
	held, err := p.Get(ctx, key, login, open)
	if err != nil {
		return err
	}
	sound, err := held.use(ctx, use)
	if sound || !held.Reused || !KeptRetryable(ctx, err) {
		return err
	}
	again(err)
	if held, err = p.Fresh(ctx, key, login, open); err != nil {
		return err
	}
	_, err = held.use(ctx, use)
	return err
}

// refusal is a failure the server answered with (Refused).
type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

// Refused marks err, a failure of use, as the server's whole answer: the
// connection is as good as after an answer without one, so it is kept, and a
// new one would be answered the same.
func Refused(err error) error { return refusal{err} }

// ErrLeftUnread is what use returns when the scrape has its answer and the
// server still owes the connection others, which the scrape did not wait
// for: the scrape succeeds, and the connection is ended, as what comes on it
// would be taken for the answers of the next one.
var ErrLeftUnread = errors.New("answers are still to come on the connection")

// KeptRetryable reports whether a scrape that failed with err on a kept
// connection is worth another try on a new one.
func KeptRetryable(ctx context.Context, err error) bool {
	return ctx.Err() == nil && !RanOut(ctx, err) && !errors.Is(err, model.ErrLimitExceeded)
}

// errKeptPanicked ends the connection of a scrape that panicked.
var errKeptPanicked = errors.New("the scrape panicked")

// use runs use on the connection, and gives the connection back. sound says
// a failure was the server's answer (Refused), or that there was none.
func (h *Held[T]) use(ctx context.Context, use func(T, bool) error) (sound bool, err error) {
	broken := errKeptPanicked
	defer func() { h.Put(ctx, broken) }()
	err = use(h.Conn, h.Reused)
	var refused refusal
	if errors.As(err, &refused) {
		broken = nil
		return true, refused.error
	}
	broken = err
	if errors.Is(err, ErrLeftUnread) {
		return true, nil
	}
	return err == nil, err
}

type ownConnectionKey struct{}

// WithOwnConnection has the scrape of ctx make a connection of its own and
// end it, and leave alone the one that request.keep_connection keeps, as a
// debug run does unless it is asked to use that one.
func WithOwnConnection(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownConnectionKey{}, true)
}

// OwnConnection says whether ctx is of WithOwnConnection.
func OwnConnection(ctx context.Context) bool {
	own, _ := ctx.Value(ownConnectionKey{}).(bool)
	return own
}

// KeptReport is what a scrape did of kept connections, for a debug run to
// say: how many it used that an earlier scrape had made, and how many it
// made to keep.
type KeptReport struct {
	mu           sync.Mutex
	reused, made int
}

type keptReportKey struct{}

// WithKeptReport has the scrape of ctx report its kept connections.
func WithKeptReport(ctx context.Context) (context.Context, *KeptReport) {
	report := &KeptReport{}
	return context.WithValue(ctx, keptReportKey{}, report), report
}

// Counts are the connections used so far that an earlier scrape had made,
// and those made to be kept.
func (r *KeptReport) Counts() (reused, made int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reused, r.made
}

// ReportKept says to the report of ctx, if it has one, that a scrape uses a
// kept connection, reused from an earlier one or made now.
func ReportKept(ctx context.Context, reused bool) {
	report, _ := ctx.Value(keptReportKey{}).(*KeptReport)
	if report == nil {
		return
	}
	report.mu.Lock()
	defer report.mu.Unlock()
	if reused {
		report.reused++
	} else {
		report.made++
	}
}

// Get gives a scrape a connection of key, a kept one of the same login or a
// new one. The scrape gives it back with Put.
func (p *KeptConns[T]) Get(ctx context.Context, key KeptKey, login string, open func(context.Context) (T, *Kept, error)) (*Held[T], error) {
	return p.Take(ctx, key, login, KeptTake{}, open)
}

// Fresh is Get of a new connection.
func (p *KeptConns[T]) Fresh(ctx context.Context, key KeptKey, login string, open func(context.Context) (T, *Kept, error)) (*Held[T], error) {
	return p.Take(ctx, key, login, KeptTake{Fresh: true}, open)
}

// KeptTake says how a scrape takes a connection (KeptConns.Take).
type KeptTake struct {
	// Fresh asks for a new connection.
	Fresh bool
	// Waits is called before the scrape waits at max_per_target, and what
	// it returns once it no longer does. A scrape that has connections to
	// other targets gives them back there: two that each held what the
	// other waits for would wait for ever.
	Waits func() (done func())
}

// Take is Get, as how says. With max_per_target connections open to the
// target, all in use, it waits within ctx for one.
func (p *KeptConns[T]) Take(ctx context.Context, key KeptKey, login string, how KeptTake, open func(context.Context) (T, *Kept, error)) (*Held[T], error) {
	var target *keptTarget
	if key.keep {
		waiting := false
		for {
			if !how.Fresh {
				if held := p.take(ctx, key, login); held != nil {
					ReportKept(ctx, true)
					return held, nil
				}
			}
			room := p.room(key, how.Fresh, !waiting)
			if room.again {
				continue
			}
			if room.freed == nil {
				target = room.target
				break
			}
			waiting = waiting || room.counted
			if err := p.await(ctx, key, room.freed, how.Waits); err != nil {
				return nil, err
			}
		}
	}
	opened := false
	defer func() {
		if !opened {
			p.release(target)
		}
	}()
	conn, kept, err := open(ctx)
	if err != nil {
		return nil, err
	}
	opened = true
	held := &Held[T]{Conn: conn, pool: p, key: key, login: login, kept: kept, target: target}
	if target != nil {
		p.mu.Lock()
		if owner := p.ownerLocked(key); owner != nil {
			held.owner = owner
			owner.open++
			owner.made++
		}
		p.mu.Unlock()
	}
	if held.owner != nil {
		ReportKept(ctx, false)
	}
	return held, nil
}

// keptRoom is what a scrape that needs a new connection finds: target, which
// counts the connection it may make now, nil for one that counts against
// none; again, a connection having become idle; or freed, which is closed
// when it is worth another look. counted says the scrape is one that waits
// at the limit, every connection being in use.
type keptRoom struct {
	target         *keptTarget
	again, counted bool
	freed          chan struct{}
}

// room finds room for a new connection of key within max_per_target,
// closing an idle one the scrape cannot use to make it. count has the
// collector's waits count the scrape if it must wait.
func (p *KeptConns[T]) room(key KeptKey, fresh, count bool) keptRoom {
	p.mu.Lock()
	defer p.mu.Unlock()
	owner := p.ownerLocked(key)
	if owner == nil {
		return keptRoom{}
	}
	at := key.target()
	t := p.targets[at]
	if t == nil {
		t = &keptTarget{key: at}
		p.targets[at] = t
	}
	if at.limits.open == 0 || t.open < at.limits.open {
		t.open++
		return keptRoom{target: t}
	}
	if !fresh && len(p.idle[key]) > 0 {
		return keptRoom{again: true}
	}
	if t.freed == nil {
		t.freed = make(chan struct{})
	}
	out := keptRoom{freed: t.freed}
	if h := p.oldestIdleLocked(t); h != nil {
		p.removeLocked(h)
		go p.dismiss(h)
	} else if count {
		owner.waited++
		out.counted = true
	}
	return out
}

// await waits for freed, within ctx.
func (p *KeptConns[T]) await(ctx context.Context, key KeptKey, freed chan struct{}, waits func() func()) error {
	if waits != nil {
		defer waits()()
	}
	select {
	case <-freed:
		return nil
	case <-ctx.Done():
	}
	p.mu.Lock()
	if owner := p.ownerLocked(key); owner != nil {
		owner.failed++
	}
	p.mu.Unlock()
	return fmt.Errorf("collector %q has request.connections.max_per_target, %d, connections to %s, and none was free before the scrape's deadline: %w; raise max_per_target, or the scrape's timeout", key.collector, key.definition.limits.open, key.address.HostPort, ctx.Err())
}

// release counts one connection fewer to t, once it is closed or was not
// made after all.
func (p *KeptConns[T]) release(t *keptTarget) {
	if t == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	t.open--
	t.free()
	if t.open == 0 {
		delete(p.targets, t.key)
	}
}

// oldestIdleLocked is the connection to t that has been idle for longest,
// nil when none is.
func (p *KeptConns[T]) oldestIdleLocked(t *keptTarget) *Held[T] {
	if t.idle == 0 {
		return nil
	}
	for at := p.oldest.Front(); at != nil; at = at.Next() {
		if h := at.Value.(*Held[T]); h.target == t { //nolint:errcheck,forcetypeassert // the list holds nothing else
			return h
		}
	}
	return nil
}

// ownerLocked is the collector that keeps connections of key, nil when the
// configuration in force has none: a debug run's edited collector, or one a
// reload changed or removed.
func (p *KeptConns[T]) ownerLocked(key KeptKey) *keptCollector {
	owner := p.collectors[key.collector]
	if owner == nil && !p.followed {
		owner = &keptCollector{}
		p.collectors[key.collector] = owner
	}
	if owner == nil || owner.definitions != nil && !owner.definitions[key.definition] {
		return nil
	}
	return owner
}

// take gives the last used idle connection of key that is still good, nil
// when there is none.
func (p *KeptConns[T]) take(ctx context.Context, key KeptKey, login string) *Held[T] {
	for {
		p.mu.Lock()
		stack := p.idle[key]
		if len(stack) == 0 {
			p.mu.Unlock()
			return nil
		}
		h := stack[len(stack)-1]
		p.removeLocked(h)
		p.mu.Unlock()
		if !h.wake(ctx) {
			p.drop(h, false)
			continue
		}
		if h.login != login || h.expired(time.Now()) {
			p.drop(h, true)
			continue
		}
		if h.kept.Net != nil {
			h.kept.Net.Stop = BindDeadline(ctx, h.kept.Net)
		}
		h.Reused = true
		return h
	}
}

// Put gives the connection back. err is the scrape's failure on it: a
// connection that had none is kept, with request.keep_connection, and any
// other is ended.
func (h *Held[T]) Put(ctx context.Context, err error) {
	if h.owner == nil {
		defer h.pool.release(h.target)
		h.kept.end(ctx, err == nil)
		return
	}
	// A scrape whose time ran out as it ended may leave its past deadline on
	// the connection at any moment.
	if err != nil || h.kept.Net != nil && !h.kept.Net.Stop() {
		h.pool.drop(h, false)
		return
	}
	now := time.Now()
	if h.expired(now) {
		h.pool.drop(h, true)
		return
	}
	h.pool.keep(h, now)
}

func (h *Held[T]) expired(now time.Time) bool {
	return !h.kept.Expires.IsZero() && !now.Before(h.kept.Expires)
}

// keep makes h idle, and ends what is then one too many.
func (p *KeptConns[T]) keep(h *Held[T], now time.Time) {
	if h.kept.Net != nil && !h.bounded {
		BoundUnacked(h.kept.Net.Conn)
		h.bounded = true
	}
	var over []*Held[T]
	p.mu.Lock()
	if p.ownerLocked(h.key) != h.owner || h.target.key.limits.idle == 0 {
		p.mu.Unlock()
		p.drop(h, true)
		return
	}
	p.idle[h.key] = append(p.idle[h.key], h)
	h.place = p.oldest.PushBack(h)
	h.target.idle++
	if h.target.idle > h.target.key.limits.idle {
		oldest := p.oldestIdleLocked(h.target)
		over = append(over, oldest)
		p.removeLocked(oldest)
	}
	if h.place != nil {
		h.budget = KeepIdle(func(place *IdlePlace) { p.giveUpIdle(h, place) })
	}
	h.done, h.taken, h.busy = make(chan struct{}), false, false
	ctx := context.Background()
	if h.kept.Net == nil {
		ctx, h.cancel = context.WithCancel(ctx) //nolint:gosec // G118: called when the connection is taken or ended
	}
	go h.rest(ctx, now)
	h.target.free()
	p.mu.Unlock()
	for _, one := range over {
		go p.dismiss(one)
	}
}

// giveUpIdle ends h, idle since it took place, for another pool's connection.
func (p *KeptConns[T]) giveUpIdle(h *Held[T], place *IdlePlace) {
	p.mu.Lock()
	idle := h.budget == place
	if idle {
		p.removeLocked(h)
	}
	p.mu.Unlock()
	if idle {
		p.dismiss(h)
	}
}

// removeLocked takes h from the idle connections.
func (p *KeptConns[T]) removeLocked(h *Held[T]) {
	stack := p.idle[h.key]
	if i := slices.Index(stack, h); i >= 0 {
		stack = slices.Delete(stack, i, i+1)
	}
	if len(stack) == 0 {
		delete(p.idle, h.key)
	} else {
		p.idle[h.key] = stack
	}
	p.oldest.Remove(h.place)
	h.place = nil
	h.budget.Leave()
	h.budget = nil
	h.target.idle--
}

// drop ends a connection that is not idle any more, in the background when
// it takes leave, so that no scrape waits for it.
func (p *KeptConns[T]) drop(h *Held[T], goodbye bool) {
	if goodbye && h.kept.Goodbye != nil {
		go p.leave(h, true)
		return
	}
	p.leave(h, false)
}

// leave ends the connection, after its goodbye if there is to be one and not
// too many are in progress (mayTakeLeave).
func (p *KeptConns[T]) leave(h *Held[T], goodbye bool) {
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = RecoveredPanic(recovered)
		}
	}()
	p.mu.Lock()
	h.owner.open--
	p.mu.Unlock()
	// Only a connection that is closed makes room for another.
	defer p.release(h.target)
	if goodbye = goodbye && h.kept.Goodbye != nil && mayTakeLeave(); goodbye {
		defer tookLeave()
	}
	ctx, cancel := context.WithTimeout(context.Background(), netPartingWait)
	defer cancel()
	h.kept.end(ctx, goodbye)
}

// dismiss ends a connection just taken from the idle ones.
func (p *KeptConns[T]) dismiss(h *Held[T]) {
	ctx, cancel := context.WithTimeout(context.Background(), keptTakeWait)
	defer cancel()
	p.leave(h, h.wake(ctx))
}

// wake takes the connection from the goroutine that has it while idle, and
// reports whether it can be used.
func (h *Held[T]) wake(ctx context.Context) bool {
	h.mu.Lock()
	h.taken = true
	if h.cancel != nil {
		h.cancel()
	} else if !h.busy {
		_ = h.kept.Net.SetReadDeadline(time.Unix(1, 0))
	}
	h.mu.Unlock()
	// The goroutine ends at once unless it is in an exchange.
	select {
	case <-h.done:
		return h.gone == nil
	default:
	}
	wait := time.NewTimer(keptTakeWait)
	defer wait.Stop()
	select {
	case <-h.done:
		return h.gone == nil
	case <-wait.C:
	case <-ctx.Done():
	}
	return false
}

// errKeptUnasked ends a connection the server sent something on that no
// scrape asked for.
var errKeptUnasked = errors.New("the server sent what was not asked for")

// rest has the connection while no scrape uses it, since when.
func (h *Held[T]) rest(ctx context.Context, since time.Time) {
	defer func() {
		if recovered := recover(); recovered != nil {
			h.gone = RecoveredPanic(recovered)
		}
		// A scrape that takes the connection now finds it gone; else it is
		// ended here.
		h.pool.mu.Lock()
		idle := h.place != nil
		if idle {
			h.pool.removeLocked(h)
		}
		h.pool.mu.Unlock()
		close(h.done)
		if idle {
			h.pool.drop(h, h.gone == nil)
		}
	}()
	// ends is when nothing used it for idle_timeout, or its session expires.
	ends := h.kept.Expires
	if idle := h.key.definition.idle; idle > 0 {
		if at := since.Add(idle); ends.IsZero() || at.Before(ends) {
			ends = at
		}
	}
	if h.kept.Net == nil {
		if !ends.IsZero() {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, ends)
			defer cancel()
		}
		h.gone = h.kept.Watch(ctx)
		return
	}
	var beat time.Time
	if h.kept.Beat != nil && h.kept.Every > 0 {
		beat = since.Add(h.kept.Every)
	}
	for {
		until := ends
		if !beat.IsZero() && (until.IsZero() || beat.Before(until)) {
			until = beat
		}
		if !h.await(until) {
			return
		}
		_, err := h.kept.Net.Reader.Peek(1)
		taken := h.occupy()
		switch {
		case err == nil && h.kept.Unasked == nil:
			h.gone = errKeptUnasked
			return
		case err == nil:
			// Read before a scrape has the connection, taken or not: it would
			// be read as the scrape's answer.
			if h.gone = h.kept.Unasked(); h.gone != nil {
				return
			}
			continue
		case !errors.Is(err, os.ErrDeadlineExceeded):
			h.gone = err
			return
		case taken:
			return
		}
		now := time.Now()
		if !ends.IsZero() && !now.Before(ends) {
			return
		}
		if !beat.IsZero() && !now.Before(beat) {
			if h.gone = h.kept.Beat(); h.gone != nil {
				return
			}
			beat = now.Add(h.kept.Every)
		}
	}
}

// await holds the connection's reads to until, zero for no end. It is false
// once a scrape takes the connection.
func (h *Held[T]) await(until time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.taken {
		return false
	}
	h.busy = false
	_ = h.kept.Net.SetDeadline(until)
	return true
}

// occupy begins an exchange a scrape that takes the connection waits for,
// and reports whether one does already.
func (h *Held[T]) occupy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.busy = true
	_ = h.kept.Net.SetDeadline(time.Now().Add(keptAnswerWait))
	return h.taken
}

// follow ends the connections that no collector and no static target in
// force uses any more (RequestType.Follow).
func (p *KeptConns[T]) follow(collectors []model.Collector, targets []model.StaticTarget) {
	keeps := map[string]map[keptDefinition]bool{}
	byName := map[string]*model.Collector{}
	for i := range collectors {
		if c := &collectors[i]; c.Request.Type == p.requestType && c.Request.KeepConnection {
			keeps[c.Name] = map[keptDefinition]bool{p.definition(c): true}
			byName[c.Name] = c
		}
	}
	for i := range targets {
		if c := byName[targets[i].Collector]; c != nil {
			keeps[c.Name][p.definition(withTargetConnections(p.account(c, TargetOverrides(&targets[i])), targets[i].Request.Connections))] = true
		}
	}
	p.mu.Lock()
	p.followed = true
	for name := range p.collectors {
		if keeps[name] == nil {
			delete(p.collectors, name)
		}
	}
	for name, definitions := range keeps {
		if p.collectors[name] == nil {
			p.collectors[name] = &keptCollector{}
		}
		p.collectors[name].definitions = definitions
	}
	// A scrape that waits looks again: the limit may no longer be its.
	for _, t := range p.targets {
		t.free()
	}
	gone := p.removeWhereLocked(func(h *Held[T]) bool { return p.ownerLocked(h.key) != h.owner })
	p.mu.Unlock()
	for _, h := range gone {
		go p.dismiss(h)
	}
}

// removeWhereLocked takes the idle connections that where picks.
func (p *KeptConns[T]) removeWhereLocked(where func(*Held[T]) bool) []*Held[T] {
	var out []*Held[T]
	for at := p.oldest.Front(); at != nil; {
		h := at.Value.(*Held[T]) //nolint:errcheck,forcetypeassert // the list holds nothing else
		at = at.Next()
		if where(h) {
			p.removeLocked(h)
			out = append(out, h)
		}
	}
	return out
}

// closeAll ends every connection, at shutdown (RequestType.CloseConnections).
// The goodbyes are sent at once, and waited for only as long as one may take.
func (p *KeptConns[T]) closeAll() {
	p.mu.Lock()
	p.followed = false
	clear(p.collectors)
	gone := p.removeWhereLocked(func(*Held[T]) bool { return true })
	p.mu.Unlock()
	if len(gone) == 0 {
		return
	}
	left := make(chan struct{})
	go func() {
		var leaving sync.WaitGroup
		for _, h := range gone {
			leaving.Go(func() { p.dismiss(h) })
		}
		leaving.Wait()
		close(left)
	}()
	wait := time.NewTimer(netPartingWait + keptTakeWait)
	defer wait.Stop()
	select {
	case <-left:
	case <-wait.C:
	}
}

// counts reports the connections kept for a collector now, those a scrape
// uses among them, and how many were made to keep (RequestType.Connections).
func (p *KeptConns[T]) counts(collector string) (open int, made uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if owner := p.collectors[collector]; owner != nil {
		return owner.open, owner.made
	}
	return 0, 0
}

// limitCounts reports how many of a collector's scrapes waited at
// max_per_target, and how many failed there (RequestType.ConnectionLimit).
func (p *KeptConns[T]) limitCounts(collector string) (waited, failed uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if owner := p.collectors[collector]; owner != nil {
		return owner.waited, owner.failed
	}
	return 0, 0
}
