package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A sql collector keeps its connections to a target in a pool, a
// database/sql DB. There is one pool for each collector, target and set of
// connection settings (sqlPoolKey): the account and credential files, the
// database, the options, the TLS settings, the connection settings and the
// policy. So a change to any of them gets a pool of its own. A pool is made at
// the first scrape that needs it and shared by the collector's later scrapes
// of the target. A pool is never shared between collectors.
//
// The limits apply to targets, not pools. A target (sqlTargetKey) is the
// collector, the server or Snowflake account, and the connection settings.
// So the pools of the databases and accounts a collector reaches on one
// server belong to one target. A static target whose connections block gives
// it other settings is a target of its own, with its own limits.
//
//   - max_per_target bounds the connections to a target, across its pools.
//     A scrape, or a keepalive ping, holds one of the target's places
//     (sqlTarget.sem) while it has a connection. A scrape that finds every
//     place taken waits for one within its deadline, counted in the
//     collector's limit waits. If the deadline comes first, it fails naming
//     the limit, counted in its limit failures. Idle connections hold no
//     place. So before a scrape makes a connection, if the target's places
//     taken plus its other pools' idle connections exceed the limit, it first
//     closes enough of those idle connections (makeRoom). This holds the
//     connections open to the target, in use or idle, to the limit. A reload
//     that changes the settings makes another target, so the old one's pools
//     drain under the old limit. Each pool is held to the limit too
//     (DB.SetMaxOpenConns). A target keeps no more pools than max_per_target,
//     since a pool is of no use without a connection, and no more than
//     sqlMaxPoolsPerTarget without a limit. A scrape that needs another pool
//     at the limit closes the target's least recently used pool that no
//     scrape is using. It fails, counted in the limit failures, when every
//     pool is in use (roomForPoolLocked).
//   - max_idle_per_target is how many connections a target keeps idle
//     between scrapes, across its pools. A pool keeps no more
//     (SetMaxIdleConns), and a connection given back to a target whose pools
//     already keep that many idle is closed (giveBack). idle_timeout is how
//     long an idle connection is kept (SetConnMaxIdleTime), and max_lifetime
//     how long one is used at all (SetConnMaxLifetime). A value of 0 keeps
//     none idle, keeps them while the collector exists, and uses them for
//     ever, respectively.
//   - max_targets bounds the targets a collector has pools open for. A scrape
//     of another target at the limit closes the pools of the least recently
//     used target that no scrape is using. It fails, counted in the limit
//     failures, when every target is in use.
//   - keepalive check tcp sets TCP keepalives at the interval on every
//     connection the exporter dials, so a connection that a firewall or a
//     dead host dropped is found broken. check ping asks the database
//     instead. Every interval, each idle connection of the pool is pinged.
//     database/sql closes a connection a ping finds broken when the driver
//     says so. Each failed ping is counted in the collector's keepalive
//     failures. Each ping takes one of the target's places at max_per_target
//     without waiting, so as many connections are pinged as places are free.
//     The round is skipped for the interval when the scrapes hold all of
//     the places. A ping is given the interval to answer in, so it holds the place
//     no longer than until the next one is due. A ping that does not answer
//     by then is a failed ping, and so is a connection the driver finds
//     broken as it is taken to be pinged. It never makes a connection (sqlNoConnect):
//     it pings those the pool keeps idle, or none. A ping does not count as a
//     use of the connection for idle_timeout. database/sql counts a
//     connection's idle time from when it was last given back, including a
//     ping's giving back. So with an idle_timeout the pool records when a
//     scrape last had each connection (sqlIdleUse). The keepalive closes the
//     connection it took, instead of pinging it, when no scrape has had it
//     for idle_timeout.
//
// The credential and TLS files are read each time a connection is made, so a
// password or certificate replaced on disk is used by the next connection. A
// reload closes the pools of collectors it removes and of those whose
// settings it changes (follow). The exporter's shutdown closes all of them
// (CloseAll). A closed pool is forgotten at once, so the next scrape makes a
// new one. But the scrapes using it at that moment, with a statement in
// progress or waiting at its max_per_target, finish on it. Its database/sql
// DB is closed when the last of them is done. A driver's Close of a
// connection may wait on the network, so connections are closed apart from
// the cache's lock and from a scrape past its deadline. A statement's end,
// which a driver may not bound, is bounded by the scrape's deadline (end).

// sqlPoolKey is what a pool is kept by: the collector, the target, the
// database with its placeholders filled, and the collector's settings.
type sqlPoolKey struct {
	collector string
	address   sqlAddress
	database  string
	base      sqlBase
}

// sqlTargetKey is what a target's limits are kept by: the collector, the
// server or account, and the connection settings.
type sqlTargetKey struct {
	collector string
	address   sqlAddress
	conns     sqlConnSettings
}

// sqlTarget is a target's limits and pools. It is kept while the DB of one
// of its pools is open, including a pool a reload closed while scrapes were
// using it. So a pool made for the target in the meantime shares its places
// with the scrapes finishing on the old one.
type sqlTarget struct {
	key sqlTargetKey
	// sem is the target's places at max_per_target, held by a scrape or a
	// keepalive ping while it has a connection; nil without a limit.
	sem chan struct{}
	// pools is the target's pools whose DB is open, and open how many of
	// them are not closed; under the cache's lock.
	pools map[*sqlPool]struct{}
	open  int
	// giving is held while a connection is given back to one of the target's
	// pools to be kept idle (giveBack), from counting the idle connections to
	// the connection's return. So two connections given back at once are
	// counted one after the other.
	giving sync.Mutex
}

// sqlMaxPoolsPerTarget is the most pools a target without a max_per_target
// keeps open. Each database or account a probe names is a pool, a DB with
// its own goroutines. A target with a max_per_target keeps no more pools
// than it may have connections.
const sqlMaxPoolsPerTarget = 64

// poolsPerTarget is how many pools a target of settings s keeps open at most.
func poolsPerTarget(s sqlConnSettings) int {
	if s.maxPerTarget > 0 {
		return s.maxPerTarget
	}
	return sqlMaxPoolsPerTarget
}

// sqlPool is one pool of connections.
type sqlPool struct {
	key     sqlPoolKey
	driver  *sqlDriver
	options map[string]string
	db      *sql.DB
	// target is the target whose limits the pool is held to.
	target *sqlTarget
	// inUse is how many scrapes are using the pool, lastUsed when one
	// last ended, and closed whether the pool has been closed; all three
	// under the cache's lock.
	inUse    int
	lastUsed time.Time
	closed   bool
	// uncounted says the pool was closed for a collector the configuration no
	// longer has, or at shutdown. The connections its last scrapes make are
	// then no longer counted for the collector. Guarded by the cache's lock.
	uncounted bool
	// stop ends the pool's keepalive pings.
	stop chan struct{}
	// made counts the connections made.
	made atomic.Uint64
	// idle is when a scrape last had each connection, for a pool that
	// pings with an idle_timeout; nil for any other.
	idle *sqlIdleUse
	// sockets holds the network connections each connection dialed, keyed by
	// the driver's connection as idle keeps them. When the pool makes another
	// connection, it forgets those of a connection whose network connections
	// are all closed (keepSockets).
	socketsMu sync.Mutex
	sockets   map[any]*sqlSockets
}

// sqlPoolCache is the pools, and the counts of each collector's
// connections, keepalive failures, limit waits and failures, and the rows
// of its last statement.
type sqlPoolCache struct {
	mu      sync.Mutex
	pools   map[sqlPoolKey]*sqlPool
	targets map[sqlTargetKey]*sqlTarget
	// draining is the pools closed while scrapes were using them, until the
	// last is done, whose connections are still the collector's.
	draining                                               map[*sqlPool]struct{}
	connects, keepaliveFailures, limitWaits, limitFailures map[string]uint64
	rows                                                   map[string]int
}

var sqlPools = newSQLPoolCache()

func init() { fetch.SpareSockets(sqlPools.closeIdle) }

func newSQLPoolCache() *sqlPoolCache {
	return &sqlPoolCache{pools: map[sqlPoolKey]*sqlPool{}, targets: map[sqlTargetKey]*sqlTarget{}, draining: map[*sqlPool]struct{}{}, connects: map[string]uint64{}, keepaliveFailures: map[string]uint64{}, limitWaits: map[string]uint64{}, limitFailures: map[string]uint64{}, rows: map[string]int{}}
}

// sqlPoolEvent, set by tests, is told what happens to pools and their
// connections, each event with the target's host:port. The events are
// "made" (a connection), "keepalive" (a ping answered), "keepalive failed",
// "keepalive skipped" (every place at max_per_target taken), "idle closed"
// (a connection the keepalive closed for its idle_timeout), "room made" (an
// idle connection closed for a scrape at max_per_target), "closed: " and why
// for a closed pool, "released" (its DB closed, the last scrape using it
// done), "waiting: max_per_target" (a scrape waiting for a connection),
// "ending" (a scrape's statement beginning to end, before its connection is
// given back or closed) and "end abandoned" (a statement whose end outlived
// the scrape's deadline).
var sqlPoolEvent = hook.New(func(string, string) {})

func sqlEvent(event, address string) {
	sqlPoolEvent.Get()(event, address)
}

// sqlConnectHook, set by tests, makes connections in place of the
// driver: it is given the driver's name and what the driver would have
// been given.
var sqlConnectHook = hook.New[func(ctx context.Context, driverName string, spec *sqlConnectSpec) (driver.Conn, error)](nil)

// sqlNoConnect, a value of a context, says that a connection is to be taken
// from those a pool keeps idle and none made: the pool's connector refuses
// to make one, with errSQLNoIdle, which database/sql gives back as it is.
type sqlNoConnect struct{}

var errSQLNoIdle = errors.New("the pool has no idle connection")

// sqlBrokenIdle, a value of the context a keepalive round takes idle
// connections with, points to its count of those whose driver found them
// broken on resetting their session (sqlGuardReset): database/sql closes such
// a connection and takes the next, and says nothing of it.
type sqlBrokenIdle struct{}

// noConnect is ctx, under which a pool makes no connection.
func noConnect(ctx context.Context) context.Context {
	return context.WithValue(ctx, sqlNoConnect{}, true)
}

// acquire is the pool of key, made now when there is none, with one more
// scrape using it.
func (c *sqlPoolCache) acquire(key sqlPoolKey, options map[string]string) (*sqlPool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.pools[key]; p != nil {
		p.inUse++
		return p, nil
	}
	s := key.base.conns
	tkey := sqlTargetKey{collector: key.collector, address: key.address, conns: s}
	t := c.targets[tkey]
	if limit := s.maxTargets; limit > 0 && (t == nil || t.open == 0) {
		if err := c.roomForTargetLocked(key.collector, limit); err != nil {
			return nil, err
		}
	}
	if t == nil {
		t = &sqlTarget{key: tkey, pools: map[*sqlPool]struct{}{}}
		if s.maxPerTarget > 0 {
			t.sem = make(chan struct{}, s.maxPerTarget)
		}
		c.targets[tkey] = t
	} else if limit := poolsPerTarget(s); t.open >= limit {
		if err := c.roomForPoolLocked(t, limit); err != nil {
			return nil, err
		}
		// Closing the target's last pool forgot the target.
		c.targets[tkey] = t
	}
	p := &sqlPool{key: key, driver: sqlDriverTable[key.base.driver], options: options, target: t, stop: make(chan struct{}), inUse: 1}
	t.pools[p] = struct{}{}
	t.open++
	p.db = sql.OpenDB(&sqlConnector{cache: c, pool: p})
	p.db.SetMaxOpenConns(s.maxPerTarget)
	p.db.SetMaxIdleConns(s.maxIdle)
	p.db.SetConnMaxIdleTime(s.idleTimeout)
	p.db.SetConnMaxLifetime(s.maxLifetime)
	if s.check == sqlCheckPing && s.keepalive > 0 {
		if s.idleTimeout > 0 {
			p.idle = &sqlIdleUse{timeout: s.idleTimeout, used: map[any]time.Time{}}
		}
		go c.keepalive(p, s.keepalive)
	}
	c.pools[key] = p
	return p, nil
}

// roomForTargetLocked makes room for one more target of a collector at its
// max_targets, limit. When the collector has limit targets with pools open,
// it closes the pools of the least recently used target that no scrape is
// using. It fails, counted, when every one of them is in use.
func (c *sqlPoolCache) roomForTargetLocked(collector string, limit int) error {
	busy := map[*sqlTarget]bool{}
	last := map[*sqlTarget]time.Time{}
	for k, p := range c.pools {
		if k.collector != collector {
			continue
		}
		busy[p.target] = busy[p.target] || p.inUse > 0
		if p.lastUsed.After(last[p.target]) {
			last[p.target] = p.lastUsed
		}
	}
	if len(busy) < limit {
		return nil
	}
	var oldest *sqlTarget
	for t, inUse := range busy {
		if !inUse && (oldest == nil || last[t].Before(last[oldest])) {
			oldest = t
		}
	}
	if oldest == nil {
		c.limitFailures[collector]++
		return fmt.Errorf("collector %q has request.connections.max_targets, %d, targets with connections open, each in use by a scrape; raise max_targets", collector, limit)
	}
	for _, p := range c.pools {
		if p.target == oldest {
			c.closeLocked(p, "max_targets", true)
		}
	}
	return nil
}

// roomForPoolLocked makes room for one more pool of a target at limit pools
// (poolsPerTarget): it closes the target's pool used longest ago that no
// scrape is using, and fails, counted, when every one of them is in use.
func (c *sqlPoolCache) roomForPoolLocked(t *sqlTarget, limit int) error {
	var oldest *sqlPool
	for q := range t.pools {
		if !q.closed && q.inUse == 0 && (oldest == nil || q.lastUsed.Before(oldest.lastUsed)) {
			oldest = q
		}
	}
	if oldest == nil {
		c.limitFailures[t.key.collector]++
		if t.key.conns.maxPerTarget > 0 {
			return fmt.Errorf("collector %q has request.connections.max_per_target, %d, pools open to %s, one for each database and account scraped there, each in use by a scrape, and a target keeps no more pools than it may have connections; raise max_per_target", t.key.collector, limit, t.key.address.hostPort)
		}
		return fmt.Errorf("collector %q has %d pools open to %s, one for each database and account scraped there, each in use by a scrape, the most a target without request.connections.max_per_target keeps; scrape fewer of its databases and accounts at once, or set max_per_target", t.key.collector, limit, t.key.address.hostPort)
	}
	c.closeLocked(oldest, "pools per target", true)
	return nil
}

// release is a scrape done with its pool, which closes a pool closed while
// it was in use when the scrape is the last using it.
func (c *sqlPoolCache) release(p *sqlPool) {
	defer fetch.SocketIdle()
	c.mu.Lock()
	defer c.mu.Unlock()
	p.inUse--
	p.lastUsed = time.Now()
	if p.closed && p.inUse == 0 {
		delete(c.draining, p)
		c.closeDBLocked(p)
	}
}

// closeLocked forgets a pool, so that the next scrape makes a new one, and
// closes it. It closes at once when no scrape is using it, and otherwise
// when the last of them is done (release). Its idle connections are closed
// now, and each one in use when it is given back. Meanwhile the scrapes
// using it, including those waiting at its max_per_target, finish on it.
// counted says the connections they make are still counted for the collector.
func (c *sqlPoolCache) closeLocked(p *sqlPool, why string, counted bool) {
	if p.closed {
		return
	}
	p.closed = true
	p.uncounted = !counted
	p.target.open--
	if c.pools[p.key] == p {
		delete(c.pools, p.key)
	}
	close(p.stop)
	sqlEvent("closed: "+why, p.key.address.hostPort)
	if p.inUse == 0 {
		c.closeDBLocked(p)
		return
	}
	// database/sql closes the idle connections in SetMaxIdleConns, each
	// driver's Close, which may wait on the network, called there: apart,
	// not under the cache's lock.
	go p.db.SetMaxIdleConns(0)
	if counted {
		c.draining[p] = struct{}{}
	}
}

// closeDBLocked closes a pool's DB, and forgets its target with the last
// of the target's pools.
func (c *sqlPoolCache) closeDBLocked(p *sqlPool) {
	t := p.target
	delete(t.pools, p)
	if len(t.pools) == 0 && c.targets[t.key] == t {
		delete(c.targets, t.key)
	}
	closeSQLDB(p)
}

// closeSQLDB closes a pool's DB, apart: a driver's Close of a connection may
// wait on the network.
func closeSQLDB(p *sqlPool) {
	go func() {
		_ = p.db.Close()
		sqlEvent("released", p.key.address.hostPort)
	}()
}

// wait takes one of the places of the pool's target, at its
// max_per_target, waiting within ctx for one to be free.
func (c *sqlPoolCache) wait(ctx context.Context, p *sqlPool) error {
	sem := p.target.sem
	select {
	case sem <- struct{}{}:
		return nil
	default:
	}
	c.mu.Lock()
	if !p.uncounted {
		c.limitWaits[p.key.collector]++
	}
	c.mu.Unlock()
	sqlEvent("waiting: max_per_target", p.key.address.hostPort)
	select {
	case sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		if !p.uncounted {
			c.limitFailures[p.key.collector]++
		}
		c.mu.Unlock()
		return fmt.Errorf("collector %q has request.connections.max_per_target, %d, connections to %s, and none was free before the scrape's deadline: %w; raise max_per_target, or the scrape's timeout", p.key.collector, cap(sem), p.key.address.hostPort, ctx.Err())
	}
}

// makeRoom closes idle connections of the other pools of p's target, which
// hold none of its places. It closes as many as the places taken plus those
// idle connections exceed max_per_target by, so the connection the scrape
// may make next keeps the connections open to the target within the limit.
// The places taken are read before the idle connections. A scrape gives its
// connection back before its place, so a connection on its way back is
// counted once or twice, never not at all. It may close one too many, when
// p has an idle connection the scrape takes, but it never makes one
// (sqlNoConnect). The connections are closed separately, since a driver's
// Close may wait on the network, and waited for within the scrape's
// deadline: the scrape makes no connection past it.
func (c *sqlPoolCache) makeRoom(ctx context.Context, p *sqlPool) {
	t := p.target
	c.mu.Lock()
	if len(t.pools) < 2 {
		c.mu.Unlock()
		return
	}
	others := make([]*sqlPool, 0, len(t.pools)-1)
	for q := range t.pools {
		if q != p && !q.closed {
			others = append(others, q)
		}
	}
	c.mu.Unlock()
	excess := len(t.sem) - cap(t.sem)
	for _, q := range others {
		excess += q.db.Stats().Idle
	}
	var closing sync.WaitGroup
	closes := false
	for _, q := range others {
		for excess > 0 && q.db.Stats().Idle > 0 {
			conn, err := q.db.Conn(noConnect(ctx))
			if err != nil {
				break
			}
			excess--
			closes = true
			closing.Go(func() {
				discardSQLConn(conn)
				sqlEvent("room made", q.key.address.hostPort)
			})
		}
	}
	if !closes {
		return
	}
	closed := make(chan struct{})
	go func() {
		closing.Wait()
		close(closed)
	}()
	select {
	case <-closed:
	case <-ctx.Done():
	}
}

// closeIdle closes a connection of the pool used longest ago of those that
// have one idle, for a scrape of any type that waits for a connection
// (fetch.SpareSockets), and says whether there was one.
func (c *sqlPoolCache) closeIdle() bool {
	type idler struct {
		pool *sqlPool
		last time.Time
	}
	c.mu.Lock()
	idlers := make([]idler, 0, len(c.pools))
	for _, p := range c.pools {
		idlers = append(idlers, idler{pool: p, last: p.lastUsed})
	}
	c.mu.Unlock()
	slices.SortFunc(idlers, func(a, b idler) int { return a.last.Compare(b.last) })
	for _, one := range idlers {
		if one.pool.db.Stats().Idle == 0 {
			continue
		}
		conn, err := one.pool.db.Conn(noConnect(context.Background()))
		if err != nil {
			continue
		}
		discardSQLConn(conn)
		sqlEvent("idle closed", one.pool.key.address.hostPort)
		return true
	}
	return false
}

// follow closes the pools whose collector the configuration in force no
// longer has, or has with other settings. It forgets the counts of the
// collectors it no longer has, and the connections of their pools that are
// still draining are no longer counted. A collector's settings are its own
// and those each of its static targets gives it.
func (c *sqlPoolCache) follow(collectors []model.Collector, targets []model.StaticTarget) {
	wanted := map[string]map[sqlBase]bool{}
	byName := map[string]*model.Collector{}
	for i := range collectors {
		col := &collectors[i]
		if col.Request.Type != fetch.RequestTypeSQL || sqlDriverTable[sqlRequest(col).Driver] == nil {
			continue
		}
		byName[col.Name] = col
		wanted[col.Name] = map[sqlBase]bool{sqlBaseOf(col, fetch.RequestOverrides{}): true}
	}
	for i := range targets {
		if col := byName[targets[i].Collector]; col != nil {
			wanted[col.Name][sqlBaseOf(col, fetch.TargetOverrides(&targets[i]))] = true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, p := range c.pools {
		if !wanted[key.collector][key.base] {
			c.closeLocked(p, "reload", wanted[key.collector] != nil)
		}
	}
	// A pool an earlier reload closed while scrapes were using it is no
	// longer the collector's to count once its collector is removed.
	for p := range c.draining {
		if wanted[p.key.collector] == nil {
			p.uncounted = true
			delete(c.draining, p)
		}
	}
	for _, counts := range []map[string]uint64{c.connects, c.keepaliveFailures, c.limitWaits, c.limitFailures} {
		for name := range counts {
			if wanted[name] == nil {
				delete(counts, name)
			}
		}
	}
	for name := range c.rows {
		if wanted[name] == nil {
			delete(c.rows, name)
		}
	}
}

// CloseAll closes every pool, for the exporter's shutdown, and forgets
// every count: the counts are of the exporter's life, as every other
// self-metric's, and a test's exporter is a new life.
func (c *sqlPoolCache) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pools {
		c.closeLocked(p, "shutdown", false)
	}
	for p := range c.draining {
		p.uncounted = true
	}
	c.draining = map[*sqlPool]struct{}{}
	c.connects, c.keepaliveFailures = map[string]uint64{}, map[string]uint64{}
	c.limitWaits, c.limitFailures = map[string]uint64{}, map[string]uint64{}
	c.rows = map[string]int{}
}

// CollectorConnections reports the connections a collector's pools have
// open now, those a reload closed while scrapes were using them among them,
// and how many it has made.
func (c *sqlPoolCache) collectorConnections(collector string) (open int, made uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, p := range c.pools {
		if key.collector == collector {
			open += p.db.Stats().OpenConnections
		}
	}
	for p := range c.draining {
		if p.key.collector == collector {
			open += p.db.Stats().OpenConnections
		}
	}
	return open, c.connects[collector]
}

// LimitCounts reports how many of a collector's scrapes waited at its
// max_per_target, and how many failed there or at its max_targets.
func (c *sqlPoolCache) limitCounts(collector string) (waited, failed uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.limitWaits[collector], c.limitFailures[collector]
}

// collectorPools reports what a collector's pools hold.
func (c *sqlPoolCache) collectorPools(collector string) fetch.PoolStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	var stats fetch.PoolStats
	targets := map[*sqlTarget]bool{}
	for key, p := range c.pools {
		if key.collector == collector {
			targets[p.target] = true
			stats.Idle += p.db.Stats().Idle
		}
	}
	stats.Targets = len(targets)
	stats.KeepaliveFailures = c.keepaliveFailures[collector]
	if rows, ok := c.rows[collector]; ok {
		stats.Rows = &rows
	}
	return stats
}

// sqlConnector makes the connections of a pool: the credential and TLS
// files read for each, through the pool's driver.
type sqlConnector struct {
	cache *sqlPoolCache
	pool  *sqlPool
}

func (s *sqlConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if ctx.Value(sqlNoConnect{}) != nil {
		return nil, errSQLNoIdle
	}
	p := s.pool
	spec, err := p.spec()
	if err != nil {
		return nil, fmt.Errorf("connecting to %s at %s: %w", p.driver.name, p.key.address.hostPort, err)
	}
	// Every driver's connection is one network connection. It is counted here
	// and not at its dial, as some drivers look for a *net.TCPConn and one
	// dials by itself.
	socket, err := fetch.TakeSocket(ctx, p.key.address.hostPort)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s at %s: %w", p.driver.name, p.key.address.hostPort, err)
	}
	sockets := &sqlSockets{}
	spec.dial = sockets.wrap(spec.dial)
	connect := p.driver.connect
	if made := sqlConnectHook.Get(); made != nil {
		connect = func(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error) {
			return made(ctx, p.driver.name, spec)
		}
	}
	answered := sockets.closeAfter(ctx)
	conn, err := sqlConnectRecovering(ctx, p.driver.name, connect, spec)
	answered()
	if err != nil {
		socket.Leave()
		// A login the server refused is told by its code: the message
		// may name the account and the address the exporter came from.
		return nil, fmt.Errorf("connecting to %s at %s: %w", p.driver.name, p.key.address.hostPort, p.driver.sqlServerAnswer(err))
	}
	socket.Made()
	p.keepSockets(conn, sockets)
	p.made.Add(1)
	s.cache.mu.Lock()
	if !p.uncounted {
		s.cache.connects[p.key.collector]++
	}
	s.cache.mu.Unlock()
	sqlEvent("made", p.key.address.hostPort)
	guarded := guardSQLConn(p.driver.name, conn)
	own := sqlGuardedOf(guarded)
	own.sockets, own.socket = sockets, socket
	return guarded, nil
}

func (*sqlConnector) Driver() driver.Driver { return sqlDriverStub{} }

// spec is what the pool's next connection is made with, its credential
// and TLS files read now.
func (p *sqlPool) spec() (*sqlConnectSpec, error) {
	base := &p.key.base
	password, key, err := sqlCredentials(base)
	if err != nil {
		return nil, err
	}
	address := p.key.address
	config, digest, err := sqlTLSConfig(p.driver, base, p.options, address.host)
	if err != nil {
		return nil, err
	}
	var keepalive time.Duration
	if base.conns.check == sqlCheckTCP {
		keepalive = base.conns.keepalive
	}
	return &sqlConnectSpec{
		host: address.host, port: address.port, hostPort: address.hostPort, account: address.account,
		username: base.username, password: password, privateKey: key,
		database: p.key.database, serviceName: base.serviceName,
		options: p.options, tls: config, tlsDigest: digest,
		dial:    sqlDial(base.policy, address.host, keepalive),
		appName: sqlAppName,
		limit:   base.limit,
	}, nil
}

// SQLConnectInfo is what a connection of the sql request type is made with,
// as given to a test's stand-in for the driver (UseSQLTestDriver): the
// driver's name, the target, the account, the password read from its file,
// the database, the options, and whether the connection uses TLS.
type SQLConnectInfo struct {
	Driver, Host, Port, Account, Username, Password, Database, ServiceName string
	Options                                                                map[string]string
	TLS                                                                    bool
}

// UseSQLTestDriver makes every connection of the sql request type with
// connect instead of the drivers, until the function it returns is called.
// It is for the tests of other packages, which reach a stand-in database
// through the same pools and connectors a real driver is reached through.
func UseSQLTestDriver(connect func(ctx context.Context, info SQLConnectInfo) (driver.Conn, error)) (restore func()) {
	hook := func(ctx context.Context, driverName string, spec *sqlConnectSpec) (driver.Conn, error) {
		return connect(ctx, SQLConnectInfo{
			Driver: driverName, Host: spec.host, Port: spec.port, Account: spec.account,
			Username: spec.username, Password: spec.password, Database: spec.database, ServiceName: spec.serviceName,
			Options: spec.options, TLS: spec.tls != nil,
		})
	}
	return sqlConnectHook.Set(hook)
}
