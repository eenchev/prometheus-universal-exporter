package fetch

import (
	"slices"
	"time"
)

// OldestEntry is the key of the entry of a cache used longest ago, as used
// says, of those that spare says may go; every one of them when spare is nil.
// found is false when none may. A cache that is full drops it to make room.
func OldestEntry[K comparable, V any](entries map[K]V, used func(V) time.Time, spare func(K, V) bool) (oldest K, found bool) {
	var at time.Time
	for key, entry := range entries {
		if spare != nil && !spare(key, entry) {
			continue
		}
		if when := used(entry); !found || when.Before(at) {
			oldest, at, found = key, when, true
		}
	}
	return oldest, found
}

// DropOldest drops entries of a cache until at most most are left, those used
// longest ago first, as used says, of those that spare says may go; every one
// of them when spare is nil. Fewer go when too few may.
//
// A cache whose entries in use are never dropped grows past its bound while
// more than that many are in use at once, and one whose bound counts the static
// targets is past it when a reload removes many. So a cache drops all that is
// too many, not one entry for each it adds, and does so when an entry is no
// longer in use as well as when one is added. The entries are put in order
// once, however many go.
func DropOldest[K comparable, V any](entries map[K]V, most int, used func(V) time.Time, spare func(K, V) bool) {
	excess := len(entries) - max(most, 0)
	switch {
	case excess <= 0:
		return
	case excess == 1:
		if oldest, found := OldestEntry(entries, used, spare); found {
			delete(entries, oldest)
		}
		return
	}
	type candidate struct {
		key K
		at  time.Time
	}
	var candidates []candidate
	for key, entry := range entries {
		if spare == nil || spare(key, entry) {
			candidates = append(candidates, candidate{key, used(entry)})
		}
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return a.at.Compare(b.at) })
	for _, c := range candidates[:min(excess, len(candidates))] {
		delete(entries, c.key)
	}
}
