package fetch

import (
	"slices"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The database drivers of the sql request type, by the names request.driver
// gives them (internal/fetch/sql/sqldriver.go). They are named in every build, so that the
// schema and the collectors page can name them whatever the build carries.
const (
	SQLDriverMySQL      = "mysql"
	SQLDriverPostgres   = "postgres"
	SQLDriverSQLServer  = "sqlserver"
	SQLDriverOracle     = "oracle"
	SQLDriverClickHouse = "clickhouse"
	SQLDriverSnowflake  = "snowflake"
	SQLDriverVertica    = "vertica"
)

// SQLDriverNames is the database drivers the sql request type was built with,
// each added by its own file's init (sqldriver_<name>.go): none in a build
// without the type, which has no driver to name.
var SQLDriverNames []string

// BuiltSQLDrivers lists the database drivers this binary's sql request type
// can use, sorted: what --version, the startup log and
// http_exporter_build_info report. Empty when the build has no sql type.
func BuiltSQLDrivers() []string {
	names := slices.Clone(SQLDriverNames)
	slices.Sort(names)
	return names
}

// SQLNamedResults reports whether a sql collector runs several statements
// (request.statements). Its document is then an object of each one's rows by
// its name, which only jq, yq and python read, not the list of rows a csv
// transform reads by column. False in a build without the sql type.
func SQLNamedResults(c *model.Collector) bool {
	return len(SQLStatementNames(c)) > 0
}

// SQLStatementNames are the names of a sql collector's several statements
// (request.statements), in the order written. Empty for a collector of one
// statement, and in a build without the sql type.
func SQLStatementNames(c *model.Collector) []string {
	if SQLStatementNamesFunc == nil {
		return nil
	}
	return SQLStatementNamesFunc(c)
}

// SQLStatementNamesFunc is SQLStatementNames of the sql type, set by its init.
var SQLStatementNamesFunc func(c *model.Collector) []string
