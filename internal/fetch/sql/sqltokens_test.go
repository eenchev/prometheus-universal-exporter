package sql

import (
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// checkQueryOnly checks that a collector of driver with each statement, as
// statement, in a statement_file and among statements, is refused with the
// words given, or loads where they are empty.
func checkQueryOnly(t *testing.T, driver string, statements map[string]string) {
	t.Helper()
	for statement, want := range statements {
		check := func(where string, own SQLConfig, prefix string) {
			t.Helper()
			own.Driver = driver
			c := &model.Collector{Name: "db", Request: model.RequestConfig{Type: fetch.RequestTypeSQL, Username: "u", PasswordFile: "/p", Own: own}}
			err := fetch.ValidateRequest(c)
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), prefix)) {
				t.Errorf("%s %q: %v, want %q", where, statement, err, want)
			}
		}
		check("statement", SQLConfig{Statement: statement}, "")
		file := testutil.WriteIn(t, t.TempDir(), "q.sql", statement)
		check("statement_file", SQLConfig{StatementFile: file}, "request.statement_file "+file)
		check("statements", SQLConfig{Statements: []SQLStatement{{Name: "a", Statement: "SELECT 1 AS a"}, {Name: "b", Statement: statement}}}, "request.statements[1].statement: ")
	}
}

// SQL Server rolls a statement's transaction back, which a statement that
// commits gets past, and it needs no ; between statements. So one that is not
// a query, or holds another statement, is refused at load. How SQL Server 2022
// reads a word after a number, a carriage return, nested comments and {call}
// was seen on a real one.
func TestASQLServerStatementThatIsNoQueryIsRefused(t *testing.T) {
	const notQuery, several = "request.statement is not a query", "request.statement holds more than one statement"
	holds := func(word string) string { return "request.statement holds " + word }
	checkQueryOnly(t, fetch.SQLDriverSQLServer, map[string]string{
		"SELECT 1 AS n":                                                         "",
		"select 1 as n; ;":                                                      "",
		"SELECT 1 AS n; -- COMMIT; DROP TABLE t":                                "",
		";WITH q AS (SELECT 1 AS n) SELECT n FROM q":                            "",
		"((SELECT 1 AS n) UNION ALL (SELECT 2))":                                "",
		"SELECT 'it''s; COMMIT' AS a, \"x\"\"DROP\", [into]]; EXEC p] FROM t":   "",
		"SELECT 1 /* /* */ COMMIT */ AS n":                                      "",
		"SELECT updated, create_date, @commit AS c, #t.n FROM #t":               "",
		"SELECT a.n FROM a INNER MERGE JOIN b ON a.n = b.n OPTION (MERGE JOIN)": "",
		"SELECT n FROM OPENROWSET(BULK 'f', SINGLE_CLOB) AS f":                  "",
		"SELECT n FROM t ORDER BY n OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY":       "",
		"SELECT {fn NOW()} AS n":                                                "",
		";":                                                                     notQuery,
		"EXEC p":                                                                notQuery,
		"p":                                                                     notQuery,
		"{call p}":                                                              notQuery,
		"DECLARE @n int = 1; SELECT @n AS n":                                    notQuery,
		"BEGIN TRAN":                                                            notQuery,
		"/* SELECT */ DROP TABLE t":                                             notQuery,
		"SELECT 1; COMMIT":                                                      several,
		"SELECT 1; SELECT 2":                                                    several,
		"SELECT 1 COMMIT DROP TABLE t":                                          holds("COMMIT"),
		"SELECT 1COMMIT":                                                        holds("COMMIT"),
		"SELECT $1Commit":                                                       holds("COMMIT"),
		"SELECT €1COMMIT":                                                       holds("COMMIT"),
		"SELECT 1eEXEC p":                                                       holds("EXEC"),
		"SELECT 'a'ROLLBACK":                                                    holds("ROLLBACK"),
		"SELECT 1 /* /* */ */ EXECUTE p":                                        holds("EXECUTE"),
		"SELECT 1 -- a\rCREATE TABLE t (n int)":                                 holds("CREATE"),
		"(SELECT 1) TRUNCATE TABLE t":                                           holds("TRUNCATE"),
		"SELECT 1 AS n INTO t":                                                  holds("INTO"),
		"WITH q AS (SELECT n FROM t) DELETE FROM q":                             holds("DELETE"),
		"SELECT 1 { /* a */ call p}":                                            "request.statement holds {call}",
	})
}

// A build without the snowflake driver has no snowflake statement to check,
// so the tokens of its dialect are checked here.
func TestSQLTokens(t *testing.T) {
	for text, want := range map[string][]string{
		`SELECT 'a\'b' // it's` + "\n, $$ ; ' $$ ->> x_1": {"SELECT", sqlQuoted, ",", sqlQuoted, "-", ">", ">", "X_1"},
		"a /* /* */ b": {"A", "B"},
		`"c:\" [1]`:    {sqlQuoted, "[", "1", "]"},
		"a /* b":       {"A"},
		"a 'b":         {"A", sqlQuoted},
		`'\`:           {sqlQuoted},
		"a -- b":       {"A"},
		"\xff":         {"\xff"},
	} {
		if got := sqlTokens(text, sqlDialect{slashes: true, backslash: true, dollars: true}); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}
