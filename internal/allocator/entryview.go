package allocator

import (
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A discovered_targets entry's view, at /?entry=<name> and as JSON at
// StatusPath?entry=<name>, is what a probe job's view (jobview.go) is for a
// job, but for the static targets that an entry of the static target file
// makes of what its discovery sources find. It shows its sources, how many
// of its targets each member owns, and each target with the member that
// owns it. Its counts are the status's static spread's for the entry. Its
// list is bounded by MemberViewLimit and cut to a filter. A target is shown
// as a member's view shows a static target: its target as the exporter
// shows it, with credentials withheld, and its params and request block not
// at all.

// EntryView is the answer at StatusPath?entry=<name>.
type EntryView struct {
	// GeneratedAt is when the view was taken, RFC 3339 in UTC.
	GeneratedAt string `json:"generated_at"`
	Entry       string `json:"entry"`
	// Rule says Entry is a discovery rule of the static target file
	// (observers.go), whose sources are its observers, and RuleStatus is
	// what it matched, made and left out at the last expansion.
	Rule       bool                  `json:"rule,omitempty"`
	RuleStatus *discovery.RuleStatus `json:"rule_status,omitempty"`
	// Partial says the instance does not lead (a follower) and leaves
	// the members to the leader, at Leader; Spread, Labels, Sources and
	// Targets are nil.
	Partial bool   `json:"partial"`
	Leader  string `json:"leader,omitempty"`
	// Filter is the filter asked for, which the list of targets is cut
	// to: a target is in when its name, target, collector, a label as
	// name=value or the member that owns it holds the text, in any case.
	Filter string `json:"filter,omitempty"`
	// Limit is MemberViewLimit, the most entries of the list.
	Limit int `json:"limit"`
	// Spread is the entry as the status's static spread has it, but its
	// members are in the order of their targets, the most first.
	Spread *StaticSpread `json:"spread"`
	// ShardKey is what a target is allocated by, target or address.
	ShardKey string `json:"shard_key,omitempty"`
	// Labels are the entry's labels, which win over a discovered target's,
	// a label written "" left out.
	Labels map[string]string `json:"labels"`
	// Sources are the entry's discovery sources, as the status has them.
	Sources []SourceStatus   `json:"sources"`
	Targets *EntryTargetList `json:"targets"`
}

// EntryTargetList is an entry's targets: Total counts them all, Matching
// those the filter matches, and List holds the first Limit of those, by
// name.
type EntryTargetList struct {
	Total    int           `json:"total"`
	Matching int           `json:"matching"`
	List     []EntryTarget `json:"list"`
}

// EntryTarget is one static target of an entry: as a member's view shows
// it, and the member that owns it, "" while there is none.
type EntryTarget struct {
	MemberStaticTarget
	Member string `json:"member"`
}

// matchTexts are the texts of an entry's target a filter is matched
// against: a static target's, and the member that owns it.
func (t *EntryTarget) matchTexts() []string {
	return append(t.MemberStaticTarget.matchTexts(), t.Member)
}

// EntryView is the view of the discovered_targets entry named entry, with
// its targets cut to filter. known is false when the static target file has
// no such entry and the instance is not a follower leaving the members to
// its leader.
func (a *Allocator) EntryView(entry, filter string) (view EntryView, known bool) {
	filter = strings.TrimSpace(filter)
	now := a.clock.Now()
	view = EntryView{GeneratedAt: now.UTC().Format(time.RFC3339), Entry: entry, Filter: filter, Limit: MemberViewLimit}
	a.mu.Lock()
	if p := a.peersStatusLocked(now); p != nil && p.Role != "leader" {
		a.mu.Unlock()
		view.Partial, view.Leader = true, p.Leader
		return view, true
	}
	in := a.inputs
	var e *discoveredEntry
	if in != nil {
		for _, candidate := range in.entries {
			if candidate.name == entry {
				e = candidate
			}
		}
	}
	var observers []string
	if e == nil && in != nil && in.rules != nil && in.rules.staticNames[entry] {
		view.Rule = true
		if view.RuleStatus = a.ruleStatusLocked(entry, discovery.FileStatic); view.RuleStatus != nil {
			observers = view.RuleStatus.Observers
		}
	} else if e == nil {
		a.mu.Unlock()
		return view, false
	}
	spread := StaticSpread{Entry: entry, Members: []JobMember{}, Sources: []JobSource{}}
	for _, s := range a.staticSpreadLocked() {
		if s.Entry == entry {
			spread = s
		}
	}
	var targets []EntryTarget
	if in.Targets != nil {
		plan := a.currentPlan()
		for i := range in.Targets.Targets {
			if i >= len(in.origins) || in.origins[i] != entry {
				continue
			}
			t := &in.Targets.Targets[i]
			et := EntryTarget{MemberStaticTarget: MemberStaticTarget{Name: t.Name, Collector: t.Collector, Interval: time.Duration(t.Interval).String(),
				Weight: float64(in.staticWeight(i)) / milli}, Member: plan.owner[in.shardKeys[i]]}
			if t.Target != "" {
				c := model.CollectorByName(in.Config, t.Collector)
				if c == nil {
					c = &model.Collector{}
				}
				et.Target = fetch.DisplayTarget(c, t.Target)
			}
			for name, value := range t.Labels {
				if value != "" {
					if et.Labels == nil {
						et.Labels = map[string]string{}
					}
					et.Labels[name] = value
				}
			}
			targets = append(targets, et)
		}
	}
	view.ShardKey = ShardKeyTarget
	view.Labels = map[string]string{}
	if e != nil {
		if e.byAddress {
			view.ShardKey = ShardKeyAddress
		}
		for name, value := range e.labels {
			if value != "" {
				view.Labels[name] = value
			}
		}
	} else {
		// A rule's targets each have their own shard key and labels,
		// filled from their endpoints.
		view.ShardKey = ""
	}
	a.mu.Unlock()

	view.Sources = []SourceStatus{}
	spread.Sources = []JobSource{}
	for _, s := range a.sourcesStatus(now) {
		if s.Kind == "static" && s.Owner == entry || view.Rule && s.Kind == observerKind && slices.Contains(observers, s.Owner) {
			view.Sources = append(view.Sources, s)
			spread.Sources = append(spread.Sources, JobSource{Name: s.Name, Type: s.Type, Result: s.Result})
		}
	}
	sort.SliceStable(spread.Members, func(i, j int) bool { return spread.Members[i].Targets > spread.Members[j].Targets })
	view.Spread = &spread
	sort.Slice(targets, func(i, j int) bool { return targets[i].Name < targets[j].Name })
	match := matcher(filter)
	view.Targets = &EntryTargetList{Total: len(targets), List: []EntryTarget{}}
	for _, t := range targets {
		if match(t.matchTexts()...) {
			view.Targets.Matching++
			if len(view.Targets.List) < MemberViewLimit {
				view.Targets.List = append(view.Targets.List, t)
			}
		}
	}
	return view, true
}

// entryPage is what an entry's view renders: the view, whether the static
// target file has the entry, and its members' bars.
type entryPage struct {
	EntryView
	Known      bool
	Bars       []jobBar
	AveragePct float64
	// Explain is a rule's explanation form, nil for an entry.
	Explain *explainForm
}

func entryPageOf(view EntryView, known bool) *entryPage {
	page := &entryPage{EntryView: view, Known: known}
	if view.Spread == nil {
		return page
	}
	what := " static targets of the entry owned"
	if view.Rule {
		what = " static targets of the rule owned"
	}
	page.Bars, page.AveragePct = spreadBars(view.Spread.Members, view.Spread.Max, view.Spread.Average, what)
	return page
}

// entryContent is an entry view's content, which a refresh swaps in.
var entryContent = statusFile("entry.html")
