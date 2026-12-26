package allocator

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Some request types read many things in a scrape and split them over
// targets of their own, as gcpmonitoring's shards split the metric types of
// a scoping project. When a series is missing, the first question is which
// target reads it, and which exporter scrapes that target. The reads view,
// at /?reads=<item> and as JSON at StatusPath?reads=<item>, answers it from
// the configuration in force (fetch.TargetReads): nothing is asked of the
// targets, so it costs nothing and needs no access to them.

// maxReadsFailures bounds the collectors a ReadsView says could not answer.
const maxReadsFailures = 20

// ReadsView is the answer at StatusPath?reads=<item>.
type ReadsView struct {
	// GeneratedAt is when the view was taken, RFC 3339 in UTC.
	GeneratedAt string `json:"generated_at"`
	// Reads is what was asked for, such as a metric type, and Part what
	// narrows it, such as a monitored project's number.
	Reads string `json:"reads"`
	Part  string `json:"part,omitempty"`
	// Partial says the instance does not lead (a follower) and leaves
	// the members to the leader, at Leader.
	Partial bool   `json:"partial"`
	Leader  string `json:"leader,omitempty"`
	// Asked are the collectors whose scrapes read such items, by name.
	Asked []string `json:"asked"`
	// Total counts the targets that read it, and Targets lists the first
	// Limit of them, by origin and name.
	Total   int           `json:"total"`
	Limit   int           `json:"limit"`
	Targets []ReadsTarget `json:"targets"`
	// Failures are why collectors could not answer, the first of each.
	Failures []ReadsFailure `json:"failures,omitempty"`
}

// ReadsTarget is a target whose scrape reads the item.
type ReadsTarget struct {
	// Kind is static or probe.
	Kind string `json:"kind"`
	// Name is a static target's name, and Entry the discovered_targets entry
	// or, with Rule, the rule it is of, "" for one the file writes. Job is a
	// probe target's job.
	Name  string `json:"name,omitempty"`
	Entry string `json:"entry,omitempty"`
	Rule  bool   `json:"rule,omitempty"`
	Job   string `json:"job,omitempty"`
	// Target is the target as the exporter shows it, credentials withheld.
	Target    string `json:"target"`
	Collector string `json:"collector"`
	// Member is the member that scrapes or probes it, "" while there is
	// none, and StatusPage that exporter's status page.
	Member     string `json:"member"`
	StatusPage string `json:"status_page,omitempty"`
	// By is what of the collector's request reads the item, and Note what
	// the configuration alone does not settle.
	By   string `json:"by"`
	Note string `json:"note,omitempty"`
	// Scrape is how a static target's last scrape went; nil for a probe
	// target, whose probes Prometheus asks for.
	Scrape *ScrapeResult `json:"scrape,omitempty"`
}

// ReadsFailure is why the question could not be answered of a collector's
// targets, of Targets of them.
type ReadsFailure struct {
	Collector string `json:"collector"`
	Error     string `json:"error"`
	Targets   int    `json:"targets"`
}

// readsForm is the form that asks for a reads view: what the item and the
// part are called, by the collectors of the configuration, with an example
// of each, and what was asked.
type readsForm struct {
	Label, Hint, PartLabel, PartHint string
	Reads, Part                      string
}

// readsFormOf is the form for the collectors of the configuration in force,
// nil when none reads several items or the instance does not lead.
func (a *Allocator) readsFormOf(reads, part string) *readsForm {
	a.mu.Lock()
	in := a.inputs
	p := a.peersStatusLocked(a.clock.Now())
	a.mu.Unlock()
	if in == nil || in.Config == nil || p != nil && p.Role != "leader" {
		return nil
	}
	f := &readsForm{Reads: reads, Part: part}
	var labels []string
	for i := range in.Config.Collectors {
		c := &in.Config.Collectors[i]
		label, hint := fetch.ReadItemOf(c)
		if label == "" {
			continue
		}
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
		f.Hint = cmp.Or(f.Hint, hint)
		if partLabel, partHint := fetch.ReadPartOf(c); f.PartLabel == "" {
			f.PartLabel, f.PartHint = partLabel, partHint
		}
	}
	if len(labels) == 0 {
		return nil
	}
	for i := range labels[1:] {
		labels[i+1] = strings.ToLower(labels[i+1][:1]) + labels[i+1][1:]
	}
	f.Label = strings.Join(labels, " or ")
	return f
}

// readsAsk is a target the question is asked of.
type readsAsk struct {
	collector *model.Collector
	target    string
	params    map[string]string
	answer    ReadsTarget
}

// ReadsView says which targets read item, narrowed to part when it is set.
func (a *Allocator) ReadsView(item, part string) ReadsView {
	item, part = strings.TrimSpace(item), strings.TrimSpace(part)
	now := a.clock.Now()
	view := ReadsView{GeneratedAt: now.UTC().Format(time.RFC3339), Reads: item, Part: part, Limit: MemberViewLimit, Asked: []string{}, Targets: []ReadsTarget{}}
	a.mu.Lock()
	if p := a.peersStatusLocked(now); p != nil && p.Role != "leader" {
		a.mu.Unlock()
		view.Partial, view.Leader = true, p.Leader
		return view
	}
	in := a.inputs
	if in == nil || in.Config == nil {
		a.mu.Unlock()
		return view
	}
	collectors := map[string]*model.Collector{}
	for i := range in.Config.Collectors {
		c := &in.Config.Collectors[i]
		if label, _ := fetch.ReadItemOf(c); label != "" {
			collectors[c.Name] = c
		}
	}
	view.Asked = append(view.Asked, slices.Sorted(maps.Keys(collectors))...)
	asks := a.readsAsksLocked(in, collectors, now)
	a.mu.Unlock()

	// The targets are asked outside the lock: a configuration may have
	// thousands, each with its placeholders to fill. Inputs in force are
	// never written.
	failures := map[string]*ReadsFailure{}
	for i := range asks {
		q := &asks[i]
		answer := fetch.TargetReads(q.collector, q.target, q.params, item, part)
		if answer.Err != "" {
			f := failures[q.collector.Name]
			if f == nil {
				f = &ReadsFailure{Collector: q.collector.Name, Error: fetch.RedactText(answer.Err)}
				failures[q.collector.Name] = f
			}
			f.Targets++
			continue
		}
		if !answer.Reads {
			continue
		}
		view.Total++
		q.answer.Target = fetch.DisplayTarget(q.collector, q.target)
		q.answer.By, q.answer.Note = answer.By, answer.Note
		view.Targets = append(view.Targets, q.answer)
	}
	for _, name := range slices.Sorted(maps.Keys(failures)) {
		if len(view.Failures) < maxReadsFailures {
			view.Failures = append(view.Failures, *failures[name])
		}
	}
	slices.SortFunc(view.Targets, func(x, y ReadsTarget) int {
		return cmp.Or(strings.Compare(y.Kind, x.Kind), strings.Compare(x.Entry, y.Entry), strings.Compare(x.Job, y.Job),
			strings.Compare(x.Name, y.Name), strings.Compare(x.Target, y.Target))
	})
	view.Targets = slices.Clip(view.Targets[:min(len(view.Targets), MemberViewLimit)])
	return view
}

// readsAsksLocked are the targets of collectors, each with the member that
// has it. Called under a.mu.
func (a *Allocator) readsAsksLocked(in *Inputs, collectors map[string]*model.Collector, now time.Time) []readsAsk {
	var asks []readsAsk
	if len(collectors) == 0 {
		return nil
	}
	results := a.resultsLocked(a.membersStatusLocked(now).List)
	if in.Targets != nil {
		plan := a.currentPlan()
		for i := range in.Targets.Targets {
			t := &in.Targets.Targets[i]
			c := collectors[t.Collector]
			if c == nil {
				continue
			}
			owner := plan.owner[in.shardKeys[i]]
			scrape := results.of(owner, t.Name)
			answer := ReadsTarget{Kind: "static", Name: t.Name, Collector: c.Name, Member: owner, StatusPage: scrape.StatusPage, Scrape: &scrape}
			if i < len(in.origins) {
				answer.Entry = in.origins[i]
				answer.Rule = in.rules != nil && in.rules.staticNames[answer.Entry]
			}
			asks = append(asks, readsAsk{collector: c, target: t.Target, params: t.Params, answer: answer})
		}
	}
	if in.Probes != nil {
		for i := range in.Probes.Jobs {
			j := &in.Probes.Jobs[i]
			var owners map[string]string
			for _, target := range j.Targets {
				c := collectors[j.collectorOfTarget(target)]
				if c == nil {
					continue
				}
				if owners == nil {
					owners = a.routeJob(j)
				}
				params := j.Params
				if own := j.paramsOf[target]; len(own) > 0 {
					params = maps.Clone(j.Params)
					if params == nil {
						params = map[string]string{}
					}
					maps.Copy(params, own)
				}
				owner := owners[target]
				asks = append(asks, readsAsk{collector: c, target: target, params: params,
					answer: ReadsTarget{Kind: "probe", Job: j.Name, Collector: c.Name, Member: owner, StatusPage: results.pages[owner]}})
			}
		}
	}
	return asks
}

// readsPage is what a reads view renders: the view, and the form that asks
// for another.
type readsPage struct {
	ReadsView
	Form *readsForm
}

// resultPill is the pill's class for a result.
func resultPill(result string) string {
	switch result {
	case allocapi.ResultSuccess:
		return "pill ok"
	case allocapi.ResultPartial, allocapi.ResultStale, allocapi.ResultBackoff:
		return "pill warn"
	case allocapi.ResultFailed:
		return "pill error"
	}
	return "pill"
}

// readsContent is a reads view's content, which a refresh swaps in.
var readsContent = statusFile("reads.html")
