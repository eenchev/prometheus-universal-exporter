package allocator

import (
	"maps"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// A probe job's view, at /?job=<name> and as JSON at StatusPath?job=<name>,
// shows what one probe job is and where its targets go: its collector, its
// labels and params, its discovery sources, how many of its targets each
// member it is routed among has, and each target with the member it is
// routed to. It mirrors a member's view (memberview.go). It is worked out as
// the status's spread is, so its counts are the spread's for the job. Its
// list is bounded by MemberViewLimit and cut to a filter. A target is shown
// as the exporter shows it (fetch.DisplayTarget). A param whose name reads
// as a credential's is withheld. Any other param has what reads as one in
// its value masked (fetch.RedactText), as the exporter's status page shows
// a probe's params, since a probe targets file may carry an API key as a
// param.
//
// A discovered target carries its source's labels whose names start with
// __, such as __meta_kubernetes_namespace, for the job's relabeling. There
// are a dozen or more per target, and they bury the labels the target is
// shown with. The page leaves them out unless asked for them (?meta=1). Its
// filter then matches only the labels shown, as a row's data-match does.
// The JSON keeps them all.

// JobView is the answer at StatusPath?job=<name>.
type JobView struct {
	// GeneratedAt is when the view was taken, RFC 3339 in UTC.
	GeneratedAt string `json:"generated_at"`
	Job         string `json:"job"`
	// Partial says the instance does not lead (a follower) and leaves
	// the members to the leader, at Leader; Spread, Labels, Params, Sources
	// and Targets are nil.
	Partial bool   `json:"partial"`
	Leader  string `json:"leader,omitempty"`
	// Filter is the filter asked for, which the list of targets is cut
	// to: a target is in when the target, the member it is routed to or a
	// label as name=value holds the text, in any case.
	Filter string `json:"filter,omitempty"`
	// Limit is MemberViewLimit, the most entries of the list.
	Limit int `json:"limit"`
	// Spread is the job as the status's spread has it, but its members
	// are in the order of their targets, the most first.
	Spread *JobSpread `json:"spread"`
	// ShardKey is what a target is allocated by, target or address.
	ShardKey string `json:"shard_key,omitempty"`
	// JobWeight is the job's weight, a target's but for one weighed by
	// its WeightLabel, the job's weight_label.
	JobWeight   float64 `json:"job_weight,omitempty"`
	WeightLabel string  `json:"weight_label,omitempty"`
	// Labels are the job's labels, a label written "" left out, and
	// Params its params, shown as described above.
	Labels map[string]string `json:"labels"`
	Params map[string]string `json:"params"`
	// Sources are the job's discovery sources, as the status has them.
	Sources []SourceStatus `json:"sources"`
	Targets *JobTargetList `json:"targets"`
	// RuleStatus is, of a job that is a discovery rule, what it matched,
	// made and left out at the last expansion.
	RuleStatus *discovery.RuleStatus `json:"rule_status,omitempty"`
}

// JobTargetList is a probe job's targets: Total counts them all, Matching
// those the filter matches, and List holds the first Limit of those, by
// target.
type JobTargetList struct {
	Total    int         `json:"total"`
	Matching int         `json:"matching"`
	List     []JobTarget `json:"list"`
}

// JobTarget is one target of a probe job.
type JobTarget struct {
	// Target is the target as the exporter shows it, credentials withheld.
	Target string `json:"target"`
	// Member is the member it is routed to, "" while there is none.
	Member string `json:"member"`
	// Labels are those its discovery source gave it, except those the job
	// sets or takes away; the job's own are the view's Labels. Those whose
	// names start with __, its source labels, are left out of the page's
	// view unless asked for (JobView).
	Labels map[string]string `json:"labels,omitempty"`
	// Weight is the target's weight: its own from the job's weight_label,
	// or the job's.
	Weight float64 `json:"weight"`
}

// JobView is the view of the probe job named job, with its targets cut to
// filter. When sourceLabels is set, the targets carry their source labels
// (those whose names start with __). Otherwise they carry none, and the
// filter does not match them either. known is false when the probe targets
// file has no such job and the instance is not a follower leaving the
// members to its leader.
func (a *Allocator) JobView(job, filter string, sourceLabels bool) (view JobView, known bool) {
	filter = strings.TrimSpace(filter)
	now := a.clock.Now()
	view = JobView{GeneratedAt: now.UTC().Format(time.RFC3339), Job: job, Filter: filter, Limit: MemberViewLimit}
	a.mu.Lock()
	if p := a.peersStatusLocked(now); p != nil && p.Role != "leader" {
		a.mu.Unlock()
		view.Partial, view.Leader = true, p.Leader
		return view, true
	}
	j := a.probeJob(job)
	if j == nil {
		a.mu.Unlock()
		return view, false
	}
	spread, owners, _ := a.jobSpreadLocked(j)
	var targets []JobTarget
	for _, target := range j.Targets {
		// A rule's target of from_annotations has a collector of its own.
		collector := model.CollectorByName(a.inputs.Config, j.collectorOfTarget(target))
		if collector == nil {
			collector = &model.Collector{}
		}
		t := JobTarget{Target: fetch.DisplayTarget(collector, target), Member: owners[target], Weight: float64(j.weightOfTarget(target)) / milli}
		for name, value := range j.labelsOf[target] {
			if _, set := j.Labels[name]; !set && (sourceLabels || !isSourceLabel(name)) {
				if t.Labels == nil {
					t.Labels = map[string]string{}
				}
				t.Labels[name] = value
			}
		}
		targets = append(targets, t)
	}
	view.JobWeight = float64(j.weightOfTarget("")) / milli
	view.WeightLabel = j.WeightLabel
	view.ShardKey = j.ShardKey
	if view.ShardKey == "" {
		view.ShardKey = ShardKeyTarget
	}
	view.Labels, view.Params = map[string]string{}, map[string]string{}
	for name, value := range j.Labels {
		if value != "" {
			view.Labels[name] = value
		}
	}
	for name, value := range j.Params {
		view.Params[name] = shownParam(name, value)
	}
	// A discovery rule's sources are its observers.
	var observers []string
	if view.RuleStatus = a.ruleStatusLocked(job, discovery.FileProbe); view.RuleStatus != nil {
		observers = view.RuleStatus.Observers
	}
	a.mu.Unlock()

	view.Sources = []SourceStatus{}
	for _, s := range a.sourcesStatus(now) {
		if s.Kind == "probe" && s.Owner == job || s.Kind == observerKind && slices.Contains(observers, s.Owner) {
			view.Sources = append(view.Sources, s)
			spread.Sources = append(spread.Sources, JobSource{Name: s.Name, Type: s.Type, Result: s.Result})
		}
	}
	sort.SliceStable(spread.Members, func(i, j int) bool { return spread.Members[i].Targets > spread.Members[j].Targets })
	view.Spread = &spread
	sort.Slice(targets, func(i, j int) bool { return targets[i].Target < targets[j].Target })
	match := matcher(filter)
	view.Targets = &JobTargetList{Total: len(targets), List: []JobTarget{}}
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

// isSourceLabel is whether a discovered target's label is one of its
// source's, its name starting with __, as __meta_kubernetes_namespace.
func isSourceLabel(name string) bool { return strings.HasPrefix(name, "__") }

// shownParam is a probe job's param as its view shows it: withheld when
// its name reads as a credential's, and else with what reads as one in it
// masked.
func shownParam(name, value string) string {
	if fetch.CredentialName(name) {
		return fetch.Redacted
	}
	return fetch.RedactText(value)
}

// matchTexts are the texts of a probe job's target a filter is matched
// against: the target, the member it is routed to and each label as
// name=value, in name order.
func (t *JobTarget) matchTexts() []string {
	texts := []string{t.Target, t.Member}
	for _, name := range slices.Sorted(maps.Keys(t.Labels)) {
		texts = append(texts, name+"="+t.Labels[name])
	}
	return texts
}

// jobPage is what a probe job's view renders: the view, whether the
// probe targets file has the job, and its members' bars.
type jobPage struct {
	JobView
	Known bool
	// Bars are the members' bars, each as a share of the track, which
	// runs from 0 to the most targets of a member, and AveragePct where
	// the average falls on it.
	Bars       []jobBar
	AveragePct float64
	// Explain is a discovery rule's explanation form, nil for a job that
	// is none.
	Explain *explainForm
}

// explainForm is a rule's view's form that explains what the rule makes of
// an endpoint: Param and Rule the view's parameter and the rule, Endpoint
// the key asked (?endpoint=), and, when one was, Lines what the rule makes
// of it, line by line.
type explainForm struct {
	Param, Rule, Endpoint string
	Lines                 []string
	// Keeps are the view's other parameters, such as refresh and filter,
	// which the form sends again, so that asking keeps them.
	Keeps []pagekit.Param
}

// explainFormOf is the explanation form of the rule's view, with what the
// rule makes of the endpoint asked, when one is.
func (a *Allocator) explainFormOf(param, rule string, query url.Values) *explainForm {
	endpoint := query.Get("endpoint")
	form := &explainForm{Param: param, Rule: rule, Endpoint: endpoint, Keeps: pagekit.OtherParams(query, param, "endpoint", "format")}
	if endpoint != "" {
		explanation, _ := a.ExplainRule(rule, endpoint)
		form.Lines = explanation.Lines
	}
	return form
}

type jobBar struct {
	JobMember
	Pct  float64
	Text string
}

func jobPageOf(view JobView, known bool) *jobPage {
	page := &jobPage{JobView: view, Known: known}
	if view.Spread == nil {
		return page
	}
	page.Bars, page.AveragePct = spreadBars(view.Spread.Members, view.Spread.Max, view.Spread.Average, " targets of the job routed")
	return page
}

// spreadBars are the bars of a spread's members, each as wide as its targets
// are a part of the most any member has, in percent to a tenth, and said in
// words as its id, its targets and what; and the average's width.
func spreadBars(members []JobMember, most int, average float64, what string) ([]jobBar, float64) {
	pct := func(n float64) float64 {
		if most == 0 {
			return 0
		}
		return float64(int(n/float64(most)*1000+0.5)) / 10
	}
	bars := make([]jobBar, 0, len(members))
	for _, m := range members {
		bars = append(bars, jobBar{JobMember: m, Pct: pct(float64(m.Targets)), Text: m.Member + ": " + strconv.Itoa(m.Targets) + what})
	}
	return bars, pct(average)
}

// jobContent is a probe job view's content, which a refresh swaps in.
var jobContent = statusFile("job.html")
