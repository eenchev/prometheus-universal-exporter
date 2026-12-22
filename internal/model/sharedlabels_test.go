package model

import (
	"maps"
	"reflect"
	"testing"
)

// Series with equal labels are given one map, series with others a map of
// their own, each with the label added; and the labels they had are left
// as they were.
func TestSeriesWithEqualLabelsShareOneMap(t *testing.T) {
	var s SharedLabels
	same := func(a, b map[string]string) bool {
		return reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
	}
	eth0, again := map[string]string{"device": "eth0", "site": "a"}, map[string]string{"site": "a", "device": "eth0"}
	first := s.With(eth0, "static_target", "t")
	if want := map[string]string{"device": "eth0", "site": "a", "static_target": "t"}; !maps.Equal(first, want) || len(eth0) != 2 {
		t.Fatalf("gave %v for %v, want %v", first, eth0, want)
	}
	if !same(first, s.With(again, "static_target", "t")) {
		t.Error("series with the same labels were given two maps")
	}
	if !same(s.With(nil, "static_target", "t"), s.With(map[string]string{}, "static_target", "t")) {
		t.Error("series without labels were given two maps")
	}
	for _, other := range []map[string]string{nil, {"device": "eth0"}, {"device": "a", "site": "eth0"}, {"device": "eth0", "site": "a", "x": ""}, {"device": "eth0", "site": "a", "static_target": "own"}} {
		got := s.With(other, "static_target", "t")
		want := map[string]string{}
		maps.Copy(want, other)
		want["static_target"] = "t"
		if same(got, first) || !maps.Equal(got, want) {
			t.Errorf("gave %v for %v, want a map of its own, %v", got, other, want)
		}
	}
}

// Labels that share a hash with others are told apart by what they are.
func TestLabelsOfOneHashAreToldApart(t *testing.T) {
	var s SharedLabels
	a, b := map[string]string{"a": "1"}, map[string]string{"b": "2"}
	given := s.With(a, "n", "v")
	for _, sets := range s.byHash {
		// Where b's hash would lead, a's map is found first.
		clear(s.byHash)
		s.byHash[labelHash(s.seed, "b", "2")] = sets
		break
	}
	if got := s.With(b, "n", "v"); !maps.Equal(got, map[string]string{"b": "2", "n": "v"}) || !maps.Equal(given, map[string]string{"a": "1", "n": "v"}) {
		t.Errorf("gave %v for %v beside %v", got, b, given)
	}
}
