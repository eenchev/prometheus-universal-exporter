package config

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The check of a static target file against a configuration finds each
// target's collector where collectorsByName noted it, going through the
// configuration's collectors once, and a collector's placeholders once for
// each collector (fetch.RequestParamsCheck), not for every target.

// countCollectorIndexes counts, until the test or the benchmark ends, how
// many times the collectors of a configuration are gone through to note
// where each is (collectorsIndexedHook).
func countCollectorIndexes(tb testing.TB) *atomic.Int64 {
	tb.Helper()
	var count atomic.Int64
	hook := func() { count.Add(1) }
	tb.Cleanup(collectorsIndexedHook.Set(hook))
	return &count
}

// Finding the collectors whose descriptor files the check opens goes
// through the collectors of a configuration once, to note where each is, and
// not once for each target: for one target with a message and for hundreds,
// once for each configuration given, also the same one given twice, and not
// for a nil one. A target file none of whose targets sets a message, which
// is every file without a grpc collector, goes through no collectors at
// all.
func TestTheCollectorsOfATargetFilesCheckAreGoneThroughOnceForAConfiguration(t *testing.T) {
	config := func(collectors int) *model.Config {
		cfg := &model.Config{Collectors: make([]model.Collector, collectors)}
		for i := range cfg.Collectors {
			cfg.Collectors[i].Name = fmt.Sprint("collector_", i)
		}
		return cfg
	}
	file := func(targets, messages int) *model.StaticTargetFile {
		f := &model.StaticTargetFile{Targets: make([]model.StaticTarget, targets)}
		for i := range f.Targets {
			f.Targets[i] = model.StaticTarget{Name: fmt.Sprint("target_", i), Collector: fmt.Sprint("collector_", i)}
			if i >= targets-messages {
				f.Targets[i].Request.Message = "{}"
			}
		}
		return f
	}
	one, another := config(300), config(300)
	for _, tc := range []struct {
		what              string
		targets, messages int
		configs           []*model.Config
		want, found       int64
	}{
		{"no target sets a message", 300, 0, []*model.Config{one, another}, 0, 0},
		{"one target of 300 sets a message", 300, 1, []*model.Config{one}, 1, 1},
		{"every target of 300 sets a message", 300, 300, []*model.Config{one}, 1, 300},
		{"every target sets a message, for two configurations", 300, 300, []*model.Config{one, another}, 2, 600},
		{"every target sets a message, for one configuration given twice and none", 300, 300, []*model.Config{one, nil, one}, 2, 600},
		{"every target sets a message, for no configuration", 300, 300, []*model.Config{nil}, 0, 0},
		{"a file without targets", 0, 0, []*model.Config{one}, 0, 0},
	} {
		f := file(tc.targets, tc.messages)
		indexed := countCollectorIndexes(t)
		checked := targetsChecked(f, tc.configs...)
		if got := indexed.Load(); got != tc.want {
			t.Errorf("%s: the collectors of a configuration were gone through %d times, want %d", tc.what, got, tc.want)
		}
		if got := int64(len(checked.Collectors)); got != tc.found {
			t.Errorf("%s: %d collectors found, want %d", tc.what, got, tc.found)
		}
	}
}
