package sql

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// silentServer is the host:port of a server that takes connections and
// never answers anything, until the test ends.
func silentServer(t *testing.T) string {
	t.Helper()
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var accepted []net.Conn
	t.Cleanup(func() {
		_ = server.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range accepted {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			conn, err := server.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, conn)
			mu.Unlock()
		}
	}()
	return server.Addr().String()
}

// sqlWaiter is a driver's connection that waits for the server's answer in
// one of its calls, whatever its context says, as go-ora does after it has
// sent the server a break: only the end of its network connection ends the
// call. It resets its session and is always valid, so that database/sql
// alone would keep it.
type sqlWaiter struct {
	nc     net.Conn
	in     string
	closed *atomic.Int64
}

func (w *sqlWaiter) call(name string) error {
	if w.in != name {
		return nil
	}
	_, err := w.nc.Read(make([]byte, 1))
	return err
}

func (w *sqlWaiter) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (w *sqlWaiter) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }
func (w *sqlWaiter) ResetSession(context.Context) error  { return nil }
func (w *sqlWaiter) IsValid() bool                       { return true }
func (w *sqlWaiter) Ping(context.Context) error          { return w.call("ping") }
func (w *sqlWaiter) Commit() error                       { return nil }
func (w *sqlWaiter) Rollback() error                     { return nil }

func (w *sqlWaiter) Close() error {
	_ = w.call("close")
	w.closed.Add(1)
	return w.nc.Close()
}

func (w *sqlWaiter) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return w, w.call("begin")
}

func (w *sqlWaiter) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), w.call("setup")
}

func (w *sqlWaiter) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &sqlWaiterRows{w: w}, w.call("query")
}

type sqlWaiterRows struct {
	w    *sqlWaiter
	read bool
}

func (*sqlWaiterRows) Columns() []string { return []string{"v"} }
func (*sqlWaiterRows) Close() error      { return nil }

func (r *sqlWaiterRows) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = int64(1)
	return r.w.call("rows")
}

// waitingDriver makes every connection an sqlWaiter that waits in the call
// named, and counts those made and closed.
func waitingDriver(t *testing.T, in string) (made, closed *atomic.Int64) {
	t.Helper()
	made, closed = new(atomic.Int64), new(atomic.Int64)
	hook := func(ctx context.Context, _ string, spec *sqlConnectSpec) (driver.Conn, error) {
		nc, err := spec.dial(ctx, "tcp", spec.hostPort)
		if err != nil {
			return nil, err
		}
		w := &sqlWaiter{nc: nc, in: in, closed: closed}
		if err := w.call("connect"); err != nil {
			return nil, err
		}
		made.Add(1)
		return w, nil
	}
	sqlConnectHook.Store(&hook)
	return made, closed
}

// Whatever call a driver waits in for a server that no longer answers, not
// heeding its context, the scrape ends at its deadline, saying so, and its
// connection is closed rather than kept.
func TestADriverThatWaitsPastItsContextDoesNotHoldTheSQLScrape(t *testing.T) {
	for _, in := range []string{"connect", "begin", "setup", "query", "rows"} {
		t.Run(in, func(t *testing.T) {
			f := newSQLFixture(t)
			made, closed := waitingDriver(t, in)
			c := f.collector(t, "db", fetch.SQLDriverPostgres, "q")
			returned := make(chan struct{})
			var err error
			target := silentServer(t)
			go func() {
				defer close(returned)
				_, err = fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{Timeout: 50 * time.Millisecond}, nil)
			}()
			awaitSQL(t, "the scrape's return at its deadline", returned)
			if err == nil || !strings.Contains(err.Error(), "the scrape's deadline came first") {
				t.Errorf("%v, want the scrape's deadline", err)
			}
			testutil.WaitFor(t, "the connection to be closed", func() bool { return closed.Load() == made.Load() })
		})
	}
}

// A driver's Close that waits for a server that no longer answers ends too,
// and holds neither the scrape nor the connection's place for good.
func TestADriversCloseThatWaitsEnds(t *testing.T) {
	f := newSQLFixture(t)
	_, closed := waitingDriver(t, "close")
	none := 0
	c := f.collector(t, "db", fetch.SQLDriverPostgres, "q", func(r *model.RequestConfig) {
		r.Connections = &model.Connections{MaxIdlePerTarget: &none}
	})
	returned := make(chan struct{})
	var err error
	target := silentServer(t)
	go func() {
		defer close(returned)
		_, err = fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{Timeout: 10 * time.Second}, nil)
	}()
	awaitSQL(t, "the scrape's return", returned)
	if err != nil {
		t.Error(err)
	}
	testutil.WaitFor(t, "the connection to be closed", func() bool { return closed.Load() == 1 })
}

// A keepalive's ping that waits past its interval fails, and its connection
// is closed, so the next scrape makes another.
func TestAPingThatWaitsPastItsContextEndsAndClosesTheConnection(t *testing.T) {
	f := newSQLFixture(t)
	events := watchSQLEvents(t)
	_, closed := waitingDriver(t, "ping")
	interval := model.Duration(time.Second)
	c := f.collector(t, "db", fetch.SQLDriverPostgres, "q", func(r *model.RequestConfig) {
		r.Connections = &model.Connections{Keepalive: &model.SQLKeepalive{Interval: &interval, Check: sqlCheckPing}}
	})
	if _, err := fetch.FetchCollector(context.Background(), silentServer(t), c, fetch.RequestOverrides{Timeout: 10 * time.Second}, nil); err != nil {
		t.Fatal(err)
	}
	events.await(t, "keepalive failed", 1)
	testutil.WaitFor(t, "the connection to be closed", func() bool { return closed.Load() >= 1 })
}
