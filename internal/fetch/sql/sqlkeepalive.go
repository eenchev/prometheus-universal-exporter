package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"
)

// keepalive pings the idle connections of the pool every interval, until
// the pool is closed. It forgets the connections no scrape has had for the
// idle_timeout at each interval, whether it pings or not, and all of them
// when the pool is closed.
func (c *sqlPoolCache) keepalive(p *sqlPool, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stop:
			if p.idle != nil {
				p.idle.forget()
			}
			return
		case <-ticker.C:
		}
		if p.idle != nil {
			p.idle.prune()
		}
		if p.db.Stats().Idle == 0 {
			continue
		}
		round := keepaliveOnce(c, p, interval)
		if round.skipped {
			sqlEvent("keepalive skipped", p.key.address.hostPort)
			continue
		}
		for range round.closed {
			sqlEvent("idle closed", p.key.address.hostPort)
		}
		if round.failed > 0 {
			c.mu.Lock()
			if !p.closed {
				c.keepaliveFailures[p.key.collector] += uint64(round.failed)
			}
			c.mu.Unlock()
		}
		for range round.failed {
			sqlEvent("keepalive failed", p.key.address.hostPort)
		}
		for range round.pinged {
			sqlEvent("keepalive", p.key.address.hostPort)
		}
	}
}

// sqlKeepaliveRound is what one keepalive round did: how many connections it
// pinged, how many pings failed, how many connections it closed for their
// idle_timeout, and whether it was skipped, taking no connection.
type sqlKeepaliveRound struct {
	pinged, failed, closed int
	skipped                bool
}

// keepaliveOnce pings every idle connection of the pool, within interval.
// database/sql hands out the connection given back last first, so the round
// takes all the idle connections before it gives any back. Each is held with
// one of the target's places at max_per_target, taken without waiting, as
// many as there are places free. The connections are pinged at once, so one
// that does not answer takes none of the others' interval. They are given
// back as a scrape's are (giveBack). The round is skipped when it takes none:
// no place is free, no idle connection is left by the time it takes one,
// since it makes none, or its interval is over before it takes one. A
// connection the driver finds broken as it is taken, as pgx does with a ping
// of its own and the MySQL driver by reading its socket, counts as a failed
// ping: the round finds none of those drivers' broken connections otherwise.
func keepaliveOnce(c *sqlPoolCache, p *sqlPool, interval time.Duration) (round sqlKeepaliveRound) {
	ctx, cancel := context.WithTimeout(noConnect(context.Background()), interval)
	defer cancel()
	// broken is the idle connections the driver found broken as the round
	// took them, which database/sql closed without handing them over.
	broken := 0
	ctx = context.WithValue(ctx, sqlBrokenIdle{}, &broken)
	sem := p.target.sem
	var conns []*sql.Conn
	defer func() {
		for _, conn := range conns {
			c.giveBack(p, conn)
			if sem != nil {
				<-sem
			}
		}
	}()
take:
	for n := p.db.Stats().Idle; len(conns) < n; {
		if sem != nil {
			select {
			case sem <- struct{}{}:
			default:
				break take
			}
		}
		conn, err := p.db.Conn(ctx)
		if err != nil {
			if sem != nil {
				<-sem
			}
			// No idle connection left is no failure, and neither is the
			// round's own time running out before it took one, as on a busy
			// process: either way the database was not asked anything.
			if !errors.Is(err, errSQLNoIdle) && ctx.Err() == nil {
				round.failed++
			}
			break
		}
		conns = append(conns, conn)
	}
	round.failed += broken
	if len(conns) == 0 {
		round.skipped = round.failed == 0
		return round
	}
	closed := make([]bool, len(conns))
	errs := make([]error, len(conns))
	var pings sync.WaitGroup
	for i, conn := range conns {
		pings.Go(func() { closed[i], errs[i] = pingConn(ctx, p, conn) })
	}
	pings.Wait()
	for i := range conns {
		switch {
		case closed[i]:
			round.closed++
		case errs[i] != nil:
			round.failed++
		default:
			round.pinged++
		}
	}
	return round
}

// pingConn is the keepalive's ping of one connection. With an idle_timeout
// it closes the connection instead, saying so, when no scrape has had it for
// the idle_timeout, so that the ping does not keep it. database/sql discards
// a connection whose ping, or the function given Conn.Raw, fails with
// driver.ErrBadConn.
func pingConn(ctx context.Context, p *sqlPool, conn *sql.Conn) (closed bool, err error) {
	err = conn.Raw(func(dc any) (err error) {
		// The ping runs the driver in a goroutine of the keepalive, where a panic
		// of the driver would end the process. Instead it becomes a failed ping,
		// and the connection is discarded. It is recovered here, inside Raw, so
		// that database/sql still unlocks the connection.
		defer func() {
			if r := recover(); r != nil {
				err = errors.Join(sqlDriverPanic(p.driver.name, r), driver.ErrBadConn)
			}
		}()
		dc = sqlDriverConn(dc)
		if p.idle != nil && p.idle.expired(dc) {
			closed = true
			return driver.ErrBadConn
		}
		if pinger, ok := dc.(driver.Pinger); ok {
			sockets := p.socketsOf(dc)
			answered := sockets.closeAfter(ctx)
			err := pinger.Ping(ctx)
			answered()
			if sockets.abandoned() {
				return errors.Join(err, driver.ErrBadConn)
			}
			return err
		}
		return nil
	})
	if closed {
		return true, nil
	}
	return false, err
}
