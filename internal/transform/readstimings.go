package transform

import (
	"reflect"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// ReadsTimings reports whether a rule or a script of c may read what only
// the trace of its request sees: the timings ($timings, or Python's
// response.timings) and the address the connection was made to
// ($remote_ip or response.remote_ip). A request is traced only when
// something reads them (model.Collector.TimingsUnread).
//
// A Python script may reach response.timings by a name it builds, so a
// collector with one always reads them. A jq or yq program can name a
// variable only literally, so a program that reads $timings or $remote_ip
// contains that text. Every text of the collector is searched for them,
// whatever key holds it, so a key that comes to hold a program is never
// missed. A text that contains one but is not a program, or that defines its
// own variable of that name, only costs an unneeded trace.
func ReadsTimings(c *model.Collector) bool {
	if c.Transform.Type == "python" || strings.TrimSpace(c.Transform.PreScript) != "" {
		return true
	}
	return tracedSearch{}.in(reflect.ValueOf(c).Elem())
}

// tracedVariables are the jq variables whose values only the trace of a
// request sees.
var tracedVariables = []string{"$timings", "$remote_ip"}

// tracedSearch looks for the tracedVariables in every string of a value,
// however deep, each pointer, its key, followed once.
type tracedSearch map[uintptr]bool

func (s tracedSearch) in(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		return slices.ContainsFunc(tracedVariables, func(name string) bool { return strings.Contains(v.String(), name) })
	case reflect.Pointer:
		if v.IsNil() || s[v.Pointer()] {
			return false
		}
		s[v.Pointer()] = true
		return s.in(v.Elem())
	case reflect.Interface:
		return !v.IsNil() && s.in(v.Elem())
	case reflect.Struct:
		// By index: a reload does this for every collector, and Fields
		// makes a description of each field as well.
		for i := range v.NumField() {
			if s.in(v.Field(i)) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if s.in(v.Index(i)) {
				return true
			}
		}
	case reflect.Map:
		iter := v.MapRange()
		for iter.Next() {
			if s.in(iter.Key()) || s.in(iter.Value()) {
				return true
			}
		}
	}
	return false
}
