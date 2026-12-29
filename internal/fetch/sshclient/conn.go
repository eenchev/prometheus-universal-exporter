package sshclient

import (
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshfile reads and sshexec commands reuse their connections, as grpc calls
// do (internal/fetch/grpc/grpcconn.go). There is one SSH connection per host and port, account,
// credential files, known_hosts file, keepalive settings and target policy.
// It is kept across scrapes and shared by concurrent scrapes that reach it.
// An sshfile connection has one SFTP session on it. Each type keeps its
// connections in its own cache (sshConns, sshExecConns), so a reload's
// following of one type's collectors leaves the other's alone. This file is
// the shared code, built with either type, and it imports no SFTP. A
// connection is made at the first scrape that needs it, and made again:
//
//   - when one of its files changes on disk: a rotated key or password, or a
//     replaced known_hosts line, gets a new connection at the next scrape;
//   - when it has ended: a scrape that finds it broken, or loses it during
//     its read, connects again once, within its own deadline.
//
// A connection can die silently: a host that lost power, or a firewall or
// NAT that dropped its entry, sends neither FIN nor RST. So every
// keepalive_interval the connection sends a keepalive@openssh.com request.
// Any SSH server answers it, if only to say it does not know it. When
// keepalive_count_max requests in a row go unanswered within an interval,
// the connection is closed, and the next scrape makes a new one. A
// connection unused for idle_timeout is closed too. With idle_timeout 0 it
// is kept as long as a collector uses it.
//
// Each connection records the collectors whose scrapes used it. When the
// per-collector state follows a configuration (follow), a collector that is
// gone, or whose connection settings changed, is removed from that set. A
// connection left with no collectors is closed as soon as no read holds it,
// since a read in progress is not cut off.
//
// A connection is made separately from the scrape that first asked for it.
// Scrapes that reach it while it is being made each wait within their own
// deadline. The making continues when the first scrape gives up, bounded by
// the larger of its deadline and sshConnectTimeout, so a connection that no
// one waits for any more is kept for the next scrape.
//
// A collector with max_open_connections keeps its connections to itself, so
// that its limit counts only them. When a scrape needs a new connection at
// the limit:
//
//   - it closes the collector's connection that no read has used for longest;
//   - if none is free, it gives up making one that no scrape waits for any
//     more, and that dial is cancelled;
//   - if every one is in use, it waits within its deadline for one to be free.
//
// A connection being made is also given up at the exporter's shutdown, and,
// once no scrape waits for it, when a reload leaves it to no collector or
// one of its files changed. A connection whose making was given up, or whose
// collector a reload removed, is not counted as made.
//
// A read cannot be cancelled: pkg/sftp takes no context. A scrape whose
// deadline arrives during its read returns at once, closes the files the
// read has open, and gives the read AbandonGrace to return. If it does
// not, the connection is dropped, which ends the read, and the scrapes on it
// then connect again. A command's session is closed at the deadline in the
// same way (internal/fetch/sshexec/sshexec.go).

// Settings are what a connection depends on besides the host: who it
// authenticates as and with what, how its host key is verified, how it is
// kept alive and closed, and the policy its address was checked against.
type Settings struct {
	Username, PrivateKeyFile, passphraseFile, PasswordFile, KnownHostsFile string
	KeepaliveInterval                                                      time.Duration
	KeepaliveCountMax                                                      int
	IdleTimeout                                                            time.Duration
	// Policy is the collector's allowed_targets and denied_targets, which
	// every connection is checked against when it is made. Policies are
	// interned, so collectors with the same lists share connections.
	Policy *fetch.TargetPolicy
	// owner is the collector whose connection it is, when the collector
	// sets max_open_connections: its connections are its own, so its limit
	// counts them alone. Empty, a connection is shared.
	owner string
}

// ConnKey is what a connection is kept by: address is what is dialed,
// host:port, and host the name known_hosts_file and the policy match.
type ConnKey struct {
	Address, Host string
	Settings
}

// Conn is one kept connection.
type Conn struct {
	Key ConnKey
	// stamp is the connection's files as they were on disk when it was made
	// (sshFilesStamp).
	stamp string
	// ready is closed once the connection is made or has failed; err is the
	// failure. client and attached are set before ready is closed.
	ready  chan struct{}
	err    error
	Client *ssh.Client
	// Attached is what the cache's attach started on the connection, an
	// sshfile connection's SFTP session; nil for an sshexec one.
	Attached io.Closer
	// Ended is closed when the connection has ended, however it ended.
	Ended chan struct{}
	// users are the collectors whose scrapes used the connection.
	users map[string]bool
	// maker is the collector whose scrape started making the connection,
	// which it is counted as made by; makerGone says a reload removed that
	// collector while the connection was made, so it is not counted.
	maker     string
	makerGone bool
	// Phases are the lookup, connection and SSH handshake phases of the
	// making, set before ready is closed. trace is the request trace of the
	// scrape that began the making; the phases belong to that scrape's first
	// request on the connection (TraceSSH). A scrape that came to wait later
	// did not wait through all of them.
	Phases []fetch.TracedPhase
	Trace  *fetch.RequestTrace
	// Calls is how many reads hold the connection now. retired means the
	// cache has forgotten it, so it is closed when the last read ends.
	// givenUp means its making was cancelled (giveUpLocked). closed means it
	// has been closed.
	Calls    int
	Retired  bool
	givenUp  bool
	closed   bool
	lastUsed time.Time
	idle     *time.Timer
	// cancel cancels the making of the connection, which then fails.
	cancel context.CancelFunc
	// waits tells a scrape that stops waiting for the connection whether its
	// making had no socket yet.
	waits fetch.SocketWaits
	// Stage is how far the making of the connection has got (sshStage*),
	// for the error of a scrape that stops waiting for it.
	Stage atomic.Int32
}

// The stages of making a connection.
const (
	sshStageConnect int32 = iota
	StageHandshake
	sshStageSession
)

// ConnCache is the kept connections of one request type, and how many
// each collector made.
type ConnCache struct {
	// requestType is the type whose collectors' connections the cache
	// keeps, which follow reads the configuration for.
	requestType string
	// attach starts what a connection of this type holds beside the SSH
	// connection, such as an sshfile connection's SFTP session. It runs
	// after the handshake, within the making's deadline; nil means nothing.
	// attachStage names that stage in the error of a scrape that stops
	// waiting for it, such as "starting the SFTP session".
	attach      func(ctx context.Context, key ConnKey, client *ssh.Client) (io.Closer, error)
	attachStage string
	Mu          sync.Mutex
	Entries     map[ConnKey]*Conn
	Connects    map[string]uint64
	// owned are, of each collector with max_open_connections, its
	// connections open or being made, those the cache has forgotten but a
	// read still holds among them.
	owned map[string]map[*Conn]bool
	// making are the connections being made, those the cache has forgotten
	// among them, which the shutdown gives up.
	making map[*Conn]bool
	// freed is closed, and replaced, whenever a connection is released by
	// its last read or closed, which wakes the scrapes waiting at their
	// collector's max_open_connections.
	freed chan struct{}
	// limitWaits and limitFailures count, of each collector with
	// max_open_connections, the scrapes that waited for room at the limit,
	// and those that failed there.
	limitWaits, limitFailures map[string]uint64
}

// NewConnCache is the cache of requestType's connections, with what
// attach starts on each (ConnCache.attach).
func NewConnCache(requestType string, attach func(context.Context, ConnKey, *ssh.Client) (io.Closer, error), attachStage string) *ConnCache {
	c := &ConnCache{requestType: requestType, attach: attach, attachStage: attachStage, Entries: map[ConnKey]*Conn{}, Connects: map[string]uint64{}, owned: map[string]map[*Conn]bool{}, making: map[*Conn]bool{}, freed: make(chan struct{}), limitWaits: map[string]uint64{}, limitFailures: map[string]uint64{}}
	fetch.SpareSockets(c.closeIdle)
	return c
}

// sshConnectTimeout is the minimum time given to making a connection: the
// TCP connection, the SSH handshake with authentication, and the start of
// what the type attaches, such as the SFTP session. The first scrape's
// deadline is used when it is later.
const sshConnectTimeout = 30 * time.Second

// AbandonGrace is how long a read whose scrape's deadline came is given to
// return before its connection is dropped. It is a variable for the tests.
var AbandonGrace = hook.New(2 * time.Second)

// Register gives a request type the hooks of the connections c keeps for its
// collectors: following a configuration, closing at shutdown, and counting.
func (c *ConnCache) Register(rt *fetch.RequestType) *fetch.RequestType {
	rt.Follow, rt.CloseConnections, rt.Connections, rt.ConnectionLimit = c.Follow, c.CloseAll, c.CollectorConnections, c.LimitCounts
	return rt
}

// ConnEvent is set by tests to be told what happens to connections, each
// event with the connection's address: "made", "keepalive" (a keepalive
// answered), "keepalive failed", "closed: " followed by why, "given up: "
// followed by why for a connection whose making is cancelled, and
// "waiting: max_open_connections" for a scrape that waits for room.
var ConnEvent = hook.New(func(string, string) {})

// BeforeRead is set by tests to run when a read of one file, or a command,
// is about to start on its connection.
var BeforeRead = hook.New(func() {})

// Event tells ConnEvent, when it is set, of event at address.
func Event(event, address string) {
	ConnEvent.Get()(event, address)
}

// Get returns the connection for key and holds it for the caller, who calls
// release when its read has ended. It makes a new connection when there is
// none, when the kept one has ended, or when one of its files changed since
// it was made. reused reports that the connection was made before this
// scrape asked for it. limit is the collector's max_open_connections, which
// applies to a key with an owner.
func (c *ConnCache) Get(ctx context.Context, key ConnKey, collector string, limit int) (entry *Conn, reused bool, err error) {
	stamp := sshFilesStamp(key.Settings)
	waited := false
	c.Mu.Lock()
	for {
		entry = c.Entries[key]
		if entry != nil && (entry.stamp != stamp || IsClosedChannel(entry.Ended)) {
			delete(c.Entries, key)
			c.retireLocked(entry, "replaced")
			entry = nil
		}
		if entry != nil {
			break
		}
		if key.owner == "" || limit <= 0 || c.makeRoomLocked(key.owner, limit) {
			entry = c.startLocked(ctx, key, stamp, collector)
			break
		}
		if !waited {
			waited = true
			c.limitWaits[key.owner]++
		}
		freed := c.freed
		c.Mu.Unlock()
		Event("waiting: max_open_connections", key.Address)
		select {
		case <-freed:
		case <-ctx.Done():
			c.Mu.Lock()
			c.limitFailures[key.owner]++
			taken := c.takenLocked(key.owner)
			c.Mu.Unlock()
			return nil, false, fmt.Errorf("collector %q has request.max_open_connections, %d, connections (%s), and none was free before the scrape's deadline: %w; raise request.max_open_connections, or the scrape's timeout", key.owner, limit, taken, ctx.Err())
		}
		c.Mu.Lock()
	}
	entry.Calls++
	entry.users[collector] = true
	entry.lastUsed = time.Now()
	if entry.idle != nil {
		entry.idle.Stop()
	}
	reused = IsClosedChannel(entry.ready)
	c.Mu.Unlock()
	if !reused {
		select {
		case <-entry.ready:
		case <-ctx.Done():
			c.Release(entry)
			return nil, false, c.unfinished(entry, ctx.Err())
		}
	}
	if entry.err != nil {
		c.Release(entry)
		return nil, false, entry.err
	}
	return entry, reused, nil
}

// startLocked starts making a connection for key, separately from ctx, the
// scrape that asks for it. Each waiting scrape waits within its own
// deadline. The making is bounded by the larger of ctx's deadline and
// sshConnectTimeout, regardless of which scrapes still wait.
func (c *ConnCache) startLocked(ctx context.Context, key ConnKey, stamp, collector string) *Conn {
	entry := &Conn{Key: key, stamp: stamp, ready: make(chan struct{}), Ended: make(chan struct{}), users: map[string]bool{}, maker: collector, lastUsed: time.Now()}
	entry.Trace, _ = ctx.Value(fetch.RequestTraceKey{}).(*fetch.RequestTrace)
	c.Entries[key] = entry
	c.making[entry] = true
	if key.owner != "" {
		if c.owned[key.owner] == nil {
			c.owned[key.owner] = map[*Conn]bool{}
		}
		c.owned[key.owner][entry] = true
	}
	deadline := time.Now().Add(sshConnectTimeout)
	if d, ok := ctx.Deadline(); ok && d.After(deadline) {
		deadline = d
	}
	dialCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	entry.cancel = cancel
	go func() {
		defer cancel()
		c.dial(entry.waits.In(dialCtx), entry, collector)
	}()
	return entry
}

// dial makes the connection of entry and hands it to the scrapes waiting for
// it. It counts the connection as collector's unless its making was given
// up. When no scrape is left waiting, the connection is kept for the next
// scrape like one a read released, or closed if the cache has forgotten it
// meanwhile. A connection made after its making was given up (at the
// exporter's shutdown, at a reload that left it to no collector, or once no
// scrape waited for it) counts for no collector, nor does one whose
// collector a reload removed. One the cache forgot while a scrape waited for
// it is counted, since that scrape reads on it.
func (c *ConnCache) dial(ctx context.Context, entry *Conn, collector string) {
	client, attached, phases, err := dialSSH(ctx, entry.Key, &entry.Stage, c.attach)
	c.Mu.Lock()
	entry.Phases = phases
	delete(c.making, entry)
	if err != nil {
		entry.err = err
		if c.Entries[entry.Key] == entry {
			delete(c.Entries, entry.Key)
		}
		entry.Retired, entry.closed = true, true
		c.disownLocked(entry)
		close(entry.ready)
		close(entry.Ended)
		c.Mu.Unlock()
		return
	}
	entry.Client, entry.Attached = client, attached
	if !entry.givenUp && !entry.makerGone {
		c.Connects[collector]++
	}
	close(entry.ready)
	c.Mu.Unlock()
	Event("made", entry.Key.Address)
	go c.watch(entry)
	if entry.Key.KeepaliveInterval > 0 {
		go c.keepalive(entry)
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if entry.Calls == 0 {
		c.unheldLocked(entry)
	}
}

// unfinished is the error of a scrape whose deadline came while it waited
// for the connection to be made, saying how far the making had got.
func (c *ConnCache) unfinished(entry *Conn, err error) error {
	err = entry.waits.Explain(err)
	switch entry.Stage.Load() {
	case StageHandshake:
		return fmt.Errorf("the SSH handshake with %s did not finish: %w", entry.Key.Address, err)
	case sshStageSession:
		return fmt.Errorf("%s on %s: %w", c.attachStage, entry.Key.Address, err)
	}
	return fmt.Errorf("connecting to %s: %w", entry.Key.Address, err)
}

// makeRoomLocked makes room for one more connection of owner under limit.
// It first closes the owner's connections that no read holds, oldest use
// first, and then gives up making those no scrape waits for, until fewer
// than limit are left. It reports whether that succeeded. A given-up
// connection is counted until its dial has ended, which wakes the scrapes
// waiting for room. Every connection held by a read, or waited for, stays.
func (c *ConnCache) makeRoomLocked(owner string, limit int) bool {
	for len(c.owned[owner]) >= limit {
		var oldest, unwaited *Conn
		ending := 0
		for entry := range c.owned[owner] {
			made := IsClosedChannel(entry.ready)
			switch {
			case !made && entry.givenUp:
				ending++
			case !made && entry.Calls == 0:
				if unwaited == nil || entry.lastUsed.Before(unwaited.lastUsed) {
					unwaited = entry
				}
			case entry.Calls == 0 && !entry.Retired && entry.Client != nil && (oldest == nil || entry.lastUsed.Before(oldest.lastUsed)):
				oldest = entry
			}
		}
		switch {
		case len(c.owned[owner])-ending < limit:
			return false
		case oldest != nil:
			if c.Entries[oldest.Key] == oldest {
				delete(c.Entries, oldest.Key)
			}
			oldest.Retired = true
			c.closeLocked(oldest, "max_open_connections")
		case unwaited != nil:
			c.giveUpLocked(unwaited, "max_open_connections")
		default:
			return false
		}
	}
	return true
}

// giveUpLocked cancels the making of a connection: the cache forgets it, and
// its dial fails, or closes it uncounted when it was made all the same.
func (c *ConnCache) giveUpLocked(entry *Conn, why string) {
	if c.Entries[entry.Key] == entry {
		delete(c.Entries, entry.Key)
	}
	entry.Retired, entry.givenUp = true, true
	entry.cancel()
	Event("given up: "+why, entry.Key.Address)
}

// takenLocked describes what holds owner's connections, for the error of a
// scrape that found none free at its max_open_connections: connections open
// and held by a read, connections being made (whether a scrape waits for
// them or not), and connections given up but not yet ended.
func (c *ConnCache) takenLocked(owner string) string {
	var held, free, waited, making, ending int
	for entry := range c.owned[owner] {
		switch {
		case !IsClosedChannel(entry.ready) && entry.givenUp:
			ending++
		case !IsClosedChannel(entry.ready) && entry.Calls > 0:
			waited++
		case !IsClosedChannel(entry.ready):
			making++
		case entry.Calls > 0:
			held++
		default:
			free++
		}
	}
	var parts []string
	for _, part := range []struct {
		n    int
		what string
	}{{held, "open and held by a read"}, {free, "open and just freed"}, {waited, "being made for a scrape waiting for it"}, {making, "being made"}, {ending, "being given up"}} {
		if part.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", part.n, part.what))
		}
	}
	return strings.Join(parts, ", ")
}

// disownLocked takes a connection that is closed, or was never made, off
// its owner's count, and wakes the scrapes waiting for room.
func (c *ConnCache) disownLocked(entry *Conn) {
	if owned := c.owned[entry.Key.owner]; owned[entry] {
		delete(owned, entry)
		if len(owned) == 0 {
			delete(c.owned, entry.Key.owner)
		}
	}
	c.wakeLocked()
}

// wakeLocked wakes the scrapes waiting for a connection to be free.
func (c *ConnCache) wakeLocked() {
	close(c.freed)
	c.freed = make(chan struct{})
}

// Release ends a read's hold on a connection. If the cache has forgotten the
// connection, it is closed when no read holds it, or given up when it is
// still being made and no scrape waits for it. A connection the cache keeps
// waits idle_timeout for the next read.
func (c *ConnCache) Release(entry *Conn) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	entry.Calls--
	entry.lastUsed = time.Now()
	if entry.Calls > 0 {
		return
	}
	if !IsClosedChannel(entry.ready) {
		if entry.Retired && !entry.givenUp {
			c.giveUpLocked(entry, "unused")
		}
		// A connection still being made is otherwise seen to when it is
		// made (dial).
		return
	}
	c.unheldLocked(entry)
}

// unheldLocked sees to a made connection no read holds: closed when the
// cache has forgotten it, its idle timer started when the cache keeps it,
// and the scrapes waiting at their collector's max_open_connections woken.
func (c *ConnCache) unheldLocked(entry *Conn) {
	if entry.Retired {
		c.closeLocked(entry, "unused")
		return
	}
	if idle := entry.Key.IdleTimeout; idle > 0 {
		if entry.idle == nil {
			entry.idle = time.AfterFunc(idle, func() { c.idleEnded(entry) })
		} else {
			entry.idle.Reset(idle)
		}
	}
	c.wakeLocked()
	fetch.SocketIdle()
}

// closeIdle closes the connection of the cache that no read holds and that
// was used longest ago, for a scrape of any type that waits for a connection
// (fetch.SpareSockets), and says whether there was one.
func (c *ConnCache) closeIdle() bool {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	var oldest *Conn
	for _, entry := range c.Entries {
		if entry.Calls == 0 && IsClosedChannel(entry.ready) && entry.Client != nil && !entry.closed && (oldest == nil || entry.lastUsed.Before(oldest.lastUsed)) {
			oldest = entry
		}
	}
	if oldest == nil {
		return false
	}
	delete(c.Entries, oldest.Key)
	oldest.Retired = true
	c.closeLocked(oldest, "for another connection")
	return true
}

// idleEnded closes a connection nothing has used for idle_timeout.
func (c *ConnCache) idleEnded(entry *Conn) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if c.Entries[entry.Key] != entry || entry.Calls > 0 {
		return
	}
	if rest := entry.Key.IdleTimeout - time.Since(entry.lastUsed); rest > 0 {
		entry.idle.Reset(rest)
		return
	}
	delete(c.Entries, entry.Key)
	entry.Retired = true
	c.closeLocked(entry, "idle")
}

// Drop forgets a connection and closes it now, whatever reads hold it: one
// that keepalives found dead, one a read lost, or one a read left stalled.
// The reads on it fail, and the next scrapes make a new one.
func (c *ConnCache) Drop(entry *Conn, why string) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if c.Entries[entry.Key] == entry {
		delete(c.Entries, entry.Key)
	}
	entry.Retired = true
	c.closeLocked(entry, why)
}

// retireLocked marks a connection the cache has just forgotten, and closes
// it unless a read holds it, or gives up its making unless a scrape waits
// for it; release closes it, or gives it up, then.
func (c *ConnCache) retireLocked(entry *Conn, why string) {
	entry.Retired = true
	switch {
	case entry.Calls > 0:
	case !IsClosedChannel(entry.ready):
		c.giveUpLocked(entry, why)
	default:
		c.closeLocked(entry, why)
	}
}

// closeLocked closes a connection once. Closing the SSH connection closes
// its socket, which at once ends anything waiting on it. What is attached
// to it, an SFTP session, is closed afterwards and separately, because its
// close waits for a request being sent, which the socket's close ends.
func (c *ConnCache) closeLocked(entry *Conn, why string) {
	if entry.closed || entry.Client == nil {
		return
	}
	entry.closed = true
	if entry.idle != nil {
		entry.idle.Stop()
	}
	c.disownLocked(entry)
	_ = entry.Client.Close()
	if entry.Attached != nil {
		go func() { _ = entry.Attached.Close() }()
	}
	Event("closed: "+why, entry.Key.Address)
}

// Lost says a session's error is its connection ending under it.
func Lost(entry *Conn, err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ETIMEDOUT) || IsClosedChannel(entry.Ended)
}

// watch notes a connection that ended, closed by either side or broken, so
// no scrape is handed it again.
func (c *ConnCache) watch(entry *Conn) {
	_ = entry.Client.Wait()
	close(entry.Ended)
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if c.Entries[entry.Key] == entry {
		delete(c.Entries, entry.Key)
	}
	entry.Retired = true
	c.closeLocked(entry, "ended")
}

// keepalive sends a keepalive request every keepalive_interval, and drops
// the connection when keepalive_count_max in a row go unanswered within an
// interval.
func (c *ConnCache) keepalive(entry *Conn) {
	interval, most := entry.Key.KeepaliveInterval, entry.Key.KeepaliveCountMax
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	missed := 0
	for {
		select {
		case <-ticker.C:
		case <-entry.Ended:
			return
		}
		answered := make(chan error, 1)
		go func() {
			_, _, err := entry.Client.SendRequest("keepalive@openssh.com", true, nil)
			answered <- err
		}()
		wait := time.NewTimer(interval)
		select {
		case err := <-answered:
			if err == nil {
				missed = 0
				Event("keepalive", entry.Key.Address)
			} else {
				missed++
			}
		case <-wait.C:
			missed++
		case <-entry.Ended:
			wait.Stop()
			return
		}
		wait.Stop()
		if missed > 0 {
			Event("keepalive failed", entry.Key.Address)
		}
		if missed >= most {
			c.Drop(entry, "keepalive")
			return
		}
	}
}

// Follow removes from every connection the collectors that the current
// configuration no longer has, or has with other connection settings, and
// closes connections no collector still uses. A collector's settings are
// its own plus those of each of its static targets, whose credentials may
// replace its own. Two reloads close together may be followed in reverse
// order. A connection closed by following the older configuration is then
// made again at the next scrape that needs it.
func (c *ConnCache) Follow(collectors []model.Collector, targets []model.StaticTarget) {
	wanted := map[string]map[Settings]bool{}
	byName := map[string]*model.Collector{}
	for i := range collectors {
		col := &collectors[i]
		if col.Request.Type != c.requestType {
			continue
		}
		byName[col.Name] = col
		wanted[col.Name] = map[Settings]bool{SettingsOf(col, fetch.RequestOverrides{}): true}
	}
	for i := range targets {
		if col := byName[targets[i].Collector]; col != nil {
			wanted[col.Name][SettingsOf(col, fetch.TargetOverrides(&targets[i]))] = true
		}
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	for key, entry := range c.Entries {
		for user := range entry.users {
			if !wanted[user][key.Settings] {
				delete(entry.users, user)
			}
		}
		if len(entry.users) == 0 {
			delete(c.Entries, key)
			if !IsClosedChannel(entry.ready) && entry.Calls == 0 {
				c.giveUpLocked(entry, "reload")
				continue
			}
			c.retireLocked(entry, "reload")
		}
	}
	for entry := range c.making {
		if wanted[entry.maker] == nil {
			entry.makerGone = true
		}
	}
	for _, counts := range []map[string]uint64{c.Connects, c.limitWaits, c.limitFailures} {
		for name := range counts {
			if wanted[name] == nil {
				delete(counts, name)
			}
		}
	}
}

// CloseAll closes every connection for the exporter's shutdown and gives up
// those being made, including those the cache has forgotten. It also
// forgets how many connections each collector made and its counts at
// max_open_connections. These counts cover the exporter's life, like every
// other self-metric's, and a test's exporter is a new life.
func (c *ConnCache) CloseAll() {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	for key, entry := range c.Entries {
		if !IsClosedChannel(entry.ready) {
			c.giveUpLocked(entry, "shutdown")
			continue
		}
		delete(c.Entries, key)
		entry.Retired = true
		c.closeLocked(entry, "shutdown")
	}
	for entry := range c.making {
		if !entry.givenUp {
			c.giveUpLocked(entry, "shutdown")
		}
	}
	c.Connects = map[string]uint64{}
	c.limitWaits, c.limitFailures = map[string]uint64{}, map[string]uint64{}
}

// CollectorConnections reports the connections a collector's scrapes use
// that are open now, and how many its scrapes have made.
func (c *ConnCache) CollectorConnections(collector string) (open int, made uint64) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	for _, entry := range c.Entries {
		if entry.users[collector] && entry.Client != nil && !entry.closed {
			open++
		}
	}
	return open, c.Connects[collector]
}

// LimitCounts reports how many of a collector's scrapes waited for room at
// its max_open_connections, and how many failed there.
func (c *ConnCache) LimitCounts(collector string) (waited, failed uint64) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return c.limitWaits[collector], c.limitFailures[collector]
}

// TraceSSH records a read or a command in a debug probe's request section:
// method (as the http_method label names it), the host, the account, the
// file, directory or command, whether the connection was kept from an
// earlier scrape or made for this one, and extra, any further fields the
// type shows, such as the command line.
func TraceSSH(ctx context.Context, method string, key ConnKey, shown string, extra http.Header, entry *Conn, reused bool, err error) {
	connection := "new"
	if reused {
		connection = "reused"
	}
	header := http.Header{"Ssh-User": {key.Username}, "Ssh-Connection": {connection}}
	maps.Copy(header, extra)
	fetch.TraceRequest(ctx, method, shown, header, "", false)
	if trace, _ := ctx.Value(fetch.RequestTraceKey{}).(*fetch.RequestTrace); entry != nil && !reused && trace != nil && trace == entry.Trace {
		// The connection made for the scrape: its lookup, connection and
		// handshake, and the span from the connection's start.
		fetch.TraceAddPhases(ctx, entry.Phases)
	}
	if err != nil {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
	}
}

// IsClosedChannel says whether ch is closed, without waiting.
func IsClosedChannel(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// sshFilesStamp describes a connection's files as they are on disk now.
func sshFilesStamp(s Settings) string {
	return fetch.FilesStamp(s.PrivateKeyFile, s.passphraseFile, s.PasswordFile, s.KnownHostsFile)
}

// dialSSH makes a connection in stages: TCP to the address, checked against
// the policy as it is made; the SSH handshake, with the host key verified
// against known_hosts_file and the account authenticated; and, when attach
// is not nil, what attach starts on it, such as an SFTP session. All of it
// runs within ctx, or sshConnectTimeout when ctx has no deadline. stage is
// set to each stage as it starts. A connection that could not be made, or
// that the server closed or reset before it was, is made again under the
// scrape's request.retry (fetch.ConnectRetried), within the scrape's
// deadline; an account the server refuses is not.
func dialSSH(ctx context.Context, key ConnKey, stage *atomic.Int32, attach func(context.Context, ConnKey, *ssh.Client) (io.Closer, error)) (*ssh.Client, io.Closer, []fetch.TracedPhase, error) {
	type dialed struct {
		client   *ssh.Client
		attached io.Closer
		timing   *fetch.ConnTiming
	}
	d, err := fetch.ConnectRetried(ctx, func(attempt context.Context) (dialed, error) {
		client, attached, timing, err := dialSSHTimed(attempt, key, stage, attach)
		return dialed{client, attached, timing}, err
	})
	return d.client, d.attached, d.timing.Phases(), err
}

// dialSSHTimed is dialSSH, the lookup, the connection and the handshake
// timed.
func dialSSHTimed(ctx context.Context, key ConnKey, stage *atomic.Int32, attach func(context.Context, ConnKey, *ssh.Client) (io.Closer, error)) (*ssh.Client, io.Closer, *fetch.ConnTiming, error) {
	ctx, timing := fetch.TimeConns(ctx)
	config, hostKeyFailure, err := sshClientConfig(key)
	if err != nil {
		return nil, nil, nil, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, sshConnectTimeout)
		defer cancel()
	}
	if key.Policy != nil {
		guard := &fetch.PolicyGuard{Policy: key.Policy, Hosts: map[string]bool{}}
		if err := guard.Check(ctx, &url.URL{Scheme: "ssh", Host: key.Address}); err != nil {
			return nil, nil, nil, err
		}
		ctx = context.WithValue(ctx, fetch.PolicyGuardKey{}, guard)
	}
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	conn, err := fetch.PolicyDialer(fetch.SocketDial(dialer.DialContext))(ctx, "tcp", key.Address)
	if err != nil {
		if errors.Is(err, fetch.ErrTargetRefused) {
			return nil, nil, nil, err
		}
		return nil, nil, nil, fmt.Errorf("connecting to %s: %w", key.Address, err)
	}
	fetch.BoundUnacked(conn)
	// The handshake and the start of the session take no context: the
	// socket's deadline bounds them, and is brought forward when ctx ends.
	stop := fetch.BindDeadline(ctx, conn)
	defer stop()
	stage.Store(StageHandshake)
	var clientConn ssh.Conn
	var channels <-chan ssh.NewChannel
	var requests <-chan *ssh.Request
	err = timing.Handshake("handshake", func() error {
		var err error
		clientConn, channels, requests, err = ssh.NewClientConn(conn, key.Address, config)
		return err
	})
	if err != nil {
		_ = conn.Close()
		return nil, nil, nil, sshHandshakeError(ctx, key, err, *hostKeyFailure)
	}
	client := ssh.NewClient(clientConn, channels, requests)
	var attached io.Closer
	if attach != nil {
		stage.Store(sshStageSession)
		if attached, err = attach(ctx, key, client); err != nil {
			_ = client.Close()
			return nil, nil, nil, err
		}
	}
	if !stop() {
		// ctx ended just as the connection was made: the socket's
		// deadline is past, and the connection of no use.
		if attached != nil {
			_ = attached.Close()
		}
		_ = client.Close()
		return nil, nil, nil, fmt.Errorf("connecting to %s over SSH: %w", key.Address, ctx.Err())
	}
	_ = conn.SetDeadline(time.Time{})
	return client, attached, timing, nil
}

// sshHandshakeError says in plain words why a handshake failed: the host
// key, which hostKeyFailure holds when the check refused it, the
// authentication, or the deadline.
func sshHandshakeError(ctx context.Context, key ConnKey, err error, hostKeyFailure error) error {
	switch {
	case hostKeyFailure != nil:
		return hostKeyFailure
	case errors.Is(err, errSSHInteractiveRounds):
		return fmt.Errorf("the host %s refused user %q: it asked keyboard-interactive questions in more than %d rounds, and the password in %s is given in %d at most; check request.username and the credential files, and that the host's keyboard-interactive questions ask for the password alone", key.Address, key.Username, sshInteractiveRounds, key.PasswordFile, sshInteractiveRounds)
	case strings.Contains(err.Error(), "unable to authenticate"):
		tried := sshMethodsTried(err)
		message := fmt.Sprintf("the host %s refused user %q: authentication failed with %s", key.Address, key.Username, strings.Join(sshMethods(key.Settings), " and "))
		if len(tried) > 0 {
			message += " (the SSH methods tried: " + strings.Join(tried, ", ") + ")"
		}
		message += "; check request.username and the credential files"
		if slices.Contains(tried, "keyboard-interactive") {
			message += ", and that the host's keyboard-interactive questions ask for the password alone: they are answered with it, and those the host echoes with the username"
		}
		return errors.New(message)
	case ctx.Err() != nil:
		return fmt.Errorf("the SSH handshake with %s did not finish: %w", key.Address, ctx.Err())
	}
	return fmt.Errorf("the SSH handshake with %s failed: %w", key.Address, err)
}

// sshMethodsTried are the SSH authentication methods a refused handshake
// tried, as x/crypto's error lists them, without "none", which asks the host
// for the methods it takes and offers nothing.
func sshMethodsTried(err error) []string {
	_, rest, found := strings.Cut(err.Error(), "attempted methods [")
	if !found {
		return nil
	}
	list, _, _ := strings.Cut(rest, "]")
	return slices.DeleteFunc(strings.Fields(list), func(method string) bool { return method == "none" })
}

// sshMethods names the credentials a connection authenticates with, in order.
func sshMethods(s Settings) []string {
	var methods []string
	if s.PrivateKeyFile != "" {
		methods = append(methods, "the private key in "+s.PrivateKeyFile)
	}
	if s.PasswordFile != "" {
		methods = append(methods, "the password in "+s.PasswordFile)
	}
	return methods
}

// sshClientConfig reads a connection's files, as they are now, into the
// configuration of its handshake. It uses the private key, decrypted with
// its passphrase, and the password, tried in that order. The password is
// sent with SSH's password method, or, to a host that does not take that
// method, as the answer to keyboard-interactive questions, which a host that
// takes passwords only through PAM asks (sshInteractiveFallback). The host
// key must be among the known_hosts lines. The host key algorithms of the
// lines known for the host are requested first, so a host offering several
// keys presents one the file has. If the host offers none of them, it
// presents another, which is refused as not the one known_hosts_file holds.
// When the check refuses the host's key, the returned failure holds the
// reason, in the words of HostKeyError.
func sshClientConfig(key ConnKey) (*ssh.ClientConfig, *error, error) {
	var methods []ssh.AuthMethod
	var callback ssh.ClientAuthCallback
	if key.PrivateKeyFile != "" {
		signer, err := sshSigner(key.PrivateKeyFile, key.passphraseFile)
		if err != nil {
			return nil, nil, err
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	if key.PasswordFile != "" {
		password, err := readSSHPassword(key.PasswordFile)
		if err != nil {
			return nil, nil, err
		}
		methods = append(methods, ssh.Password(password))
		callback = sshInteractiveFallback(key.PrivateKeyFile != "", ssh.KeyboardInteractive(sshAnswers(key.Username, password)))
	}
	known, err := ReadKnownHosts(key.KnownHostsFile)
	if err != nil {
		return nil, nil, err
	}
	failure := new(error)
	config := &ssh.ClientConfig{
		User:         key.Username,
		Auth:         methods,
		AuthCallback: callback,
		HostKeyCallback: func(hostname string, remote net.Addr, hostKey ssh.PublicKey) error {
			if err := known.Verify(hostname, remote, hostKey); err != nil {
				*failure = HostKeyError(key, hostKey, err, known)
				return *failure
			}
			return nil
		},
		HostKeyAlgorithms: KnownHostKeyAlgorithms(known, key.Address),
	}
	return config, failure, nil
}

// sshInteractiveFallback picks keyboard-interactive, answered with the
// password, as the next method of a handshake. It does so only after the
// host has been offered every other method of the connection that it takes,
// and only when the host neither takes nor has refused the password method.
// Otherwise a host that takes both, as OpenSSH with PAM does by default,
// would get a wrong password twice, which counts twice towards its
// MaxAuthTries, a PAM lockout or fail2ban. In other cases x/crypto picks from
// the configured methods, the private key and the password, in that order.
func sshInteractiveFallback(hasKey bool, interactive ssh.AuthMethod) ssh.ClientAuthCallback {
	own := []string{"password"}
	if hasKey {
		own = []string{"publickey", "password"}
	}
	return func(ctx *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
		done := func(method string) bool {
			return slices.Contains(ctx.TriedMethods, method) || slices.Contains(ctx.PartialSuccessMethods, method)
		}
		for _, method := range own {
			if slices.Contains(ctx.AllowedMethods, method) && !done(method) {
				return nil, nil
			}
		}
		if slices.Contains(ctx.AllowedMethods, "password") || done("password") || done("keyboard-interactive") || !slices.Contains(ctx.AllowedMethods, "keyboard-interactive") {
			return nil, nil
		}
		return interactive, nil
	}
}

// sshInteractiveRounds is the most rounds of keyboard-interactive questions
// a connection answers with the password; a round without a question sends
// nothing, and is not counted.
const sshInteractiveRounds = 3

// errSSHInteractiveRounds ends keyboard-interactive at a host that asks
// more rounds of questions than sshInteractiveRounds.
var errSSHInteractiveRounds = errors.New("the host asked more rounds of keyboard-interactive questions than are answered")

// sshAnswers answers a host's keyboard-interactive questions for at most
// sshInteractiveRounds rounds, after which the method fails. Questions the
// host does not echo (how a host asks for a secret) get the password.
// Questions it echoes (how it asks for a name) get the username.
func sshAnswers(username, password string) ssh.KeyboardInteractiveChallenge {
	rounds := 0
	return func(_, _ string, questions []string, echos []bool) ([]string, error) {
		if len(questions) > 0 {
			rounds++
		}
		if rounds > sshInteractiveRounds {
			return nil, errSSHInteractiveRounds
		}
		answers := make([]string, len(questions))
		for i := range questions {
			answers[i] = password
			if i < len(echos) && echos[i] {
				answers[i] = username
			}
		}
		return answers, nil
	}
}

// readSSHPassword reads the password in PasswordFile.
func readSSHPassword(passwordFile string) (string, error) {
	password, err := fetch.RequiredCredential("request.password_file", passwordFile)
	if err != nil {
		return "", err
	}
	return password, nil
}

// sshSigner reads a private key, decrypting it with the passphrase in
// passphraseFile when it is encrypted.
func sshSigner(keyFile, passphraseFile string) (ssh.Signer, error) {
	data, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("reading request.private_key_file: %w", err)
	}
	// x/crypto reads no encrypted PKCS#8 key, and would call it a key of a
	// type it does not know.
	if block, _ := pem.Decode(data); block != nil && block.Type == "ENCRYPTED PRIVATE KEY" {
		return nil, fmt.Errorf("request.private_key_file %s is an encrypted PKCS#8 key, which cannot be read; convert it to OpenSSH's format with ssh-keygen -p -f %s, which asks for its passphrase and a new one, or write it unencrypted", keyFile, keyFile)
	}
	signer, err := ssh.ParsePrivateKey(data)
	var encrypted *ssh.PassphraseMissingError
	switch {
	case errors.As(err, &encrypted) && passphraseFile == "":
		return nil, fmt.Errorf("request.private_key_file %s is encrypted; name the file of its passphrase in request.passphrase_file", keyFile)
	case errors.As(err, &encrypted):
		passphrase, err := fetch.ReadCredentialFile(passphraseFile)
		if err != nil {
			return nil, fmt.Errorf("reading request.passphrase_file: %w", err)
		}
		signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
		if err != nil {
			return nil, fmt.Errorf("request.private_key_file %s could not be decrypted with the passphrase in %s: %w", keyFile, passphraseFile, err)
		}
	case err != nil:
		return nil, fmt.Errorf("request.private_key_file %s is not a private key: %w; give an OpenSSH, PKCS#1, PKCS#8 or SEC 1 private key", keyFile, err)
	}
	return signer, nil
}

// KnownHosts is a parsed known_hosts file. It holds the host key check and,
// each in the form ssh.PublicKey.Marshal writes, the keys of its
// @cert-authority lines, the subset of those whose line names every host
// with a bare *, and the keys of its @revoked lines.
type KnownHosts struct {
	Check                         ssh.HostKeyCallback
	Authorities, anyHost, Revoked map[string]bool
}

// ReadKnownHosts reads a known_hosts file.
func ReadKnownHosts(file string) (*KnownHosts, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading request.known_hosts_file: %w", err)
	}
	lines := 0
	spelled := map[string][]string{}
	known := &KnownHosts{Authorities: map[string]bool{}, anyHost: map[string]bool{}, Revoked: map[string]bool{}}
	for line := range strings.SplitSeq(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines++
			fields := strings.Fields(line)
			addSpellings(spelled, fields[0])
			if len(fields) < 3 || fields[0] != "@cert-authority" && fields[0] != "@revoked" {
				continue
			}
			marked, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(fields[2:], " ")))
			if err != nil {
				continue
			}
			switch {
			case fields[0] == "@revoked":
				known.Revoked[string(marked.Marshal())] = true
			case fields[1] == "*":
				known.anyHost[string(marked.Marshal())] = true
				fallthrough
			default:
				known.Authorities[string(marked.Marshal())] = true
			}
		}
	}
	if lines == 0 {
		return nil, fmt.Errorf("request.known_hosts_file %s holds no host key; add the host's line, as ssh-keyscan writes it", file)
	}
	known.Check, err = knownhosts.New(file)
	if err != nil {
		return nil, fmt.Errorf("request.known_hosts_file %s cannot be read as known_hosts lines: %w", file, err)
	}
	if len(spelled) > 0 {
		known.Check = checkSpelled(known.Check, spelled)
	}
	return known, nil
}

// addSpellings notes in spelled each name of hosts, the first field of a
// known_hosts line, that is written with upper-case letters, by its address
// (host:port) in lower case. Patterns and hashed names are left as they are.
func addSpellings(spelled map[string][]string, hosts string) {
	if strings.HasPrefix(hosts, "|") || strings.HasPrefix(hosts, "@") {
		return
	}
	for name := range strings.SplitSeq(hosts, ",") {
		if name == strings.ToLower(name) || strings.ContainsAny(name, "*?!") {
			continue
		}
		address := net.JoinHostPort(name, sshDefaultPort)
		if strings.HasPrefix(name, "[") {
			host, port, err := net.SplitHostPort(name)
			if err != nil {
				continue
			}
			address = net.JoinHostPort(host, port)
		}
		spelled[strings.ToLower(address)] = append(spelled[strings.ToLower(address)], address)
	}
}

// checkSpelled is check, x/crypto's, which takes a line's name only in the
// case it is written in, asked again for each spelling the file has of the
// address, whose host is in lower case: OpenSSH takes a host's name in any
// case. A certificate is not asked for again, as its principals would be
// held to the line's spelling.
func checkSpelled(check ssh.HostKeyCallback, spelled map[string][]string) ssh.HostKeyCallback {
	return func(address string, remote net.Addr, hostKey ssh.PublicKey) error {
		err := check(address, remote, hostKey)
		var refused *knownhosts.KeyError
		if _, isCert := hostKey.(*ssh.Certificate); isCert || !errors.As(err, &refused) {
			return err
		}
		want := slices.Clone(refused.Want)
		for _, as := range spelled[address] {
			err := check(as, remote, hostKey)
			if err == nil {
				return nil
			}
			if errors.As(err, &refused) {
				want = append(want, refused.Want...)
			}
		}
		return &knownhosts.KeyError{Want: want}
	}
}

// Verify checks the key a host presented against the file. Where x/crypto's
// check refuses a host certificate that OpenSSH accepts, verify does as
// OpenSSH does. A certificate whose authority has an @cert-authority line
// naming every host with a bare * is accepted on every port, since
// OpenSSH's * matches [host]:port, while x/crypto accepts a bare * only for
// port 22. A certificate that no @cert-authority line trusts for the host is
// checked again as the plain key it certifies, which a line of the host's
// may hold (OpenSSH's "no matching CA found, retry with plain key"), unless
// its authority is @revoked.
func (k *KnownHosts) Verify(address string, remote net.Addr, hostKey ssh.PublicKey) error {
	err := k.Check(address, remote, hostKey)
	cert, ok := hostKey.(*ssh.Certificate)
	if err == nil || !ok || !IsNoAuthority(err) {
		return err
	}
	authority := cert.SignatureKey.Marshal()
	if host, port, splitErr := net.SplitHostPort(address); splitErr == nil && port != sshDefaultPort && k.anyHost[string(authority)] {
		return k.Check(net.JoinHostPort(host, sshDefaultPort), remote, hostKey)
	}
	if !k.Revoked[string(authority)] && !k.Authorities[string(cert.Key.Marshal())] && k.Check(address, remote, cert.Key) == nil {
		return nil
	}
	return err
}

// IsNoAuthority says a host certificate was refused because no
// @cert-authority line trusts its authority for the host; x/crypto says so
// in words alone.
func IsNoAuthority(err error) bool {
	return strings.Contains(err.Error(), "ssh: no authorities for hostname")
}

// KnownHostKeyAlgorithms returns the host key algorithms to request from
// address. First come those of the keys the file knows for it, in file
// order, then every other algorithm this client supports. So a host that no
// longer offers the known type presents another and is refused because the
// key is not the known one. When an @cert-authority line is known for the
// address, the certificate algorithms come first, since a host certificate
// of any key type may be signed by a certificate authority of any key type.
// A host whose certificate is signed by another authority is still accepted
// by a line of its plain key (KnownHosts.verify). An @cert-authority line
// naming every host with a bare * puts the certificate algorithms first
// only for a host with no plain line in the file. For a host with one, that
// line's types come first, as OpenSSH does, so a host that also presents a
// certificate of another authority is accepted by its line. The result is
// none (the client's own order) when the file knows no key for the address.
// The algorithms are found by asking the check about a key no file holds,
// whose refusal lists the keys known for the address.
func KnownHostKeyAlgorithms(k *KnownHosts, address string) []string {
	probe, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public())
	if err != nil {
		return nil
	}
	var refused *knownhosts.KeyError
	listed := errors.As(k.Check(address, &net.TCPAddr{IP: net.IPv4zero, Port: 22}, probe), &refused) && len(refused.Want) > 0
	if !listed && len(k.anyHost) == 0 {
		return nil
	}
	var algorithms []string
	add := func(names ...string) {
		for _, name := range names {
			if !slices.Contains(algorithms, name) {
				algorithms = append(algorithms, name)
			}
		}
	}
	supported := ssh.SupportedAlgorithms().HostKeys
	certificates := func() {
		add(slices.DeleteFunc(slices.Clone(supported), func(name string) bool { return !strings.Contains(name, "-cert-v01@openssh.com") })...)
	}
	if !listed {
		certificates()
		add(supported...)
		return algorithms
	}
	for _, known := range refused.Want {
		if k.Authorities[string(known.Key.Marshal())] {
			certificates()
		}
	}
	for _, known := range refused.Want {
		if k.Authorities[string(known.Key.Marshal())] {
			continue
		}
		switch known.Key.Type() {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		default:
			add(known.Key.Type())
		}
	}
	add(supported...)
	return algorithms
}

// HostKeyError says why the host's key was refused, and what to do.
func HostKeyError(key ConnKey, hostKey ssh.PublicKey, err error, known *KnownHosts) error {
	presented := KeyName(hostKey)
	var refused, plain *knownhosts.KeyError
	var revoked *knownhosts.RevokedError
	cert, isCert := hostKey.(*ssh.Certificate)
	switch {
	case errors.As(err, &revoked):
		return fmt.Errorf("the host %s presented the key %s, which request.known_hosts_file %s marks @revoked", key.Address, presented, key.KnownHostsFile)
	case isCert && (RevokedCertificate(err) || IsNoAuthority(err)) && known.Revoked[string(cert.SignatureKey.Marshal())]:
		return fmt.Errorf("the host %s presented a host certificate, %s, signed by the authority %s, which request.known_hosts_file %s marks @revoked", key.Address, presented, KeyName(cert.SignatureKey), key.KnownHostsFile)
	case isCert && RevokedCertificate(err):
		return fmt.Errorf("the host %s presented a host certificate of the key %s, which request.known_hosts_file %s marks @revoked", key.Address, KeyName(cert.Key), key.KnownHostsFile)
	case isCert && IsNoAuthority(err) && known.Revoked[string(cert.Key.Marshal())]:
		return fmt.Errorf("the host %s presented a host certificate, %s, signed by the authority %s, which no @cert-authority line of request.known_hosts_file %s trusts for the host, of the key %s, which the file marks @revoked", key.Address, presented, KeyName(cert.SignatureKey), key.KnownHostsFile, KeyName(cert.Key))
	case isCert && IsNoAuthority(err) && errors.As(known.Check(key.Address, &net.TCPAddr{IP: net.IPv4zero, Port: 22}, cert.Key), &plain) && len(plain.Want) > 0:
		return fmt.Errorf("the host %s presented a host certificate, %s, signed by the authority %s, which no @cert-authority line of request.known_hosts_file %s trusts for the host, of the key %s, which is not the one the file holds for the host; add an @cert-authority line of the authority that signs the host's certificates, naming the host as it is scraped, [host]:port or a pattern such as [*]:port for a port other than 22, or, when the host's key changed, replace its line", key.Address, presented, KeyName(cert.SignatureKey), key.KnownHostsFile, KeyName(cert.Key))
	case isCert && IsNoAuthority(err):
		return fmt.Errorf("the host %s presented a host certificate, %s, signed by the authority %s, which no @cert-authority line of request.known_hosts_file %s trusts for the host, and no line of the file holds the key it certifies; add an @cert-authority line of the authority that signs the host's certificates, naming the host as it is scraped, [host]:port or a pattern such as [*]:port for a port other than 22, or the host's own line", key.Address, presented, KeyName(cert.SignatureKey), key.KnownHostsFile)
	case errors.As(err, &refused) && len(refused.Want) == 0:
		host, port, _ := net.SplitHostPort(key.Address)
		return fmt.Errorf("the host %s is not in request.known_hosts_file %s; add its line, which `ssh-keyscan -p %s %s` prints, after checking that the key's fingerprint, %s, is the host's own (ssh-keygen -lf on the host's /etc/ssh/ssh_host_*_key.pub)", key.Address, key.KnownHostsFile, port, host, presented)
	case errors.As(err, &refused):
		return fmt.Errorf("the host %s presented the key %s, which is not the one request.known_hosts_file %s holds for it; either the host's key changed and its line must be replaced, or something stands between the exporter and the host", key.Address, presented, key.KnownHostsFile)
	}
	return fmt.Errorf("the key of the host %s could not be checked against request.known_hosts_file %s: %w", key.Address, key.KnownHostsFile, err)
}

// KeyName names a key by its type and SHA-256 fingerprint.
func KeyName(key ssh.PublicKey) string {
	return key.Type() + " " + ssh.FingerprintSHA256(key)
}

// RevokedCertificate says a host certificate was refused because its key or
// its authority is @revoked; x/crypto says so in words alone.
func RevokedCertificate(err error) bool {
	return strings.HasPrefix(err.Error(), "ssh: certificate serial ") && strings.HasSuffix(err.Error(), " revoked")
}
