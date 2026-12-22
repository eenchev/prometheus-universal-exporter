package rules

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/itchyny/gojq"
)

// A when is a jq program run on the endpoint's document (document): the
// endpoint matches when the program's first value is true. It is compiled
// at load. So that every instance of the allocator, given the same
// endpoints, makes the same targets, a program may read nothing but the
// endpoint: it may not name a function that reads the clock, the
// environment, its input stream or a file, nor import a module. Each run
// is bounded in time (whenTimeout) and in the size of a value it makes
// (whenMaxValueBytes), as a transform's programs are.

// impure are the names a when program may not use.
var impure = []string{
	"now", "env", "$ENV", "input", "inputs", "$__loc__", "debug", "stderr", "input_filename", "input_line_number",
	"mktime", "gmtime", "localtime", "strftime", "strflocaltime", "strptime",
	"todate", "fromdate", "date", "dateadd", "datesub", "todateiso8601", "fromdateiso8601", "dateiso8601",
}

const (
	// whenTimeout bounds one run of a when program.
	whenTimeout = 100 * time.Millisecond
	// whenMaxValueBytes bounds a value a when program makes.
	whenMaxValueBytes = 1 << 20
)

// funcType is the type of a call in gojq's parse.
var funcType = reflect.TypeFor[*gojq.Func]()

// compileWhen compiles a when program, refusing one that names what
// impure lists or imports a module.
func compileWhen(text string) (*gojq.Code, error) {
	query, err := gojq.Parse(text)
	if err != nil {
		return nil, fmt.Errorf("when %q is not a jq program: %w", text, err)
	}
	if len(query.Imports) > 0 {
		return nil, fmt.Errorf("when %q imports a module; a when program reads the endpoint alone", text)
	}
	var named []string
	collectFuncs(reflect.ValueOf(query), &named)
	for _, name := range named {
		if slices.Contains(impure, name) {
			return nil, fmt.Errorf("when %q uses %s; a when program reads the endpoint alone, never the clock, the environment, its input or a file, so that every instance makes the same targets of the same endpoints", text, name)
		}
	}
	code, err := gojq.Compile(query)
	if err != nil {
		return nil, fmt.Errorf("when %q: %w", text, err)
	}
	return code, nil
}

// collectFuncs adds the name of every call in v, a part of gojq's parse, to
// named.
func collectFuncs(v reflect.Value, named *[]string) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		if v.Type() == funcType {
			*named = append(*named, v.Elem().FieldByName("Name").String())
		}
		collectFuncs(v.Elem(), named)
	case reflect.Struct:
		for _, field := range v.Fields() {
			collectFuncs(field, named)
		}
	case reflect.Slice:
		for i := range v.Len() {
			collectFuncs(v.Index(i), named)
		}
	}
}

// errWhenValue says a when program's first value was no boolean.
var errWhenValue = errors.New("not a boolean")

// runWhen runs the program on the document: true when its first value is
// true, false when it is false or null or the program gives none. A value of
// another kind, or an error, fails.
func runWhen(code *gojq.Code, doc map[string]any) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), whenTimeout)
	defer cancel()
	ctx, cancelValue := context.WithCancelCause(ctx)
	defer cancelValue(nil)
	ctx = gojq.WithMaxValueBytes(ctx, whenMaxValueBytes, func() {
		cancelValue(fmt.Errorf("it made a value of over %d bytes", whenMaxValueBytes))
	})
	v, ok := code.RunWithContext(ctx, doc).Next()
	if cause := context.Cause(ctx); cause != nil {
		if errors.Is(cause, context.DeadlineExceeded) {
			return false, fmt.Errorf("it ran longer than %s", whenTimeout)
		}
		return false, cause
	}
	if !ok {
		return false, nil
	}
	switch v := v.(type) {
	case nil:
		return false, nil
	case error:
		return false, v
	case bool:
		return v, nil
	}
	return false, fmt.Errorf("its first value is %s, %w", kindOf(v), errWhenValue)
}

func kindOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	}
	return "a number"
}
