package sql

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// checkSQLArgs checks the args of a statement, at prefix (request. or
// request.statements[i].), and their types.
func checkSQLArgs(prefix string, args, types []string) error {
	if err := checkSQLArgTypes(prefix, args, types); err != nil {
		return err
	}
	for i := range args {
		field := sqlArgFieldOf(prefix, args, types, i)
		placeholders, err := field.Parse()
		if err != nil {
			return err
		}
		if err := checkSQLArgDefaults(field, placeholders); err != nil {
			return err
		}
	}
	return nil
}

// sqlRuns are the statements a scrape of c runs: its one statement, or
// each of request.statements, in order, with its args filled.
func sqlRuns(c *model.Collector, overrides fetch.RequestOverrides) ([]sqlRun, error) {
	own := sqlRequest(c)
	if len(own.Statements) == 0 {
		args, err := sqlArgs("request.", own.Args, own.ArgTypes, overrides)
		if err != nil {
			return nil, err
		}
		return []sqlRun{newSQLRun("", own.Statement, own.StatementFile, own.fromFile, args)}, nil
	}
	runs := make([]sqlRun, len(own.Statements))
	for i, s := range own.Statements {
		args, err := sqlArgs(fmt.Sprintf("request.statements[%d].", i), s.Args, s.ArgTypes, overrides)
		if err != nil {
			return nil, err
		}
		runs[i] = newSQLRun(s.Name, s.Statement, s.StatementFile, s.fromFile, args)
	}
	return runs, nil
}

// sqlArgs is the values bound to a statement, at prefix, their
// placeholders filled, each of the type its arg_types gives it.
func sqlArgs(prefix string, list, types []string, overrides fetch.RequestOverrides) ([]any, error) {
	args := make([]any, len(list))
	for i, arg := range list {
		field := sqlArgFieldOf(prefix, list, types, i)
		value := arg
		if fetch.HasPathParams(arg) {
			var err error
			if value, err = field.Render(overrides.Params); err != nil {
				return nil, err
			}
		}
		typed, err := sqlTypedArg(field.Where, sqlArgTypeOf(types, i), value)
		if err != nil {
			return nil, err
		}
		args[i] = typed
	}
	return args, nil
}

// The types an arg is bound as (request.arg_types): text, the default, as
// written; int, a 64-bit whole number; float, a 64-bit floating-point
// number; bool, true or false in any case. Each is passed to the driver as
// the matching Go type, which the driver binds as the database's type.
// MySQL's LIMIT ? takes no text before 8.0.22, and a comparison of a number
// with text may compare them as text.
const (
	sqlArgText  = "text"
	sqlArgInt   = "int"
	sqlArgFloat = "float"
	sqlArgBool  = "bool"
)

// sqlArgTypes are the types an arg may be bound as.
var sqlArgTypes = []string{sqlArgText, sqlArgInt, sqlArgFloat, sqlArgBool}

// sqlArgKinds are the templated field kinds of the args of each type except
// text, whose kind is arg. A value that a placeholder fills is checked
// against its type when it is filled (sqlArgRule). So a probe whose
// parameter is not a number is answered 400 before the server is asked,
// just as a static target's is refused when its file loads.
var sqlArgKinds = map[string]string{sqlArgInt: "sql_int", sqlArgFloat: "sql_float", sqlArgBool: "sql_bool"}

// sqlArgTypeOf is the type the arg at i is bound as, of types.
func sqlArgTypeOf(types []string, i int) string {
	if i < len(types) && types[i] != "" {
		return types[i]
	}
	return sqlArgText
}

// sqlArgFieldOf is the arg at i of a statement's args, at prefix, as a
// templated field, of the kind its type takes.
func sqlArgFieldOf(prefix string, args, types []string, i int) fetch.TemplateField {
	kind := "arg"
	if k, ok := sqlArgKinds[sqlArgTypeOf(types, i)]; ok {
		kind = k
	}
	return fetch.TemplateField{Where: fmt.Sprintf("%sargs[%d]", prefix, i), Text: args[i], Kind: kind}
}

// sqlTypedArg is value, the arg at where, as its type takes it.
func sqlTypedArg(where, typ, value string) (any, error) {
	switch typ {
	case sqlArgInt:
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s is %q, which is no whole number from -9223372036854775808 to 9223372036854775807, written in decimal digits with no blanks, as its type in request.arg_types, int, takes", where, value)
		}
		return n, nil
	case sqlArgFloat:
		f, err := strconv.ParseFloat(value, 64)
		// A hexadecimal float, 0x1p-2, and one with underscores, which Go
		// reads, are written no way a database does; Inf and NaN are no
		// finite number, and a number past float64's range fails to parse.
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || strings.ContainsAny(value, "_xXpP") {
			return nil, fmt.Errorf("%s is %q, which is no finite decimal number, such as 0.25 or 1e-3, as its type in request.arg_types, float, takes", where, value)
		}
		return f, nil
	case sqlArgBool:
		switch strings.ToLower(value) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, fmt.Errorf("%s is %q, which is neither true nor false, as its type in request.arg_types, bool, takes", where, value)
	}
	return value, nil
}

// checkSQLArgTypes refuses arg_types, at prefix, that do not give a type
// for each arg, in order, or that name a type there is not.
func checkSQLArgTypes(prefix string, args, types []string) error {
	if len(types) == 0 {
		return nil
	}
	if len(args) == 0 {
		return fmt.Errorf("sets %sarg_types without %sargs; the types are those of the args, by their places", prefix, prefix)
	}
	if len(types) != len(args) {
		return fmt.Errorf("%sarg_types has %d types for %d args; give a type for each arg, in their order, text for one bound as text", prefix, len(types), len(args))
	}
	for i, typ := range types {
		if !slices.Contains(sqlArgTypes, typ) {
			return fmt.Errorf("%sarg_types[%d] is %q; want one of %s, in lower case", prefix, i, typ, strings.Join(sqlArgTypes, ", "))
		}
	}
	return nil
}

// checkSQLArgDefaults refuses, when the configuration loads, an arg whose
// value as bound without probe parameters is not of its type. This covers
// an arg with no placeholder, and one whose every placeholder has a
// default, which a probe that gives none of them binds.
func checkSQLArgDefaults(field fetch.TemplateField, placeholders []fetch.PathPlaceholder) error {
	if field.Kind == "arg" {
		return nil
	}
	for _, p := range placeholders {
		if !p.HasDefault {
			return nil
		}
	}
	if len(placeholders) == 0 {
		return sqlArgRule(field.Kind)(field.Where, nil, field.Text)
	}
	// Filling it checks it against its type (TemplateRenderedRules).
	field.Where += ", as its placeholders' defaults fill it,"
	_, err := field.RenderParsed(placeholders, nil)
	return err
}

// sqlArgRule is the rule a filled arg of kind is checked by
// (TemplateRenderedRules).
func sqlArgRule(kind string) func(where string, _ []fetch.PathPlaceholder, value string) error {
	typ := ""
	for t, k := range sqlArgKinds {
		if k == kind {
			typ = t
		}
	}
	return func(where string, _ []fetch.PathPlaceholder, value string) error {
		_, err := sqlTypedArg(where, typ, value)
		return err
	}
}
