package model

import (
	"hash/maphash"
	"maps"
)

// SharedLabels gives series with equal labels one label map between them.
// A target's series have few label sets: most of a host's have none of
// their own, and those of a disk have the disk's. A map takes some 340 bytes
// however few labels it holds, three times what the rest of a series does.
//
// It is for series that no one changes any more. The zero value is ready.
type SharedLabels struct {
	// Room is how many labels a change adds at most, which a map is made with
	// room for.
	Room int
	seed maphash.Seed
	// byHash holds the maps given for each hash of the labels they were
	// given for: nearly always one.
	byHash map[uint64][]sharedLabels
}

type sharedLabels struct{ of, given map[string]string }

// With is labels with the label name set to value, over any label of that
// name: a map made for the first series with such labels, and that same map
// for every later one. name and value are the same in every call. labels is
// left alone, and must not change while s is used.
func (s *SharedLabels) With(labels map[string]string, name, value string) map[string]string {
	s.Room = 1
	return s.Made(labels, func(given map[string]string) { given[name] = value })
}

// Made is labels changed by change, which is handed a copy of them: a map made
// for the first series with such labels, and that same map for every later
// one. change must do the same in every call for s. labels is left alone, and
// must not change while s is used.
func (s *SharedLabels) Made(labels map[string]string, change func(given map[string]string)) map[string]string {
	if s.byHash == nil {
		s.seed, s.byHash = maphash.MakeSeed(), map[uint64][]sharedLabels{}
	}
	var hash uint64
	for k, v := range labels {
		hash += labelHash(s.seed, k, v)
	}
	for _, made := range s.byHash[hash] {
		if maps.Equal(made.of, labels) {
			return made.given
		}
	}
	given := make(map[string]string, len(labels)+s.Room)
	maps.Copy(given, labels)
	change(given)
	s.byHash[hash] = append(s.byHash[hash], sharedLabels{of: labels, given: given})
	return given
}
