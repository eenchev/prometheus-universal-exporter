package sql

import (
	"context"
	"database/sql/driver"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/sqltest"
)

// A MySQL TIMESTAMP is an instant, which the server writes by the clock of
// its own time zone. On a server whose zone is not UTC the server is asked
// what the clock's hours are, each once, in summer and in winter, and the
// column is that instant; a DATETIME, which has no zone, is left as it
// reads. A server in UTC, or one that does not tell its zone, is asked
// nothing.
func TestAMySQLTimestampIsItsInstantWhateverTheServersTimeZone(t *testing.T) {
	const statement = "SELECT made, planned FROM jobs"
	winter := time.Date(2026, 12, 31, 13, 23, 45, 500000000, time.UTC)
	summer := time.Date(2026, 7, 1, 12, 30, 15, 0, time.UTC)
	ask := "SELECT UNIX_TIMESTAMP('2026-07-01 12:00:00'), UNIX_TIMESTAMP('2026-12-31 13:00:00')"
	seconds := func(at time.Time) float64 { return float64(at.UnixNano()) / 1e9 }
	server := func(zone, system any) sqltest.Result {
		return sqltest.Result{Columns: []string{"v", "z", "s", "l"}, Rows: [][]driver.Value{{"8.4.0", zone, system, mysqlNoSelectLimit}}}
	}
	for name, tc := range map[string]struct {
		server         sqltest.Result
		winter, summer time.Duration
	}{
		"the system's zone":                  {server("SYSTEM", "EET"), 2 * time.Hour, 3 * time.Hour},
		"a zone by name":                     {server("Europe/Sofia", "UTC"), 2 * time.Hour, 3 * time.Hour},
		"UTC":                                {server("SYSTEM", "UTC"), 0, 0},
		"an offset of none":                  {server("+00:00", "EET"), 0, 0},
		"no zone told":                       {server(nil, nil), 0, 0},
		"a server that refuses the question": {sqltest.Result{Err: &mysql.MySQLError{Number: 1193}}, 0, 0},
	} {
		f := newSQLFixture(t)
		f.db.Results[sqltest.VersionQuery] = tc.server
		f.db.Results["SELECT VERSION()"] = sqltest.Result{Columns: []string{"v"}, Rows: [][]driver.Value{{"8.4.0"}}}
		f.db.Results[statement] = sqltest.Result{Columns: []string{"made", "planned"}, Types: []string{"TIMESTAMP", "DATETIME"},
			Rows: [][]driver.Value{{winter, winter}, {summer, summer}, {winter.Add(time.Minute), nil}, {nil, nil}}}
		f.db.Results[ask] = sqltest.Result{Columns: []string{"a", "b"},
			Rows: [][]driver.Value{{summer.Truncate(time.Hour).Add(-tc.summer).Unix(), winter.Truncate(time.Hour).Add(-tc.winter).Unix()}}}
		c := f.collector(t, "db", fetch.SQLDriverMySQL, statement)
		resp, err := fetch.FetchCollector(context.Background(), "db.example", c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for i, want := range []map[string]any{
			{"made": seconds(winter.Add(-tc.winter)), "planned": seconds(winter)},
			{"made": seconds(summer.Add(-tc.summer)), "planned": seconds(summer)},
			{"made": seconds(winter.Add(time.Minute - tc.winter))},
			{},
		} {
			row := resp.Rows[i].(map[string]any)
			if row["made"] != want["made"] || row["planned"] != want["planned"] {
				t.Errorf("%s: row %d is %v, want %v", name, i, row, want)
			}
		}
		asked := slices.ContainsFunc(f.db.Queries(), func(q sqltest.Query) bool { return strings.HasPrefix(q.Statement, "SELECT UNIX_TIMESTAMP") })
		if asked != (tc.winter != 0) {
			t.Errorf("%s: asked for its time zone: %v", name, asked)
		}
		sqlPools.closeAll()
	}
}

// A server that cuts every SELECT at a number of rows (sql_select_limit) is
// told not to on the exporter's connection, once: max_rows is what bounds
// the rows, and it says so.
func TestAMySQLServersSelectLimitDoesNotCutTheRows(t *testing.T) {
	f := newSQLFixture(t)
	f.db.Results[sqltest.VersionQuery] = sqltest.Result{Columns: []string{"v", "z", "s", "l"}, Rows: [][]driver.Value{{"8.4.0", "SYSTEM", "UTC", "2"}}}
	f.db.Results["SELECT 1 AS one"] = sqltest.Result{Columns: []string{"one"}, Rows: [][]driver.Value{{int64(1)}}}
	c := f.collector(t, "db", fetch.SQLDriverMySQL, "SELECT 1 AS one")
	for range 2 {
		if _, err := fetch.FetchCollector(context.Background(), "db.example", c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err != nil {
			t.Fatal(err)
		}
	}
	times := 0
	for _, s := range f.db.Executed() {
		if s == "SET SESSION sql_select_limit = "+mysqlNoSelectLimit {
			times++
		}
	}
	if times != 1 {
		t.Errorf("ran %q, want the limit taken off once", f.db.Executed())
	}
}
