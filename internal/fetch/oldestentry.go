package fetch

import "time"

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
