package sql

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The live tests run the sql request type against real databases, through
// the real drivers, when a variable names one: PUE_TEST_POSTGRES,
// PUE_TEST_MYSQL and PUE_TEST_SQLSERVER give its host:port, and the same
// with _USER and _PASSWORD its account. A build with the oracle driver runs
// them against PUE_TEST_ORACLE too, with its service in
// PUE_TEST_ORACLE_SERVICE. Without the variable a database's
// test is skipped; ci.yml's sql-live job runs them against service
// containers (make test-sql-live).

// liveSQL is a database a variable names, and a collector of it.
type liveSQL struct {
	driver, prefix string
	// types is a statement returning a row of each kind of value, and
	// want the values it returns that do not change from run to run.
	types string
	want  map[string]any
	// write is a statement that writes, which a read-only run refuses,
	// with the words of the refusal; empty for a database without a
	// read-only transaction, whose statement is refused at load.
	write, refused string
	// sleep is a statement that runs for five seconds or more.
	sleep string
	// serviceName is request.service_name, for oracle.
	serviceName string
}

var liveDatabases = []liveSQL{
	{
		driver: fetch.SQLDriverPostgres, prefix: "PUE_TEST_POSTGRES",
		types: "SELECT 1::int AS i, 1.5::float8 AS f, 2.25::numeric AS d, true AS b, now() AS t, 'x'::text AS s, NULL::text AS n, time '13:45:30.5' AS tod, timetz '13:45:30+02' AS todz, 0.1::real AS r",
		want:  map[string]any{"i": 1, "f": 1.5, "d": 2.25, "b": 1, "s": "x", "tod": 49530.5, "todz": 49530.0, "r": 0.1},
		write: "CREATE TABLE pue_live_written (x int)", refused: "read-only transaction",
		sleep: "SELECT pg_sleep(5) AS slept",
	},
	{
		driver: fetch.SQLDriverMySQL, prefix: "PUE_TEST_MYSQL",
		types: "SELECT 1 AS i, 1.5e0 AS f, CAST(2.25 AS DECIMAL(5,2)) AS d, TRUE AS b, NOW() AS t, 'x' AS s, NULL AS n",
		want:  map[string]any{"i": 1, "f": 1.5, "d": 2.25, "b": 1, "s": "x"},
		write: "CREATE TABLE mysql.pue_live_written (x int)", refused: "READ ONLY transaction",
		sleep: "SELECT SLEEP(5) AS slept",
	},
	{
		driver: fetch.SQLDriverSQLServer, prefix: "PUE_TEST_SQLSERVER",
		types: "SELECT CAST(1 AS int) AS i, CAST(1.5 AS float) AS f, CAST(2.25 AS decimal(5,2)) AS d, CAST(1 AS bit) AS b, SYSDATETIMEOFFSET() AS t, N'x' AS s, NULL AS n, CAST(0.1 AS real) AS r, CAST('6F9619FF-8B86-D011-B42D-00C04FC964FF' AS uniqueidentifier) AS u",
		want:  map[string]any{"i": 1, "f": 1.5, "d": 2.25, "b": 1, "s": "x", "r": 0.1, "u": "6F9619FF-8B86-D011-B42D-00C04FC964FF"},
		sleep: "WITH n AS (SELECT 1 AS i UNION ALL SELECT i + 1 FROM n WHERE i < 2000000000) SELECT MAX(i) AS slept FROM n OPTION (MAXRECURSION 0)",
	},
}

// Against each database a variable names: a statement's values arrive as
// the transforms read them, NULL as a column left out and the time near
// now; a connection the server ended is made again; a statement that writes is refused where the database has a
// read-only transaction; and a statement running past the scrape's
// deadline is ended at it.
func TestLiveSQL(t *testing.T) {
	for _, db := range liveDatabases {
		t.Run(db.driver, func(t *testing.T) {
			target := os.Getenv(db.prefix)
			if target == "" {
				t.Skipf("%s names no %s database", db.prefix, db.driver)
			}
			sqlPools.closeAll()
			t.Cleanup(sqlPools.closeAll)
			passwordFile := testutil.WriteIn(t, t.TempDir(), "password", os.Getenv(db.prefix+"_PASSWORD")+"\n")
			collector := func(statement string) *model.Collector {
				c := &model.Collector{Name: "live", Request: model.RequestConfig{Type: fetch.RequestTypeSQL, Username: os.Getenv(db.prefix + "_USER"), PasswordFile: passwordFile, Own: SQLConfig{Driver: db.driver, Statement: statement, ServiceName: db.serviceName}}}
				if err := fetch.ValidateRequest(c); err != nil {
					t.Fatal(err)
				}
				return c
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			resp, err := fetch.FetchCollector(ctx, target, collector(db.types), fetch.RequestOverrides{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(resp.Rows) != 1 {
				t.Fatalf("%d rows", len(resp.Rows))
			}
			row := resp.Rows[0].(map[string]any)
			for column, want := range db.want {
				if row[column] != want {
					t.Errorf("column %s is %#v, want %#v", column, row[column], want)
				}
			}
			if _, null := row["n"]; null {
				t.Errorf("the NULL column is in the row: %v", row)
			}
			if seconds, ok := row["t"].(float64); !ok || time.Since(time.Unix(int64(seconds), 0)).Abs() > time.Hour {
				t.Errorf("the time is %#v", row["t"])
			}
			// However the server ends its connection, the next scrape
			// makes another.
			fetchtest.CheckReopens(t, fetchtest.NewRelay(t, target), fetchtest.Kept{Collector: collector(db.types), Target: func(addr string) string { return addr }})
			if db.write != "" {
				_, err := fetch.FetchCollector(ctx, target, collector(db.write), fetch.RequestOverrides{}, nil)
				if err == nil || !strings.Contains(err.Error(), db.refused) {
					t.Errorf("the statement that writes: %v, want a refusal of %q", err, db.refused)
				}
			}
			start := time.Now()
			_, err = fetch.FetchCollector(ctx, target, collector(db.sleep), fetch.RequestOverrides{Timeout: time.Second}, nil)
			if err == nil || !strings.Contains(err.Error(), "the scrape's deadline came first") || time.Since(start) > 4*time.Second {
				t.Errorf("the sleep: %v after %s", err, time.Since(start))
			}
		})
	}
}
