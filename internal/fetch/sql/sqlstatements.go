package sql

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// SQLStatement is one entry of request.statements: its name, under which
// its rows appear in the document, the statement, and the values bound to
// its placeholders with their types, like request.args and
// request.arg_types for a collector's single statement.
type SQLStatement struct {
	Name      string   `yaml:"name"`
	Statement string   `yaml:"statement"`
	Args      []string `yaml:"args,omitempty"`
	ArgTypes  []string `yaml:"arg_types,omitempty"`
}

// maxSQLStatements bounds request.statements: a handful of statements of
// one database, not a script.
const maxSQLStatements = 16

// sqlStatementName is what a request.statements entry's name is made of,
// which a rule reads its rows by: letters, digits and _, not beginning with
// a digit, as a jq field written .name takes it.
var sqlStatementName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// sqlRun is one statement a scrape runs: its name, "" for a collector's one
// statement, its text, and its args, filled and typed.
type sqlRun struct {
	name, statement string
	args            []any
}

// sqlStatement is the statement a sql collector runs: its statement, or the
// text read from its statement_file when the configuration loaded.
func sqlStatement(c *model.Collector) string {
	own := sqlRequest(c)
	if own.StatementFile != "" {
		return own.statementText
	}
	return own.Statement
}

// maxSQLStatementFileBytes bounds a statement file: a statement is a few
// lines, and a file that is not one, a log or a dump at the path by
// mistake, is refused rather than read whole when the configuration loads.
const maxSQLStatementFileBytes = 1 << 20

// sqlStatementPlaceholder is a {{param_...}} placeholder in a statement,
// which no probe fills: a probe's values go in args.
var sqlStatementPlaceholder = regexp.MustCompile(`\{\{\s*` + fetch.PathParamPrefix)

// checkSQLStatementFileKey refuses a statement_file that is not an absolute
// path written as intended. It refuses blanks around it, a placeholder
// (nothing fills placeholders in a file's path), a NUL, or a relative path,
// which would be read from whatever directory the exporter, or a replica of
// the target allocator, was started in.
func checkSQLStatementFileKey(path string) error {
	switch {
	case strings.TrimSpace(path) == "":
		return errors.New("request.statement_file is written with blanks alone; name the file, or write the statement in request.statement")
	case strings.TrimSpace(path) != path:
		return fmt.Errorf("request.statement_file %q has blanks around it; write the path alone", path)
	case strings.Contains(path, "{{"):
		return fmt.Errorf("request.statement_file %q has a placeholder; the file is read when the configuration loads, with no probe to fill one, so write the path out", path)
	case strings.ContainsRune(path, 0):
		return fmt.Errorf("request.statement_file %q holds a NUL character, which no path does", path)
	case !filepath.IsAbs(path):
		return fmt.Errorf("request.statement_file %q is a relative path; write the absolute path of the file, such as /etc/exporter/sql/jobs.sql, which reads the same whatever directory the exporter starts in", path)
	}
	return nil
}

// readSQLStatementFile reads the statement from the file at path. It
// refuses anything that is not a statement file: a non-regular file (a
// directory, a device, a socket, or a named pipe, which would block the
// load until something wrote to it), a file over maxSQLStatementFileBytes,
// text that is not UTF-8 or holds a NUL, a file of only blanks, and a
// statement with a placeholder. A UTF-8 byte order mark at the start, as
// some editors write, and the blanks around the statement are removed.
func readSQLStatementFile(path string) (string, error) {
	where := "request.statement_file " + path
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", where, statementFileError(err))
	}
	if err := checkStatementFileInfo(where, info); err != nil {
		return "", err
	}
	// Opened only once it is known to be a regular file: opening a named
	// pipe would wait for a writer.
	f, err := os.Open(path) // #nosec G304 -- the configuration names the file, as it names its other files
	if err != nil {
		return "", fmt.Errorf("%s: %w", where, statementFileError(err))
	}
	defer func() { _ = f.Close() }()
	// What was opened is checked again: the path may have been replaced
	// between the two.
	if info, err = f.Stat(); err != nil {
		return "", fmt.Errorf("%s: %w", where, err)
	}
	if err := checkStatementFileInfo(where, info); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSQLStatementFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("%s: %w", where, err)
	}
	if len(raw) > maxSQLStatementFileBytes {
		return "", fmt.Errorf("%s grew past %d bytes while it was read; a statement file holds one statement", where, maxSQLStatementFileBytes)
	}
	raw = bytes.TrimPrefix(raw, []byte("\ufeff"))
	switch {
	case !utf8.Valid(raw):
		return "", fmt.Errorf("%s is not UTF-8 text; save the statement as UTF-8", where)
	case bytes.IndexByte(raw, 0) >= 0:
		return "", fmt.Errorf("%s holds a NUL byte, which no statement does; is it the file meant?", where)
	}
	statement := strings.TrimSpace(string(raw))
	switch {
	case statement == "":
		return "", fmt.Errorf("%s holds no statement, only blanks; write the one statement the collector runs in it", where)
	case sqlStatementPlaceholder.MatchString(statement):
		return "", fmt.Errorf("%s has a {{param_...}} placeholder in its statement, which is not filled there and would be sent as written; write the driver's own placeholder in the statement and the probe's parameter in request.args", where)
	}
	return statement, nil
}

// checkStatementFileInfo refuses a statement file that is no regular file,
// or is over maxSQLStatementFileBytes.
func checkStatementFileInfo(where string, info os.FileInfo) error {
	switch mode := info.Mode(); {
	case mode.IsDir():
		return fmt.Errorf("%s is a directory; name the file of the statement in it", where)
	case !mode.IsRegular():
		return fmt.Errorf("%s is no regular file (%s); name a file that holds the statement", where, mode.Type())
	case info.Size() > maxSQLStatementFileBytes:
		return fmt.Errorf("%s is %d bytes, over the %d a statement file may be; a statement file holds one statement", where, info.Size(), maxSQLStatementFileBytes)
	}
	return nil
}

// statementFileError is err, an error of finding or opening a statement
// file, said plainly for the two a person meets.
func statementFileError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("no such file")
	case errors.Is(err, fs.ErrPermission):
		return errors.New("the exporter may not read it (permission denied)")
	}
	return err
}

// checkSQLStatements checks request.statements. It must not be beside
// statement, statement_file, args or arg_types, which belong to a
// collector's single statement. It has at most maxSQLStatements entries,
// each with a unique name, a statement the driver accepts, and its args.
func checkSQLStatements(own SQLConfig, d *sqlDriver) error {
	for key, set := range map[string]bool{"statement": own.Statement != "", "statement_file": own.StatementFile != "", "args": len(own.Args) > 0, "arg_types": len(own.ArgTypes) > 0} {
		if set {
			return fmt.Errorf("sets both request.statements and request.%s; with statements, each entry has its statement and its args", key)
		}
	}
	if len(own.Statements) > maxSQLStatements {
		return fmt.Errorf("request.statements has %d entries, more than %d; a collector runs a few statements of one database on one connection, so split them into collectors", len(own.Statements), maxSQLStatements)
	}
	seen := map[string]int{}
	for i, s := range own.Statements {
		where := fmt.Sprintf("request.statements[%d]", i)
		switch {
		case s.Name == "":
			return fmt.Errorf("%s has no name; its rows are under its name in the document", where)
		case !sqlStatementName.MatchString(s.Name):
			return fmt.Errorf("%s.name %q is not letters, digits and _, beginning with a letter or _, as a rule reads it, .%s", where, s.Name, "name")
		}
		if first, ok := seen[s.Name]; ok {
			return fmt.Errorf("%s.name %q is request.statements[%d]'s too; each statement's rows are under a name of their own", where, s.Name, first)
		}
		seen[s.Name] = i
		if strings.TrimSpace(s.Statement) == "" {
			return fmt.Errorf("%s has no statement", where)
		}
		if sqlStatementPlaceholder.MatchString(s.Statement) {
			return fmt.Errorf("%s.statement has a {{param_...}} placeholder, which is not filled there and would be sent as written; write the driver's own placeholder in the statement and the probe's parameter in its args", where)
		}
		if d.statement != nil {
			if err := d.statement(s.Statement); err != nil {
				return fmt.Errorf("%s.statement: %w", where, err)
			}
		}
		if err := checkSQLArgs(where+".", s.Args, s.ArgTypes); err != nil {
			return err
		}
	}
	return nil
}

// loadSQLStatement checks the collector's statement, written in
// request.statement or in the file request.statement_file names, and reads
// it into the collector's own keys as the statement the collector runs.
// The file is not read when the configuration is loaded without
// opening the files it names, as the target allocator loads it
// (model.Collector.DescriptorFilesUnread). The replicas, which mount the
// file, read and check it when they load the bundle. The statement is also
// not required for the Collectors page's playground, which never makes a request
// and refuses a key naming a file (model.Collector.RequestNotMade). A copy
// of a collector whose statement is in a file has none.
func loadSQLStatement(x *model.Collector, d *sqlDriver) error {
	own := sqlRequest(x)
	switch {
	case own.StatementFile != "" && own.Statement != "":
		return errors.New("sets both request.statement and request.statement_file; write the statement in one of them")
	case own.StatementFile != "":
		if err := checkSQLStatementFileKey(own.StatementFile); err != nil {
			return err
		}
		if x.DescriptorFilesUnread {
			return nil
		}
		text, err := readSQLStatementFile(own.StatementFile)
		if err != nil {
			return err
		}
		own.statementText = text
		x.Request.Own = own
		if d.statement != nil {
			if err := d.statement(text); err != nil {
				return fmt.Errorf("request.statement_file %s: %w", own.StatementFile, err)
			}
		}
		return nil
	case strings.TrimSpace(own.Statement) == "":
		if x.RequestNotMade && own.Statement == "" {
			return nil
		}
		return errors.New("has no request.statement; a sql collector runs one statement, written in request.statement or in the file request.statement_file names, such as SELECT state, count(*) AS n FROM jobs GROUP BY state")
	}
	if d.statement != nil {
		if err := d.statement(own.Statement); err != nil {
			return err
		}
	}
	return nil
}
