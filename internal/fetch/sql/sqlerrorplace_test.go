package sql

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The place a server gives of its error is a line of the statement, with
// the column where it gives a character or a byte, each counted from 1 and
// a column in characters; of a statement read from a file, the file's. A
// place past the statement's end, or none, is said nowhere.
func TestAPlaceInAStatementIsItsLineAndColumn(t *testing.T) {
	const statement = "SELECT a,\n       'é', b\nFROM t"
	for name, tc := range map[string]struct {
		run   sqlRun
		place sqlErrorPlace
		want  string
	}{
		"the first character":          {sqlRun{statement: statement}, sqlErrorPlace{character: 1}, "line 1, column 1"},
		"a line's last, its break":     {sqlRun{statement: statement}, sqlErrorPlace{character: 10}, "line 1, column 10"},
		"a line's first":               {sqlRun{statement: statement}, sqlErrorPlace{character: 11}, "line 2, column 1"},
		"past a letter of two bytes":   {sqlRun{statement: statement}, sqlErrorPlace{character: 23}, "line 2, column 13"},
		"the same by its byte":         {sqlRun{statement: statement}, sqlErrorPlace{byte: 24}, "line 2, column 13"},
		"just past the end":            {sqlRun{statement: "SELECT"}, sqlErrorPlace{character: 7}, "line 1, column 7"},
		"further past the end":         {sqlRun{statement: "SELECT"}, sqlErrorPlace{character: 8}, ""},
		"a byte past the end":          {sqlRun{statement: "SELECT"}, sqlErrorPlace{byte: 8}, ""},
		"the end, before a line break": {sqlRun{statement: "SELECT\n  (\n"}, sqlErrorPlace{character: 12}, "line 2, column 4"},
		"the end's byte":               {sqlRun{statement: "SELECT\n  (\n"}, sqlErrorPlace{byte: 12}, "line 2, column 4"},
		"the end's line":               {sqlRun{statement: "SELECT\n  (\n"}, sqlErrorPlace{line: 3}, "line 2"},
		"a line":                       {sqlRun{statement: statement}, sqlErrorPlace{line: 3}, "line 3"},
		"a line past the end":          {sqlRun{statement: statement}, sqlErrorPlace{line: 4}, ""},
		"no place":                     {sqlRun{statement: statement}, sqlErrorPlace{hint: "h"}, ""},
		"a line of a file":             {sqlRun{statement: statement, file: true, lead: "\n \n"}, sqlErrorPlace{line: 3}, "line 5"},
		"a character of a file":        {sqlRun{statement: statement, file: true, lead: "\n  "}, sqlErrorPlace{character: 1}, "line 2, column 3"},
		"a later line's after a blank": {sqlRun{statement: statement, file: true, lead: "\n  "}, sqlErrorPlace{character: 11}, "line 3, column 1"},
	} {
		if got := tc.run.where(tc.place); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// A server's error is followed by its line and hint, for the log and the
// debug report, while a probe's caller is told the code alone, as without
// them. An error with neither, one inside a procedure the statement calls,
// and one of a step before the statement are left as they are.
func TestAServersErrorNamesTheLineOfTheStatement(t *testing.T) {
	run := sqlRun{statement: "SELECT\n  o.totl"}
	pg := &pgconn.PgError{Severity: "ERROR", Code: "42703", Message: "column o.totl does not exist", Position: 10, Hint: `Perhaps you meant "o.total".`}
	d := sqlDriverTable[fetch.SQLDriverPostgres]
	const said = "ERROR: column o.totl does not exist (SQLSTATE 42703), at line 2, column 3 of the statement"
	const hint = `; hint: Perhaps you meant "o.total".`
	err := d.sqlServerAnswer(d.placed(run, pg))
	if err.Error() != said+hint {
		t.Errorf("reads %q, want %q", err, said+hint)
	}
	if got := model.CallerText(err); got != "the database answered SQLSTATE 42703; its message is in the exporter's log" {
		t.Errorf("the caller is answered %q", got)
	}
	file := run
	file.file, file.lead = true, "\n"
	if got := d.placed(file, pg).Error(); got != "ERROR: column o.totl does not exist (SQLSTATE 42703), at line 3, column 3 of the statement file"+hint {
		t.Errorf("of a file: %q", got)
	}

	ms := sqlDriverTable[fetch.SQLDriverSQLServer]
	msErr := mssql.Error{Number: 207, Message: "Invalid column name 'totl'.", LineNo: 2}
	if got := ms.placed(run, msErr).Error(); got != msErr.Error()+", at line 2 of the statement" {
		t.Errorf("SQL Server's: %q", got)
	}
	inProcedure := msErr
	inProcedure.ProcName = "dbo.f"
	for name, tc := range map[string]struct {
		driver string
		err    error
	}{
		"in a function": {fetch.SQLDriverSQLServer, inProcedure},
		"no place":      {fetch.SQLDriverPostgres, &pgconn.PgError{Code: "57014"}},
		"a step":        {fetch.SQLDriverPostgres, &sqlStepError{step: "beginning the transaction", err: pg}},
		"not a server":  {fetch.SQLDriverPostgres, errors.New("connection reset")},
		"mysql's":       {fetch.SQLDriverMySQL, errors.New("near 'x' at line 2")},
	} {
		if got := sqlDriverTable[tc.driver].placed(run, tc.err); got.Error() != tc.err.Error() {
			t.Errorf("%s: changed to %q", name, got)
		}
	}
}
