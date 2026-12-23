package sql

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"slices"
	"sync"
	"syscall"
	"time"
)

// sqlSockets is the network connections one connection of a pool dialed
// through the exporter's dialer. They let a connection whose statement's end
// outlives the scrape's deadline be closed under its driver (end), and a
// connection whose driver does not return when its context ends (closeAfter).
// A driver whose end takes no context and sets no deadline, such as
// go-sql-driver/mysql's Rollback (transaction.go, exec("ROLLBACK")), returns
// once its network connection is closed. The connections are kept as the
// dialer gives them, so a driver that inspects its connection (mysql's
// *net.TCPConn and syscall.Conn) finds what it did before. Those the driver
// closed are forgotten at its next dial.
type sqlSockets struct {
	mu     sync.Mutex
	conns  []net.Conn
	closed bool
}

var errSQLAbandoned = errors.New("the connection was closed: the driver was still waiting on it after the scrape's deadline")

// wrap is dial, its connections kept in s.
func (s *sqlSockets) wrap(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			_ = conn.Close()
			return nil, errSQLAbandoned
		}
		s.conns = append(slices.DeleteFunc(s.conns, socketClosed), conn)
		return conn, nil
	}
}

// open says one of the network connections is open.
func (s *sqlSockets) open() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.conns, func(conn net.Conn) bool { return !socketClosed(conn) })
}

// close closes the network connections, and refuses any dialed later.
func (s *sqlSockets) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, conn := range s.conns {
		_ = conn.Close()
	}
	s.conns = nil
}

// closeAfter closes the network connections sqlEndGrace after ctx ends,
// unless the stop it returns was called before. A driver may take a context
// and still wait on the server once it has ended: go-ora sends the server a
// break and then reads until the server answers it (network/session.go
// StartContext, readAll), for as long as a server that no longer answers
// stays connected. The grace leaves a server that does answer the time to,
// so the driver ends its call in its own way. s may be nil, for a connection
// whose network connections are not known.
func (s *sqlSockets) closeAfter(ctx context.Context) (stop func()) {
	if s == nil {
		return func() {}
	}
	stopped := make(chan struct{})
	unhook := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(sqlEndGrace)
		defer timer.Stop()
		select {
		case <-stopped:
		case <-timer.C:
			s.close()
		}
	})
	return sync.OnceFunc(func() {
		unhook()
		close(stopped)
	})
}

// abandoned says close closed the network connections, so the driver's
// connection is of no more use.
func (s *sqlSockets) abandoned() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// socketClosed says conn is closed: a closed network connection fails
// SyscallConn's Control. One that is no syscall.Conn is taken as open.
func socketClosed(conn net.Conn) bool {
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return true
	}
	return raw.Control(func(uintptr) {}) != nil
}

// keepSockets keeps the network connections of the pool's new connection
// dc, and forgets those of connections whose network connections are all
// closed: the connections database/sql closed.
func (p *sqlPool) keepSockets(dc any, s *sqlSockets) {
	p.socketsMu.Lock()
	defer p.socketsMu.Unlock()
	for k, kept := range p.sockets {
		if !kept.open() {
			delete(p.sockets, k)
		}
	}
	if s.open() {
		if p.sockets == nil {
			p.sockets = map[any]*sqlSockets{}
		}
		p.sockets[dc] = s
	}
}

// socketsOf is the network connections of the driver's connection dc
// (sqlConnKey), nil when none is known: a driver that dials by itself
// (vertica).
func (p *sqlPool) socketsOf(dc any) *sqlSockets {
	p.socketsMu.Lock()
	defer p.socketsMu.Unlock()
	return p.sockets[dc]
}

// sqlConnKey returns the driver's connection of a scrape's conn, by which the
// pool keeps its sockets and idle uses, or nil when Raw fails. It is read
// once, as soon as the scrape has the connection and before anything runs on
// it. Once a statement runs, database/sql may close the Conn from its own
// goroutine (when a rows' or transaction's context ends), and Conn.Raw is not
// safe against that close (sqlTx).
func sqlConnKey(conn *sql.Conn) any {
	var key any
	_ = conn.Raw(func(dc any) error {
		key = sqlDriverConn(dc)
		return nil
	})
	return key
}

// sqlIdleUse records when a scrape last had each connection of a pool, keyed
// by the driver's connection, which database/sql hands out guarded (Conn.Raw,
// sqlDriverConn). Every driver's connection is a pointer, so it stays one key
// for as long as it is open. An entry older than the idle_timeout marks the
// connection's end, so the keepalive forgets it then (prune). What
// database/sql closed leaves nothing behind for long.
type sqlIdleUse struct {
	timeout time.Duration
	mu      sync.Mutex
	used    map[any]time.Time
}

// mark records that a scrape has the driver's connection dc now
// (sqlConnKey).
func (u *sqlIdleUse) mark(dc any) {
	if dc == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.used[dc] = time.Now()
}

// expired says no scrape has had dc for the idle_timeout; one no scrape
// ever had, such as a connection the keepalive made itself, has expired.
func (u *sqlIdleUse) expired(dc any) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	used, ok := u.used[dc]
	return !ok || time.Since(used) >= u.timeout
}

// forget forgets every connection, when the pool is closed.
func (u *sqlIdleUse) forget() {
	u.mu.Lock()
	defer u.mu.Unlock()
	clear(u.used)
}

// prune forgets the connections no scrape has had for the idle_timeout.
func (u *sqlIdleUse) prune() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for dc, used := range u.used {
		if time.Since(used) >= u.timeout {
			delete(u.used, dc)
		}
	}
}
