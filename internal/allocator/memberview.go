package allocator

import (
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A member's view, at /?member=<id> and as JSON at StatusPath?member=<id>,
// shows what one member has: the static targets it owns, those it keeps
// draining with the member each moved to, and the probe targets service
// discovery routes to it, by job. It is worked out as the status's spread
// is, so its counts are the spread's for the member. A target is shown as
// the exporter shows it (fetch.DisplayTarget), with credentials withheld,
// since a static target may carry them in its URL. Its params and request
// block, which may hold them too, are not shown at all.

// MemberViewLimit bounds each list of a member's view. A member with a large
// share can own tens of thousands of targets, more than a self-refreshing
// page can draw or a person can read. Each list says how many targets it
// holds and how many match the filter, so what is left out is counted. The
// filter is applied before the bound, so it finds any of them.
const MemberViewLimit = 1000

// MemberView is the answer at StatusPath?member=<id>.
type MemberView struct {
	// GeneratedAt is when the view was taken, RFC 3339 in UTC.
	GeneratedAt string `json:"generated_at"`
	Member      string `json:"member"`
	// Partial says the instance does not lead (a follower) and leaves
	// the members to the leader, at Leader; Status, Static, Draining and
	// Probes are nil.
	Partial bool   `json:"partial"`
	Leader  string `json:"leader,omitempty"`
	// Filter is the filter asked for, and every list is cut to it. A target
	// is in when its name, target, collector, a label as name=value, its job,
	// its last scrape's result or error, or the member it moved to holds the
	// text, in any case.
	Filter string `json:"filter,omitempty"`
	// Limit is MemberViewLimit, the most entries of each list.
	Limit int `json:"limit"`
	// Status is the member as the status's members have it.
	Status   *MemberStatus     `json:"status"`
	Static   *MemberStaticList `json:"static"`
	Draining *MemberStaticList `json:"draining"`
	Probes   *MemberProbeList  `json:"probes"`
}

// MemberStaticList is the static targets a member owns, or keeps draining:
// those whose last scrape needs attention first, and by name. Total counts
// them all, Matching those the filter matches, and List holds the first Limit
// of those. Results counts them all by result.
type MemberStaticList struct {
	Total    int                  `json:"total"`
	Results  []ResultCount        `json:"results"`
	Matching int                  `json:"matching"`
	List     []MemberStaticTarget `json:"list"`
}

// MemberStaticTarget is one static target of a member.
type MemberStaticTarget struct {
	Name      string `json:"name"`
	Collector string `json:"collector"`
	// Target is the target as the exporter shows it, credentials
	// withheld; "" for a collector that takes none.
	Target string `json:"target"`
	// Labels are the target's own labels, a label written "" left out, as
	// the exporter leaves it out.
	Labels map[string]string `json:"labels,omitempty"`
	// Interval is the target's interval as Go writes it, 1m0s; the page
	// writes it as it writes every duration (pagekit.Duration), 1m.
	Interval string `json:"interval"`
	// MovedTo is, for a target draining, the member that owns it now, and
	// DrainsForSeconds how much longer the member keeps it.
	MovedTo          string  `json:"moved_to,omitempty"`
	DrainsForSeconds float64 `json:"drains_for_seconds,omitempty"`
	// Weight is the target's weight.
	Weight float64 `json:"weight"`
	// Scrape is how its last scrape by the member went.
	Scrape ScrapeResult `json:"scrape"`
}

// MemberProbeList is the probe targets routed to a member: Jobs counts
// them by probe job, in file order, every job listed; Total, Matching and
// List are as a MemberStaticList's, by job and target.
type MemberProbeList struct {
	Jobs     []MemberProbeJob    `json:"jobs"`
	Total    int                 `json:"total"`
	Matching int                 `json:"matching"`
	List     []MemberProbeTarget `json:"list"`
}

// MemberProbeJob is one probe job's count, and its targets' weight.
type MemberProbeJob struct {
	Job       string  `json:"job"`
	Collector string  `json:"collector"`
	Targets   int     `json:"targets"`
	Weight    float64 `json:"weight"`
}

// MemberProbeTarget is one probe target routed to a member, shown as the
// exporter shows it.
type MemberProbeTarget struct {
	Job       string `json:"job"`
	Collector string `json:"collector"`
	Target    string `json:"target"`
	// Weight is the target's weight.
	Weight float64 `json:"weight"`
}

// MemberView is member's view, cut to filter; known is false when the
// allocator knows no such member, and it is not a follower leaving the
// members to its leader.
func (a *Allocator) MemberView(member, filter string) (view MemberView, known bool) {
	// A filter of spaces alone is no filter: it matches every target, and
	// the view does not say it cut the lists to it.
	filter = strings.TrimSpace(filter)
	now := a.clock.Now()
	view = MemberView{GeneratedAt: now.UTC().Format(time.RFC3339), Member: member, Filter: filter, Limit: MemberViewLimit}
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.peersStatusLocked(now); p != nil && p.Role != "leader" {
		view.Partial, view.Leader = true, p.Leader
		return view, true
	}
	for _, m := range a.membersStatusLocked(now).List {
		if m.ID == member {
			view.Status = &m
			break
		}
	}
	if view.Status == nil {
		return view, false
	}
	match := matcher(filter)
	view.Static = &MemberStaticList{Results: []ResultCount{}, List: []MemberStaticTarget{}}
	view.Draining = &MemberStaticList{Results: []ResultCount{}, List: []MemberStaticTarget{}}
	view.Probes = &MemberProbeList{Jobs: []MemberProbeJob{}, List: []MemberProbeTarget{}}
	in := a.inputs
	if in == nil {
		return view, true
	}
	shown, results := in.targetsShown(), a.resultsLocked([]MemberStatus{*view.Status})
	if in.Targets != nil && len(a.effective) > 0 {
		plan := a.currentPlan()
		var owned []MemberStaticTarget
		for i := range in.Targets.Targets {
			if plan.owner[in.shardKeys[i]] == member {
				st := in.shownStatic(i, shown)
				st.Scrape = results.of(member, st.Name)
				owned = append(owned, st)
			}
		}
		view.Static.add(owned, match)
		var draining []MemberStaticTarget
		for key, d := range a.draining {
			i, ok := in.targetIndex[key.target]
			if key.member != member || !ok {
				continue
			}
			st := in.shownStatic(i, shown)
			st.Scrape = results.of(member, st.Name)
			st.MovedTo = a.ownerOf(key.target)
			st.DrainsForSeconds = ageSeconds(d.until.Sub(now).Seconds())
			draining = append(draining, st)
		}
		view.Draining.add(draining, match)
	}
	if in.Probes != nil {
		var routed []MemberProbeTarget
		for i := range in.Probes.Jobs {
			j := &in.Probes.Jobs[i]
			job := MemberProbeJob{Job: j.Name, Collector: j.shownCollector()}
			owners := a.routeJob(j, a.routing(j))
			var targets []MemberProbeTarget
			for _, target := range j.Targets {
				if owners[target] == member {
					c := j.collectorOfTarget(target)
					targets = append(targets, MemberProbeTarget{Job: j.Name, Collector: c, Target: shown(c, target), Weight: float64(j.weightOfTarget(target)) / milli})
				}
			}
			sort.Slice(targets, func(i, j int) bool { return targets[i].Target < targets[j].Target })
			job.Targets = len(targets)
			for _, t := range targets {
				job.Weight += t.Weight
			}
			view.Probes.Jobs = append(view.Probes.Jobs, job)
			routed = append(routed, targets...)
		}
		view.Probes.Total = len(routed)
		view.Probes.Matching, view.Probes.List = cutTargets(routed, match)
	}
	return view, true
}

// add puts targets in l, sorted, counted, cut to those match matches and to
// MemberViewLimit of them.
func (l *MemberStaticList) add(targets []MemberStaticTarget, match func(...string) bool) {
	counts := map[string]int{}
	for i := range targets {
		counts[targets[i].Scrape.Result]++
	}
	sortByResult(targets, func(t *MemberStaticTarget) *MemberStaticTarget { return t })
	l.Total, l.Results = len(targets), countResults(counts)
	l.Matching, l.List = cutTargets(targets, match)
}

// cutTargets counts the targets match matches, and is the first
// MemberViewLimit of them, a list even when there are none.
func cutTargets[T any, P interface {
	*T
	matchTexts() []string
}](targets []T, match func(...string) bool) (matching int, list []T) {
	list = []T{}
	for i := range targets {
		if match(P(&targets[i]).matchTexts()...) {
			matching++
			if len(list) < MemberViewLimit {
				list = append(list, targets[i])
			}
		}
	}
	return matching, list
}

// targetsShown shows a collector's target as the exporter shows it,
// credentials withheld, and "" for a target that is "".
func (in *Inputs) targetsShown() func(collector, target string) string {
	collectors := make(map[string]*model.Collector, len(in.Config.Collectors))
	for i := range in.Config.Collectors {
		collectors[in.Config.Collectors[i].Name] = &in.Config.Collectors[i]
	}
	return func(collector, target string) string {
		if target == "" {
			return ""
		}
		c := collectors[collector]
		if c == nil {
			c = &model.Collector{}
		}
		return fetch.DisplayTarget(c, target)
	}
}

// shownStatic is the i-th static target as a view shows it, its target by
// shown (targetsShown).
func (in *Inputs) shownStatic(i int, shown func(collector, target string) string) MemberStaticTarget {
	t := &in.Targets.Targets[i]
	return MemberStaticTarget{Name: t.Name, Collector: t.Collector, Target: shown(t.Collector, t.Target),
		Labels: setLabels(t.Labels), Interval: time.Duration(t.Interval).String(), Weight: float64(in.staticWeight(i)) / milli}
}

// setLabels are labels but those written "", which an exporter leaves out.
func setLabels(labels map[string]string) map[string]string {
	out := map[string]string{}
	for name, value := range labels {
		if value != "" {
			out[name] = value
		}
	}
	return out
}

// matchTexts are the texts of a static target a filter is matched against:
// its name, target, collector, the member it moved to, its last scrape's
// result and error, and each label as name=value, in name order.
func (t *MemberStaticTarget) matchTexts() []string {
	texts := append([]string{t.Name, t.Target, t.Collector, t.MovedTo}, t.Scrape.matchTexts()...)
	for _, name := range slices.Sorted(maps.Keys(t.Labels)) {
		texts = append(texts, name+"="+t.Labels[name])
	}
	return texts
}

// matchTexts are the texts of a probe target a filter is matched against:
// its target, job and collector.
func (t *MemberProbeTarget) matchTexts() []string { return []string{t.Target, t.Job, t.Collector} }

// matchText is a row's data-match, which the filter box matches as text is
// typed. It holds the texts of the row's target that the allocator's filter
// matches, joined by line feeds. A search input drops line breaks from what
// is typed, so the box matches no text that runs across two of them. It
// matches what the allocator matches and nothing else; an interval or a
// drain time is not among them.
func matchText(target any) string {
	switch t := target.(type) {
	case MemberStaticTarget:
		return strings.Join(t.matchTexts(), "\n")
	case MemberProbeTarget:
		return strings.Join(t.matchTexts(), "\n")
	case JobTarget:
		return strings.Join(t.matchTexts(), "\n")
	case EntryTarget:
		return strings.Join(t.matchTexts(), "\n")
	}
	return ""
}

// matcher is whether any of a target's texts holds filter, in any case;
// every target matches an empty filter.
func matcher(filter string) func(texts ...string) bool {
	needle := strings.ToLower(strings.TrimSpace(filter))
	return func(texts ...string) bool {
		return needle == "" || slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(strings.ToLower(s), needle) })
	}
}

// memberPage is what a member's view renders: the view, and whether the
// allocator knows the member.
type memberPage struct {
	MemberView
	Known bool
}

// memberStyle is the member view's own style, after statusStyle. It styles
// its way back, its filter, and the target tables. On a phone, the tables
// stack each row's cells under one another, each named, rather than scroll
// sideways, so a long target wraps in the width there is. A named cell is
// then two columns: its name and its value (span.v). So the value starts on
// the name's line however long its first unbreakable run is, and its lines
// wrap in its own column. A hanging indent would move a run longer than the
// rest of the line to the line below. The name sits on the value's first
// baseline, so a label (span.label) is an inline flex box, whose baseline is
// its first line's. An inline block's baseline is its last line's, and a
// label that wraps would put the name beside its second line.
var memberStyle = statusFile("member.css")

// memberContent is a member view's content, which a refresh swaps in.
var memberContent = statusFile("member.html")

// exporterStatus is the status page of the member m, as its heartbeats
// advertise it, and exporterSeries is the series it serves of its static
// target name. The exporter serves its pages over plain HTTP at the address
// it advertises: its static targets at the path its heartbeats say, and its
// status page at that path followed by /status. Each is "" for a member
// whose heartbeats say no path.
func exporterStatus(m *MemberStatus) string {
	if base := exporterBase(m); base != "" {
		return base + "/status"
	}
	return ""
}

func exporterSeries(m *MemberStatus, name string) string {
	if base := exporterBase(m); base != "" {
		return base + "?" + url.Values{"targets": {name}}.Encode()
	}
	return ""
}

// exporterBase is the member's static targets endpoint, or "" without a
// path. It is also "" when its address, which a heartbeat takes as any
// host:port, would not be the host of the URL alone: an address with a / or
// an @ in its host would send the link elsewhere.
func exporterBase(m *MemberStatus) string {
	if m == nil || m.StaticTargetsPath == "" {
		return ""
	}
	u, err := url.Parse("http://" + m.Address)
	if err != nil || u.Host != m.Address || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return "http://" + m.Address + m.StaticTargetsPath
}

// listNoteData is what a list's note says: how many targets it has, how
// many the filter matches, how many it shows, and its table's id.
type listNoteData struct {
	Total, Matching, Shown, Hidden int
	Filter, Table                  string
}

func listNote(total, matching, shown int, filter, table string) listNoteData {
	return listNoteData{Total: total, Matching: matching, Shown: shown, Hidden: matching - shown, Filter: filter, Table: table}
}
