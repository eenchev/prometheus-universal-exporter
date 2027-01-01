package config

import (
	"cmp"
	"fmt"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"

	"gopkg.in/yaml.v3"
)

// A reload that succeeds says what it changed. The info line it logs for the
// configuration names the collectors it added, removed and changed, and the
// one for the static target file names the static targets. Each also names the
// file's other settings that changed. The landing page
// shows the last reload's changes with its time. The self-metrics say that a
// reload went through (reloadstatus.go), not what it did. After an edit to a
// ConfigMap, a bundle from the allocator or a reload asked for by hand, the
// question is whether the edited collector is the one now in force, and the
// count alone does not answer it.

// reloadChangesNamed is how many names each list of a summary gives before
// it counts the rest: a reload that replaces a thousand static targets
// writes one line of bounded length, not the thousand names.
const reloadChangesNamed = 10

// ReloadSummary is what the last reload that put something in force
// changed, and when it was put in force.
type ReloadSummary struct {
	At time.Time
	// Changes names the collectors and static targets added, removed and
	// changed, and the settings changed, a list at a time, or says "no
	// changes".
	Changes string
	// Lists are the same changes a list at a time, for a page to lay out:
	// the lists that are not empty, the configuration's before the static
	// target file's, and none when the reload changed nothing.
	Lists []ReloadChangeList
}

// ReloadChangeList is one list of a reload's changes: what of, "collectors",
// "settings", "static targets" or "static target settings", how they changed,
// "added", "removed" or "changed", how many did, and the names of the first reloadChangesNamed of them.
type ReloadChangeList struct {
	What, How string
	Count     int
	Names     []string
}

// More is how many of the list's names are counted and not named.
func (l ReloadChangeList) More() int { return l.Count - len(l.Names) }

// LastReload is the summary of the last reload that put something in force
// since the exporter started, and false when none has.
func (m *Manager) LastReload() (ReloadSummary, bool) {
	s := m.lastReload.Load()
	if s == nil {
		return ReloadSummary{}, false
	}
	return *s, true
}

// SetFingerprint makes fingerprint the way a reload tells whether a collector
// kept under its name changed: fingerprint(cfg, i) is a digest of the
// definition of cfg's collector at i. The exporter keys a probe's cached
// results by such digests, and works them out once for a configuration,
// before a reload puts it in force (OnPrepare). With them, telling what the
// reload changed encodes no definition again. Without a fingerprint, a
// collector's YAML encoding is compared. It is called under the lock that
// serializes reloads, before what the reload read is in force.
func (m *Manager) SetFingerprint(fingerprint func(cfg *model.Config, index int) string) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	m.fingerprint = fingerprint
}

// definitionEncoded, set by tests, is called whenever a reload encodes a
// collector's definition itself (SetDefinitionEncoded).
var definitionEncoded = hook.New(func() {})

// SetDefinitionEncoded asks for encoded to be called whenever a reload with
// no fingerprint (SetFingerprint) encodes a collector's definition to tell
// what it changed, until restore is called. It is for tests: an exporter's
// reload reads the fingerprints the exporter made, and encodes nothing here.
func SetDefinitionEncoded(encoded func()) (restore func()) {
	return definitionEncoded.Set(encoded)
}

// encodedDefinition is the YAML encoding of cfg's collector at index, which
// holds what is configured and nothing compiled from it: a configuration is
// loaded anew on every reload, so an expression compiled for it is a new
// value even when nothing written changed.
func encodedDefinition(cfg *model.Config, index int) string {
	definitionEncoded.Get()()
	encoded, err := yaml.Marshal(&cfg.Collectors[index])
	if err != nil {
		// Never the case for a loaded collector; one that cannot be
		// encoded is taken to have changed.
		return err.Error()
	}
	return string(encoded)
}

// changeLists are the names of what a reload added, removed and changed.
type changeLists struct{ added, removed, changed []string }

// collectorChanges are the names of the collectors added, removed and
// changed from before to after, each sorted. A collector kept under its name
// is changed when fingerprint tells its definitions apart. One added or
// removed is found by its name alone, and its definition is never read.
func collectorChanges(before, after *model.Config, fingerprint func(*model.Config, int) string) changeLists {
	var added, removed, changed []string
	if fingerprint == nil {
		fingerprint = encodedDefinition
	}
	was := map[string]int{}
	if before != nil {
		for i := range before.Collectors {
			was[before.Collectors[i].Name] = i
		}
	}
	kept := map[string]bool{}
	if after != nil {
		for i := range after.Collectors {
			name := after.Collectors[i].Name
			index, ok := was[name]
			switch {
			case !ok:
				added = append(added, name)
			case fingerprint(before, index) != fingerprint(after, i):
				changed = append(changed, name)
			}
			kept[name] = true
		}
	}
	for name := range was {
		if !kept[name] {
			removed = append(removed, name)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	slices.Sort(changed)
	return changeLists{added, removed, changed}
}

// settingChanges are the keys of the configuration beside its collectors
// whose values differ between before and after, each as the file names it.
// Without them a reload that switched the OTLP export on said "no changes".
// What a key of defaults or collector_files changes, the collectors tell, and
// an export that is off before and after changes nothing.
func settingChanges(before, after *model.Config) changeLists {
	before, after = cmp.Or(before, &model.Config{}), cmp.Or(after, &model.Config{})
	var changed []string
	for _, setting := range []struct {
		key  string
		same bool
	}{
		{"denied_targets", slices.Equal(before.DeniedTargets, after.DeniedTargets)},
		{"otlp", !before.OTLP.Enabled && !after.OTLP.Enabled || reflect.DeepEqual(before.OTLP, after.OTLP)},
		{"rate_limits", sameEntries(before.RateLimits, after.RateLimits)},
		{"secret_stores", sameEntries(before.SecretStores, after.SecretStores)},
		{"web.basic_auth", reflect.DeepEqual(before.Web.BasicAuth, after.Web.BasicAuth)},
		{"web.self_metrics", reflect.DeepEqual(before.Web.SelfMetrics, after.Web.SelfMetrics)},
		{"web.ui", reflect.DeepEqual(before.Web.UI, after.Web.UI)},
	} {
		if !setting.same {
			changed = append(changed, setting.key)
		}
	}
	return changeLists{changed: changed}
}

// targetSettingChanges are the keys of the static target file beside its
// targets whose values differ between before and after. What its discovery
// finds is told by the targets.
func targetSettingChanges(before, after *model.StaticTargetFile) changeLists {
	before, after = cmp.Or(before, &model.StaticTargetFile{}), cmp.Or(after, &model.StaticTargetFile{})
	var changed []string
	if before.Concurrency != after.Concurrency {
		changed = append(changed, "concurrency")
	}
	if before.Interval != after.Interval {
		changed = append(changed, "interval")
	}
	return changeLists{changed: changed}
}

// sameEntries says whether two lists hold the same, an absent one being the
// same as an empty one.
func sameEntries[T any](a, b []T) bool {
	return slices.EqualFunc(a, b, func(x, y T) bool { return reflect.DeepEqual(x, y) })
}

// targetChanges are the names of the static targets added, removed and
// changed from before to after, each sorted. Targets are compared as they
// are, as the schedule of the static targets compares them (reconcile.go in
// the exporter): a target holds only what was written, filled with the
// file's defaults.
func targetChanges(before, after *model.StaticTargetFile) changeLists {
	var added, removed, changed []string
	was := map[string]*model.StaticTarget{}
	if before != nil {
		for i := range before.Targets {
			was[before.Targets[i].Name] = &before.Targets[i]
		}
	}
	kept := map[string]bool{}
	if after != nil {
		for i := range after.Targets {
			target := &after.Targets[i]
			previous, ok := was[target.Name]
			switch {
			case !ok:
				added = append(added, target.Name)
			case !model.SameStaticTarget(*previous, *target):
				changed = append(changed, target.Name)
			}
			kept[target.Name] = true
		}
	}
	for name := range was {
		if !kept[name] {
			removed = append(removed, name)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	slices.Sort(changed)
	return changeLists{added, removed, changed}
}

// reloadChanges says what a reload changed in what (ReloadChangeList.What), given the names it added, removed and changed (lists). The
// result is like "collectors added: a, b; collectors changed: c": the lists
// that are not empty, in that order, each naming reloadChangesNamed names
// and counting the rest. With no changes it is "no changes".
func reloadChanges(what string, lists changeLists) string {
	var parts []string
	for _, list := range reloadChangeLists(what, lists) {
		text := list.What + " " + list.How + ": " + strings.Join(list.Names, ", ")
		if rest := list.More(); rest > 0 {
			text += fmt.Sprintf(" and %d more", rest)
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		return noReloadChanges
	}
	return strings.Join(parts, "; ")
}

// reloadChangeLists are the lists of lists that are not empty, added,
// removed and changed in that order, each with reloadChangesNamed of its
// names at most.
func reloadChangeLists(what string, lists changeLists) []ReloadChangeList {
	var out []ReloadChangeList
	for _, list := range []struct {
		how   string
		names []string
	}{{"added", lists.added}, {"removed", lists.removed}, {"changed", lists.changed}} {
		if len(list.names) == 0 {
			continue
		}
		out = append(out, ReloadChangeList{
			What: what, How: list.how, Count: len(list.names),
			Names: slices.Clone(list.names[:min(len(list.names), reloadChangesNamed)]),
		})
	}
	return out
}

// noReloadChanges is what a reload that changed nothing says.
const noReloadChanges = "no changes"

// joinReloadChanges is the summary of a reload that put in force a file
// that changed one thing, another that changed another, or both: what each
// changed, or "no changes" when neither changed anything.
func joinReloadChanges(changes ...string) string {
	var parts []string
	for _, c := range changes {
		if c != "" && c != noReloadChanges {
			parts = append(parts, c)
		}
	}
	if len(parts) == 0 {
		return noReloadChanges
	}
	return strings.Join(parts, "; ")
}
