package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// sqlResult is what a statement returned: its rows as the transforms read
// them, its columns, and the rows written as JSON. For several statements
// (request.statements), named holds each one's rows by its name, and rows
// and columns are nil.
type sqlResult struct {
	rows    []any
	columns []string
	// types are the columns' types, as the driver names them.
	types []string
	shown []byte
	named map[string]any
	// size is what the response limit counts of the rows, with those of
	// the statements before (readSQLRows).
	size int64
}

// query runs c's statements, runs, on a connection of the pool of key, in
// order, within ctx.
func (c *sqlPoolCache) query(ctx context.Context, key sqlPoolKey, col *model.Collector, runs []sqlRun) (*sqlResult, error) {
	first := runs[0]
	begun := time.Now()
	p, err := c.acquire(key, sqlRequest(col).Options)
	if err != nil {
		traceUnsentSQL(ctx, key, first, begun, err)
		return nil, err
	}
	sem := p.target.sem
	if sem != nil {
		if err := c.wait(ctx, p); err != nil {
			c.release(p)
			traceUnsentSQL(ctx, key, first, begun, err)
			return nil, err
		}
		c.makeRoom(ctx, p)
	}
	// giveUp gives back the scrape's place and its use of the pool, once its
	// connection is back in the pool or closed.
	giveUp := func() {
		if sem != nil {
			<-sem
		}
		c.release(p)
	}
	// A connection kept idle may have been ended by the server meanwhile, and
	// not every driver finds that out before its first statement. For example,
	// a PostgreSQL server that ends an idle session (idle_session_timeout, an
	// administrator's pg_terminate_backend) leaves its last words on the
	// socket. pgx takes the connection for alive and reads them as the answer to
	// BEGIN. The transaction that could not begin has run nothing, so the scrape
	// closes that connection and takes another, a new one once the idle ones
	// are used up, rather than fail for a connection it only found.
	for attempt := 0; ; attempt++ {
		before := p.made.Load()
		// A connection made for the scrape is timed: its lookup, its
		// connection, and the driver's TLS handshake and login after it,
		// which the first statement sent on it begins with.
		connCtx, timing := fetch.WithConnTiming(ctx)
		conn, err := p.db.Conn(connCtx)
		timing.HandshakeSinceConnect("handshake")
		fetch.TraceNextPhases(ctx, timing.Phases())
		if err != nil {
			giveUp()
			err = sqlDeadline(ctx, "connecting", err)
			traceUnsentSQL(ctx, key, first, begun, err)
			return nil, err
		}
		dc := sqlConnKey(conn)
		sockets := p.socketsOf(dc)
		answered := sockets.closeAfter(ctx)
		if p.idle != nil {
			p.idle.mark(dc)
		}
		reused := p.made.Load() == before
		var result *sqlResult
		var finish func()
		var began bool
		if first.name == "" {
			traceSQL(ctx, key, first, reused)
			result, finish, err = p.statement(ctx, conn, col, first, 0)
			began = !sqlBeginFailed(err)
		} else {
			var failed int
			result, finish, failed, err = p.statements(ctx, key, conn, col, runs, reused)
			began = failed != 0 || !sqlBeginFailed(err)
		}
		if err != nil && !began && reused && attempt < sqlStaleConnRetries && ctx.Err() == nil {
			finish()
			answered()
			if p.idle != nil {
				p.idle.mark(dc)
			}
			discardSQLConn(conn)
			sqlEvent("stale connection", p.key.address.hostPort)
			continue
		}
		answered()
		c.end(ctx, p, conn, dc, sockets, finish, giveUp)
		if err != nil {
			return nil, err
		}
		if first.name == "" {
			c.countRows(p, col, len(result.rows))
		}
		return result, nil
	}
}

// sqlStaleConnRetries is how many connections taken from the pool's idle
// ones a scrape gives up, each ended by the server while it was kept,
// before it fails with what the next says.
const sqlStaleConnRetries = 2

// sqlBeginFailed says err is the failure of a transaction to begin, before
// anything of the statement was sent.
func sqlBeginFailed(err error) bool {
	var step *sqlStepError
	return errors.As(err, &step) && strings.HasPrefix(step.step, "beginning ")
}

// countRows keeps the rows a scrape of col returned, for
// http_exporter_sql_rows.
func (c *sqlPoolCache) countRows(p *sqlPool, col *model.Collector, n int) {
	c.mu.Lock()
	if !p.uncounted {
		c.rows[col.Name] = n
	}
	c.mu.Unlock()
}

// statements runs runs, request.statements, in order on conn, within ctx.
// Each runs as a collector's single statement is run, and its own
// transaction ends before the next begins. finish ends the last one, and
// query bounds that by the scrape's deadline (end). The response limit
// bounds the rows of all of them together, as max_rows bounds each. The first
// that fails fails the scrape, naming it. A statement's end that outlasts the
// scrape's deadline fails the scrape too. finish then waits for it; end
// bounds that wait and abandons the connection after it. failed is the
// position of the failed statement in runs.
func (p *sqlPool) statements(ctx context.Context, key sqlPoolKey, conn *sql.Conn, col *model.Collector, runs []sqlRun, reused bool) (result *sqlResult, finish func(), failed int, err error) {
	named := make(map[string]any, len(runs))
	var used int64
	total := 0
	finish = func() {}
	for i, run := range runs {
		traceSQL(ctx, key, run, reused || i > 0)
		one, end, err := p.statement(ctx, conn, col, run, used)
		if err != nil {
			return nil, end, i, fmt.Errorf("request.statements[%d], %s: %w", i, run.name, err)
		}
		named[run.name] = one.rows
		total += len(one.rows)
		used = one.size
		if i == len(runs)-1 {
			finish = end
			break
		}
		// The next runs on the same connection, after this one's
		// transaction has ended.
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			end()
		}()
		select {
		case <-ended:
		case <-ctx.Done():
			return nil, func() { <-ended }, i, p.sqlDeadline(ctx, "ending the statement "+run.name, ctx.Err())
		}
	}
	shown := make(map[string]any, len(named))
	for name, rows := range named {
		shown[name] = sqlShownRows(rows.([]any))
	}
	body, err := json.Marshal(shown)
	if err != nil {
		return nil, finish, len(runs), err
	}
	sqlPools.countRows(p, col, total)
	return &sqlResult{shown: body, named: named}, finish, 0, nil
}

// statement runs run on conn, within ctx, and reads its rows. Together with
// the bytes used by the statements before it, the rows are held to the
// response limit. finish ends it, and query bounds that by the scrape's
// deadline (end).
func (p *sqlPool) statement(ctx context.Context, conn *sql.Conn, col *model.Collector, run sqlRun, used int64) (result *sqlResult, finish func(), err error) {
	var timeout time.Duration
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	}
	// The statement has its own context, which ends it when its rows are not
	// all read. With mysql and pgx, closing the rows of a statement still
	// running reads the rest of them (mysqlRows.Close, pgconn's
	// ResultReader.Close), up to the scrape's deadline. There, the driver
	// abandons a statement whose context has ended and closes its connection
	// with it.
	stmtCtx, stop := context.WithCancel(ctx)
	rows, done, err := p.driver.run(stmtCtx, conn, run.statement, run.args, timeout)
	if err != nil {
		err = p.driver.sqlServerAnswer(p.driver.placed(run, err))
		err = p.sqlMessageLimit(col, err)
		err = p.sqlDeadline(ctx, "running the statement", err)
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, stop, err
	}
	finish = func() { done(); stop() }
	result, err = readSQLRows(rows, p.driver.value, sqlMaxRows(col), fetch.ResponseLimit(col), used)
	if err == nil && p.driver.settle != nil {
		var changed bool
		if changed, err = p.driver.settle(stmtCtx, conn, result); err == nil && changed {
			result.shown, err = json.Marshal(sqlShownRows(result.rows))
		}
	}
	if err != nil {
		// Ended before done closes the rows.
		stop()
		err = p.driver.sqlServerAnswer(p.driver.placed(run, err))
		err = p.sqlMessageLimit(col, err)
		err = p.sqlDeadline(ctx, "reading the rows", err)
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, finish, err
	}
	fetch.TraceOutcome(ctx, fmt.Sprintf("returned %d row%s of the columns %s", len(result.rows), model.Plural(len(result.rows)), strings.Join(result.columns, ", ")))
	// The counts alone: the columns' names are the statement's, and the
	// rows the database's.
	fetch.TraceFacts(ctx, fetch.IntFact("db.response.returned_rows", len(result.rows)), fetch.IntFact("sql.columns", len(result.columns)))
	return result, finish, nil
}

// sqlMessageLimit rewords err in terms of the response limit when err is the
// driver's refusal of a server message larger than the limit allows
// (sqlDriver.messageTooLarge). That is a row too large for the limit,
// refused before it is read.
func (p *sqlPool) sqlMessageLimit(col *model.Collector, err error) error {
	if p.driver.messageTooLarge == nil || !p.driver.messageTooLarge(err) {
		return err
	}
	return model.MarkError(model.Errorf("the server sent a message larger than the response limit of %d bytes and the %d bytes the protocol is allowed beside it, as a row too large for the limit is; return smaller values, or raise limits.max_response_bytes: %w",
		model.Size(fetch.ResponseLimit(col)), sqlMessageSlack, err), model.ErrLimitExceeded)
}

// sqlEndGrace is how long the end of a statement is waited for when the
// scrape's deadline has passed by the time it begins.
const sqlEndGrace = 100 * time.Millisecond

// end ends a scrape's statement with finish (closing its rows and rolling its
// transaction back), gives its connection back, and then gives up its place
// and its use of the pool with giveUp. The statement's end is bounded by the
// scrape's deadline, or by sqlEndGrace when that has passed already. A
// driver whose end takes no context and sets no deadline
// (go-sql-driver/mysql's Rollback, transaction.go) would otherwise hold the
// scrape for as long as the server does not answer. When the bound comes
// first, the scrape goes on with the rows it read or its failure, and the
// connection's network connections are closed (sqlSockets), which ends the
// driver's wait. The connection is then closed, never given back. The place
// and the pool are given up only after that, so a connection still open
// holds its place at max_per_target. A connection whose network connections
// are unknown, of a driver that dials by itself (vertica), holds its place
// until the driver returns. A connection whose network connections were
// closed while its statement ran (closeAfter) is closed as well. dc is the
// driver's connection (sqlConnKey) and sockets its network connections: conn
// itself is not touched until finish has returned, when nothing but the
// scrape closes it.
func (c *sqlPoolCache) end(ctx context.Context, p *sqlPool, conn *sql.Conn, dc any, sockets *sqlSockets, finish, giveUp func()) {
	sqlEvent("ending", p.key.address.hostPort)
	rest := func(abandoned bool) {
		if p.idle != nil {
			p.idle.mark(dc)
		}
		if abandoned || sockets.abandoned() {
			discardSQLConn(conn)
		} else {
			c.giveBack(p, conn)
		}
		giveUp()
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		finish()
		rest(false)
		return
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		finish()
	}()
	timer := time.NewTimer(max(time.Until(deadline), sqlEndGrace))
	defer timer.Stop()
	select {
	case <-ended:
		rest(false)
		return
	case <-timer.C:
	}
	select {
	case <-ended:
		rest(false)
		return
	default:
	}
	if sockets != nil {
		sockets.close()
	}
	sqlEvent("end abandoned", p.key.address.hostPort)
	go func() {
		<-ended
		rest(true)
	}()
}

// discardSQLConn closes conn instead of giving it back to its pool:
// database/sql closes a connection the function given Raw fails with
// driver.ErrBadConn.
func discardSQLConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

// giveBack gives a connection back to its pool to be kept idle, or closes it
// when its target's pools already keep max_idle_per_target idle. The limit
// applies to the target, across its pools, while database/sql holds each
// pool to it alone (SetMaxIdleConns), which is enough for a target with one
// pool. The idle connections are counted and the connection is given back
// under the target's giving lock, so a connection given back in the meantime
// is counted neither twice nor not at all. A connection to close is closed
// after the lock, since a driver's Close may wait on the network. A
// connection of a closed pool is closed: the pool's idle connections are
// closed separately (closeLocked), and one given back before that would
// otherwise be kept and taken by a scrape still waiting on the pool.
func (c *sqlPoolCache) giveBack(p *sqlPool, conn *sql.Conn) {
	t := p.target
	limit := t.key.conns.maxIdle
	c.mu.Lock()
	closed, single := p.closed, t.open < 2
	var pools []*sqlPool
	if !closed && !single && limit > 0 {
		pools = make([]*sqlPool, 0, len(t.pools))
		for q := range t.pools {
			if !q.closed {
				pools = append(pools, q)
			}
		}
	}
	c.mu.Unlock()
	switch {
	case closed:
		discardSQLConn(conn)
		return
	case single || limit <= 0:
		_ = conn.Close()
		return
	}
	t.giving.Lock()
	idle := 0
	for _, q := range pools {
		idle += q.db.Stats().Idle
	}
	keep := idle < limit
	if keep {
		_ = conn.Close()
	}
	t.giving.Unlock()
	if !keep {
		discardSQLConn(conn)
	}
}

// sqlDeadline says of a failure that the scrape's deadline came first, when
// it did: a driver reports a cancelled statement in words of its own. An
// error that begins with doing, as the connector's, says it once.
func sqlDeadline(ctx context.Context, doing string, err error) error {
	if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
		return fmt.Errorf("%s: the scrape's deadline came first (%w): %w", doing, ctx.Err(), err)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%s: the scrape's deadline came first: %w", doing, err)
	}
	if strings.HasPrefix(err.Error(), doing+" ") {
		return err
	}
	return fmt.Errorf("%s: %w", doing, err)
}

// sqlDeadline is the package's sqlDeadline, which also says the deadline came
// first when the server reports that it ended the statement at the time
// limit the driver set, the scrape's time left. The server's clock may end
// the statement a moment before the scrape's context ends.
func (p *sqlPool) sqlDeadline(ctx context.Context, doing string, err error) error {
	if ctx.Err() == nil && p.driver.timedOut != nil && p.driver.timedOut(err) {
		return fmt.Errorf("%s: the scrape's deadline came first (%w): %w", doing, context.DeadlineExceeded, err)
	}
	return sqlDeadline(ctx, doing, err)
}

// traceSQL records a statement in a debug probe's request section: the
// driver, server and database as the url label shows them, the account,
// the database with its placeholders filled, whether the connection was
// kept from an earlier scrape, and how many values were bound. Neither the
// values, which come from the probe, nor a credential is shown.
func traceSQL(ctx context.Context, key sqlPoolKey, run sqlRun, reused bool) {
	url, header := tracedSQL(key, run, reused)
	fetch.TraceRequest(ctx, sqlMethod, url, header, "", false)
	fetch.TraceFacts(ctx, fetch.BoolFact("sql.connection.reused", reused))
}

// traceUnsentSQL records, as traceSQL does, a statement that never ran for
// want of a connection, which failed with err: it takes the time since begun,
// spent on trying.
func traceUnsentSQL(ctx context.Context, key sqlPoolKey, run sqlRun, begun time.Time, err error) {
	url, header := tracedSQL(key, run, false)
	fetch.TraceUnsent(ctx, sqlMethod, url, header, begun, "error: "+err.Error(), nil, 0)
}

// tracedSQL is the address and the headers a statement is recorded with.
func tracedSQL(key sqlPoolKey, run sqlRun, reused bool) (url string, header http.Header) {
	connection := "new"
	if reused {
		connection = "reused"
	}
	database := key.database
	if sqlDriverTable[key.base.driver].serviceName {
		database = key.base.serviceName
	}
	header = http.Header{
		"Sql-Driver":     {key.base.driver},
		"Sql-User":       {key.base.username},
		"Sql-Database":   {database},
		"Sql-Connection": {connection},
		"Sql-Args":       {strconv.Itoa(len(run.args))},
	}
	if run.name != "" {
		header["Sql-Statement"] = []string{run.name}
	}
	return fetch.PathURL(key.base.driver, key.address.hostPort, "/"+database), header
}
