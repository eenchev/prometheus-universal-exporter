package fetch

import (
	"maps"
	"slices"
	"testing"
	"time"
)

// DropOldest drops as many as are too many at once, those used longest ago
// first, and never one that may not go, however few that leaves to drop.
func TestDropOldestDropsAllThatIsTooMany(t *testing.T) {
	start := time.Now()
	used := func(age int) time.Time { return start.Add(-time.Duration(age) * time.Second) }
	for name, c := range map[string]struct {
		most  int
		spare func(string, int) bool
		want  []string
	}{
		"within the bound":     {4, nil, []string{"a", "b", "c", "d"}},
		"one too many":         {3, nil, []string{"a", "b", "c"}},
		"several too many":     {1, nil, []string{"a"}},
		"the oldest in use":    {2, func(key string, _ int) bool { return key != "d" }, []string{"a", "d"}},
		"too few may go":       {0, func(key string, _ int) bool { return key == "b" }, []string{"a", "c", "d"}},
		"a bound below zero":   {-1, nil, nil},
		"one too many, in use": {3, func(string, int) bool { return false }, []string{"a", "b", "c", "d"}},
	} {
		// By the seconds since each was used.
		entries := map[string]int{"a": 1, "b": 2, "c": 3, "d": 4}
		DropOldest(entries, c.most, used, c.spare)
		if got := slices.Sorted(maps.Keys(entries)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v are left, want %v", name, got, c.want)
		}
	}
}
