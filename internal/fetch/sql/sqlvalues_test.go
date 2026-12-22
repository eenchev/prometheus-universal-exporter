package sql

import (
	"context"
	"database/sql/driver"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/sqltest"
)

// readDriverValue reads a value as readSQLRows does: by the driver's own
// reading first.
func readDriverValue(driverName string, v any, dbType string) (value any, present bool, err error) {
	if own := sqlDriverTable[driverName].value; own != nil {
		if v, err = own(v, dbType); err != nil {
			return nil, false, err
		}
	}
	value, present, _, err = sqlValue(v, dbType)
	return value, present, err
}

// A value a driver gives in a form of its own reads as the database writes
// it: a 32-bit float widened to 64 bits as the 32-bit float, a MySQL BIT as
// its number, a MySQL zero date as no date, and SQL Server's
// UNIQUEIDENTIFIER, whose first three groups are stored lowest byte first,
// as its text. A 64-bit float and any other bytes stay as they are.
func TestSQLValuesADriverGivesInItsOwnFormReadAsTheDatabaseWritesThem(t *testing.T) {
	widened := float64(float32(0.1))
	guid := []byte{0xff, 0x19, 0x96, 0x6f, 0x86, 0x8b, 0x11, 0xd0, 0xb4, 0x2d, 0x00, 0xc0, 0x4f, 0xc9, 0x64, 0xff}
	for _, tc := range []struct {
		driver string
		value  any
		dbType string
		want   any
	}{
		{fetch.SQLDriverPostgres, widened, "FLOAT4", 0.1},
		{fetch.SQLDriverPostgres, float64(float32(1e30)), "FLOAT4", 1e30},
		{fetch.SQLDriverPostgres, math.Inf(-1), "FLOAT4", math.Inf(-1)},
		{fetch.SQLDriverPostgres, widened, "FLOAT8", widened},
		{fetch.SQLDriverMySQL, float32(0.1), "FLOAT", 0.1},
		{fetch.SQLDriverMySQL, float32(-2.5), "FLOAT", -2.5},
		{fetch.SQLDriverMySQL, 0.1, "DOUBLE", 0.1},
		{fetch.SQLDriverMySQL, []byte{1}, "BIT", 1},
		{fetch.SQLDriverMySQL, []byte{'1'}, "BIT", 49},
		{fetch.SQLDriverMySQL, []byte{0x01, 0xff}, "BIT", 511},
		{fetch.SQLDriverMySQL, []byte("1"), "VARBINARY", "1"},
		{fetch.SQLDriverMySQL, time.Time{}, "DATETIME", nil},
		{fetch.SQLDriverMySQL, time.Unix(0, 0), "DATETIME", 0.0},
		{fetch.SQLDriverSQLServer, widened, "REAL", 0.1},
		{fetch.SQLDriverSQLServer, widened, "FLOAT", widened},
		{fetch.SQLDriverSQLServer, guid, "UNIQUEIDENTIFIER", "6F9619FF-8B86-D011-B42D-00C04FC964FF"},
		{fetch.SQLDriverSQLServer, []byte("0123456789abcdef"), "UNIQUEIDENTIFIER", "33323130-3534-3736-3839-616263646566"},
		{fetch.SQLDriverSQLServer, []byte("0123456789abcdef"), "VARBINARY", "0123456789abcdef"},
		{fetch.SQLDriverSQLServer, time.Time{}, "DATE", -62135596800.0},
	} {
		value, present, err := readDriverValue(tc.driver, tc.value, tc.dbType)
		if err != nil || present != (tc.want != nil) || !reflect.DeepEqual(value, tc.want) {
			t.Errorf("%s: %#v %s: %#v %v %v, want %#v", tc.driver, tc.value, tc.dbType, value, present, err, tc.want)
		}
	}
}

// Text a driver gives that is no UTF-8 is refused as bytes that are none
// are: ClickHouse's String holds any bytes, and its driver gives a string.
func TestSQLTextThatIsNoUTF8IsRefused(t *testing.T) {
	for _, v := range []any{"\xff\x00", []byte("\xff\x00")} {
		if _, _, _, err := sqlValue(v, "String"); err == nil || !strings.Contains(err.Error(), "binary data that is no UTF-8 text, of the column type String") {
			t.Errorf("%#v: %v", v, err)
		}
	}
}

// Every transaction of a mysql connection is made read-only once, when its
// first statement runs, so that a statement that ends the exporter's
// transaction writes in none of its own. A server that refuses it is
// scraped, in the read-only transaction alone.
func TestAMySQLConnectionsTransactionsAreAllReadOnly(t *testing.T) {
	for _, refusal := range []error{nil, &mysql.MySQLError{Number: 1064, Message: "syntax"}} {
		f := newSQLFixture(t)
		f.db.Results["SELECT 1 AS one"] = sqltest.Result{Columns: []string{"one"}, Rows: [][]driver.Value{{int64(1)}}}
		f.db.ExecErr = func(statement string) error {
			if statement == mysqlSessionReadOnly {
				return refusal
			}
			return nil
		}
		c := f.collector(t, "db", fetch.SQLDriverMySQL, "SELECT 1 AS one")
		for range 2 {
			if _, err := fetch.FetchCollector(context.Background(), "db.example", c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err != nil {
				t.Fatalf("refused with %v: %v", refusal, err)
			}
		}
		times := 0
		for _, s := range f.db.Executed() {
			if s == mysqlSessionReadOnly {
				times++
			}
		}
		if times != 1 || f.db.Executed()[0] != mysqlSessionReadOnly {
			t.Errorf("refused with %v: ran %q", refusal, f.db.Executed())
		}
		sqlPools.closeAll()
	}
	f := newSQLFixture(t)
	f.db.ExecErr = func(string) error { return errors.New("connection reset") }
	c := f.collector(t, "db", fetch.SQLDriverMySQL, "SELECT 1 AS one")
	if _, err := fetch.FetchCollector(context.Background(), "db.example", c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err == nil || !strings.Contains(err.Error(), "running "+mysqlSessionReadOnly) {
		t.Errorf("a connection that broke: %v", err)
	}
}
