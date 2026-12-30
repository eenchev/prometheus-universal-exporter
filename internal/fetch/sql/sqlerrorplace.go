package sql

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// sqlErrorPlace is where in the statement the server says its error is:
// the character, the byte or the line, each counted from 1 and 0 when it
// does not say it; and its hint, "" for none.
type sqlErrorPlace struct {
	character, byte, line int
	hint                  string
}

// placed is err, an error the driver gave of run's statement, followed by
// the line of the statement the server says it is on, with the column when
// it says that too, and the server's hint. A line of a statement read from
// a file is the file's. The words "line N, column N of the statement" are
// what the Collectors page finds the line in its editor by (collectors.html,
// statementPlace). An error of a step before the statement (sqlStepError)
// has no place in it.
func (d *sqlDriver) placed(run sqlRun, err error) error {
	if d.errorPlace == nil {
		return err
	}
	if _, step := err.(*sqlStepError); step { //nolint:errorlint // only the step sqlTx returned, around the driver's error
		return err
	}
	place := d.errorPlace(err)
	said := ""
	if where := run.where(place); where != "" {
		said = ", at " + where + " of the statement"
		if run.file {
			said += " file"
		}
	}
	if hint := strings.TrimSpace(place.hint); hint != "" {
		said += "; hint: " + hint
	}
	if said == "" {
		return err
	}
	return model.Errorf("%w%s", err, said)
}

// where is place as a line, and a column when the server gave more than one,
// or "" when it is nowhere in the statement. A statement that ends too soon
// fails after its last character: that is on the last line with text on it,
// not among the line breaks a block scalar of the YAML ends with.
func (r sqlRun) where(place sqlErrorPlace) string {
	end := len(strings.TrimRightFunc(r.statement, unicode.IsSpace))
	before := place.byte - 1
	switch {
	case place.character > 0:
		before = 0
		for left := place.character - 1; left > 0; left-- {
			if before >= len(r.statement) {
				return ""
			}
			_, size := utf8.DecodeRuneInString(r.statement[before:])
			before += size
		}
	case place.byte <= 0:
		if place.line <= 0 || place.line > strings.Count(r.statement, "\n")+1 {
			return ""
		}
		line := min(place.line, strings.Count(r.statement[:end], "\n")+1)
		return fmt.Sprintf("line %d", line+strings.Count(r.lead, "\n"))
	}
	if before > len(r.statement) {
		return ""
	}
	text := r.lead + r.statement[:min(before, end)]
	return fmt.Sprintf("line %d, column %d", strings.Count(text, "\n")+1, utf8.RuneCountInString(text[strings.LastIndexByte(text, '\n')+1:])+1)
}
