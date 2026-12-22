package config

import (
	"reflect"
)

// valueProblems is checkValues of a document decoded into a new value of t,
// for the tests.
func valueProblems(document []byte, t reflect.Type) []string {
	problems, _ := checkValues(parsedDocument(document), reflect.New(t).Elem())
	return problems
}
