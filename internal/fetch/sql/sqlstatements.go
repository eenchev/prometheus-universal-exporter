package sql

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// SQLStatement is one entry of request.statements: its name, under which
// its rows appear in the document, the statement or the file it is read
// from, and the values bound to its placeholders with their types, like
// request.statement, request.statement_file, request.args and
// request.arg_types for a collector's single statement.
type SQLStatement struct {
	Name          string `yaml:"name"`
	Statement     string `yaml:"statement,omitempty"`
	StatementFile string `yaml:"statement_file,omitempty"`
	fromFile      sqlFileText
	Args          []string `yaml:"args,omitempty"`
	ArgTypes      []string `yaml:"arg_types,omitempty"`
}

// MarshalYAML writes the entry as a configuration writes it, with a digest
// of the text read from its statement_file, as SQLConfig.MarshalYAML does
// and for the same reason.
func (s SQLStatement) MarshalYAML() (any, error) {
	type plain SQLStatement
	if s.StatementFile == "" {
		return plain(s), nil
	}
	return struct {
		plain  `yaml:",inline"`
		Digest string `yaml:"statement_file_sha256"`
	}{plain(s), s.fromFile.digest()}, nil
}

// sqlFileText is what was read from a statement file: the statement, and
// the blanks before it that were removed, which a line of the statement is
// counted past to be a line of the file.
type sqlFileText struct {
	statement, lead string
}

// digest is the statement's SHA-256.
func (t sqlFileText) digest() string {
	sum := sha256.Sum256([]byte(t.statement))
	return hex.EncodeToString(sum[:])
}

// maxSQLStatements bounds request.statements: a handful of statements of
// one database, not a script.
const maxSQLStatements = 16

// sqlStatementName is what a request.statements entry's name is made of,
// which a rule reads its rows by: letters, digits and _, not beginning with
// a digit, as a jq field written .name takes it.
var sqlStatementName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// sqlRun is one statement a scrape runs: its name, "" for a collector's one
// statement, its text, and its args, filled and typed. For a statement read
// from a file, file is set and lead is the blanks before it in the file.
type sqlRun struct {
	name, statement string
	file            bool
	lead            string
	args            []any
}

// newSQLRun is the run named name of a statement written in place, or, when
// path names its file, of the text read from it when the configuration
// loaded.
func newSQLRun(name, statement, path string, read sqlFileText, args []any) sqlRun {
	if path != "" {
		return sqlRun{name: name, statement: read.statement, file: true, lead: read.lead, args: args}
	}
	return sqlRun{name: name, statement: statement, args: args}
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
// where is the key, request.statement_file or an entry's.
func checkSQLStatementFileKey(where, path string) error {
	switch {
	case strings.TrimSpace(path) == "":
		return fmt.Errorf("%s is written with blanks alone; name the file, or write the statement in statement", where)
	case strings.TrimSpace(path) != path:
		return fmt.Errorf("%s %q has blanks around it; write the path alone", where, path)
	case strings.Contains(path, "{{"):
		return fmt.Errorf("%s %q has a placeholder; the file is read when the configuration loads, with no probe to fill one, so write the path out", where, path)
	case strings.ContainsRune(path, 0):
		return fmt.Errorf("%s %q holds a NUL character, which no path does", where, path)
	case !filepath.IsAbs(path):
		return fmt.Errorf("%s %q is a relative path; write the absolute path of the file, such as /etc/exporter/sql/jobs.sql, which reads the same whatever directory the exporter starts in", where, path)
	}
	return nil
}

// readSQLStatementFile reads the statement from the file at path, which key
// names. It
// refuses anything that is not a statement file: a non-regular file (a
// directory, a device, a socket, or a named pipe, which would block the
// load until something wrote to it), a file over maxSQLStatementFileBytes,
// text that is not UTF-8 or holds a NUL, a file of only blanks, and a
// statement with a placeholder. A UTF-8 byte order mark at the start, as
// some editors write, and the blanks around the statement are removed.
func readSQLStatementFile(key, path string) (sqlFileText, error) {
	where := key + " " + path
	info, err := os.Stat(path)
	if err != nil {
		return sqlFileText{}, fmt.Errorf("%s: %w", where, statementFileError(err))
	}
	if err := checkStatementFileInfo(where, info); err != nil {
		return sqlFileText{}, err
	}
	// Opened only once it is known to be a regular file: opening a named
	// pipe would wait for a writer.
	f, err := os.Open(path) // #nosec G304 -- the configuration names the file, as it names its other files
	if err != nil {
		return sqlFileText{}, fmt.Errorf("%s: %w", where, statementFileError(err))
	}
	defer func() { _ = f.Close() }()
	// What was opened is checked again: the path may have been replaced
	// between the two.
	if info, err = f.Stat(); err != nil {
		return sqlFileText{}, fmt.Errorf("%s: %w", where, err)
	}
	if err := checkStatementFileInfo(where, info); err != nil {
		return sqlFileText{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSQLStatementFileBytes+1))
	if err != nil {
		return sqlFileText{}, fmt.Errorf("%s: %w", where, err)
	}
	if len(raw) > maxSQLStatementFileBytes {
		return sqlFileText{}, fmt.Errorf("%s grew past %d bytes while it was read; a statement file holds one statement", where, maxSQLStatementFileBytes)
	}
	raw = bytes.TrimPrefix(raw, []byte("\ufeff"))
	switch {
	case !utf8.Valid(raw):
		return sqlFileText{}, fmt.Errorf("%s is not UTF-8 text; save the statement as UTF-8", where)
	case bytes.IndexByte(raw, 0) >= 0:
		return sqlFileText{}, fmt.Errorf("%s holds a NUL byte, which no statement does; is it the file meant?", where)
	}
	text := string(raw)
	lead := text[:len(text)-len(strings.TrimLeftFunc(text, unicode.IsSpace))]
	statement := strings.TrimSpace(text)
	switch {
	case statement == "":
		return sqlFileText{}, fmt.Errorf("%s holds no statement, only blanks; write the one statement the collector runs in it", where)
	case sqlStatementPlaceholder.MatchString(statement):
		return sqlFileText{}, fmt.Errorf("%s has a {{param_...}} placeholder in its statement, which is not filled there and would be sent as written; write the driver's own placeholder in the statement and the probe's parameter in request.args", where)
	}
	return sqlFileText{statement: statement, lead: lead}, nil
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
// each with a unique name, a statement the driver accepts, written in place
// or in the file its statement_file names, and its args. The files are read
// into the collector's own entries, where loadSQLStatement would read the
// one statement's.
func checkSQLStatements(x *model.Collector, d *sqlDriver) error {
	own := sqlRequest(x)
	for key, set := range map[string]bool{"statement": own.Statement != "", "statement_file": own.StatementFile != "", "args": len(own.Args) > 0, "arg_types": len(own.ArgTypes) > 0} {
		if set {
			return fmt.Errorf("sets both request.statements and request.%s; with statements, each entry has its statement and its args", key)
		}
	}
	if len(own.Statements) > maxSQLStatements {
		return fmt.Errorf("request.statements has %d entries, more than %d; a collector runs a few statements of one database on one connection, so split them into collectors", len(own.Statements), maxSQLStatements)
	}
	// A copy, since another collector's or an earlier load's request may
	// hold the same entries.
	own.Statements = slices.Clone(own.Statements)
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
		switch {
		case s.StatementFile != "" && s.Statement != "":
			return fmt.Errorf("%s sets both statement and statement_file; write the statement in one of them", where)
		case s.StatementFile != "":
			read, err := loadSQLStatementFile(x, d, where+".statement_file", s.StatementFile)
			if err != nil {
				return err
			}
			own.Statements[i].fromFile = read
		case s.Statement == "" && x.RequestNotMade:
			// The Collectors page's playground makes no request, and a copy
			// of a collector leaves its statement files out.
		case strings.TrimSpace(s.Statement) == "":
			return fmt.Errorf("%s has no statement; write it in statement, or name its file in statement_file", where)
		case sqlStatementPlaceholder.MatchString(s.Statement):
			return fmt.Errorf("%s.statement has a {{param_...}} placeholder, which is not filled there and would be sent as written; write the driver's own placeholder in the statement and the probe's parameter in its args", where)
		case d.statement != nil:
			if err := d.statement(s.Statement); err != nil {
				return fmt.Errorf("%s.statement: %w", where, err)
			}
		}
		if err := checkSQLArgs(where+".", s.Args, s.ArgTypes); err != nil {
			return err
		}
	}
	x.Request.Own = own
	return nil
}

// loadSQLStatementFile checks the path that key names, and reads and checks
// the statement in the file. A configuration loaded without opening the
// files it names (model.Collector.DescriptorFilesUnread) has the path alone
// checked.
func loadSQLStatementFile(x *model.Collector, d *sqlDriver, key, path string) (sqlFileText, error) {
	if err := checkSQLStatementFileKey(key, path); err != nil {
		return sqlFileText{}, err
	}
	if x.DescriptorFilesUnread {
		return sqlFileText{}, nil
	}
	read, err := readSQLStatementFile(key, path)
	if err != nil {
		return sqlFileText{}, err
	}
	if d.statement != nil {
		if err := d.statement(read.statement); err != nil {
			return sqlFileText{}, fmt.Errorf("%s %s: %w", key, path, err)
		}
	}
	return read, nil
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
		read, err := loadSQLStatementFile(x, d, "request.statement_file", own.StatementFile)
		if err != nil {
			return err
		}
		own.fromFile = read
		x.Request.Own = own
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
