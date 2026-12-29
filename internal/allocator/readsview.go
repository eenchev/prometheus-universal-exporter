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
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// When a series is missing, the first question is which target it comes from,
// and which exporter scrapes that target. The reads view, at /?reads=<metric>
// and as JSON at StatusPath?reads=<metric>, answers it from the configuration
// in force: nothing is asked of the targets, so it costs nothing and needs no
// access to them.
//
// Of any collector it finds a metric by the name it is exported under
// (transform.MetricSource). Some request types also read many things in a
// scrape and split them over targets, as gcpmonitoring's shards split the
// metric types of a scoping project; there it finds one by the type's own
// name for it too (fetch.TargetReads). A target or a script that chooses its
// metrics' names leaves the question open until a scrape: such targets are
// listed apart, as ones that may have it.

// maxReadsCollectors bounds each list of collectors in a ReadsView.
const maxReadsCollectors = 20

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
	// Asked counts the collectors of the configuration.
	Asked int `json:"asked"`
	// Total counts the targets that read it, and Targets lists the first
	// Limit of them, by origin and name.
	Total   int           `json:"total"`
	Limit   int           `json:"limit"`
	Targets []ReadsTarget `json:"targets"`
	// MayTotal and May are the same of the targets that may read it, as
	// only a scrape settles.
	MayTotal int           `json:"may_total"`
	May      []ReadsTarget `json:"may"`
	// MayOf counts the targets of May by collector, the first
	// maxReadsCollectors by name, and MayOfMore the collectors past those.
	MayOf     []ReadsCollector `json:"may_of,omitempty"`
	MayOfMore int              `json:"may_of_more,omitempty"`
	// Unused are the collectors that read it and that no target of the
	// allocator uses, the first maxReadsCollectors by name.
	Unused []string `json:"unused,omitempty"`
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
	// By is what of the collector's configuration reads the item, and Note what
	// the configuration alone does not settle.
	By   string `json:"by"`
	Note string `json:"note,omitempty"`
	// Scrape is how a static target's last scrape went; nil for a probe
	// target, whose probes Prometheus asks for.
	Scrape *ScrapeResult `json:"scrape,omitempty"`
}

// ReadsCollector counts the targets of a collector.
type ReadsCollector struct {
	Collector string `json:"collector"`
	Targets   int    `json:"targets"`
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
// nil when there are none or the instance does not lead.
func (a *Allocator) readsFormOf(reads, part string) *readsForm {
	a.mu.Lock()
	in := a.inputs
	p := a.peersStatusLocked(a.clock.Now())
	a.mu.Unlock()
	if in == nil || in.Config == nil || len(in.Config.Collectors) == 0 || p != nil && p.Role != "leader" {
		return nil
	}
	f := &readsForm{Reads: reads, Part: part}
	labels := []string{"Metric name"}
	itemHint := ""
	for i := range in.Config.Collectors {
		c := &in.Config.Collectors[i]
		for j := 0; j < len(c.Metrics) && f.Hint == ""; j++ {
			if name := c.Metrics[j].Name; name != "" {
				f.Hint = transform.ExportedMetricName(c, name)
			}
		}
		label, hint := fetch.ReadItemOf(c)
		if label == "" {
			continue
		}
		label = strings.ToLower(label[:1]) + label[1:]
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
		itemHint = cmp.Or(itemHint, hint)
		if partLabel, partHint := fetch.ReadPartOf(c); f.PartLabel == "" {
			f.PartLabel, f.PartHint = partLabel, partHint
		}
	}
	f.Label = strings.Join(labels, " or ")
	f.Hint = cmp.Or(f.Hint, itemHint, "node_cpu_seconds_total")
	return f
}

// readsCollector is a collector the question is asked of. source is what of
// its configuration exports the metric asked for, when named is set, and
// item is what its request type calls one of the things a scrape reads, ""
// when a scrape is read whole.
type readsCollector struct {
	*model.Collector
	source transform.NameSource
	named  bool
	item   string
}

// readsCollectorOf is c, asked for item; nil when no target of c reads it.
func readsCollectorOf(c *model.Collector, item string) *readsCollector {
	r := &readsCollector{Collector: c}
	r.source, r.named = transform.MetricSource(c, item)
	if r.item, _ = fetch.ReadItemOf(c); r.item == "" && !r.named {
		return nil
	}
	return r
}

// reads says whether a scrape of target reads item.
func (r *readsCollector) reads(target string, params map[string]string, item, part string) fetch.ReadAnswer {
	var answer fetch.ReadAnswer
	if r.item != "" {
		if answer = fetch.TargetReads(r.Collector, target, params, item, part); answer.Reads || answer.Err != "" {
			return answer
		}
	}
	if !r.named {
		return answer
	}
	if r.source.Read != "" {
		if read, ok := fetch.TargetReadsNamed(r.Collector, target, params, r.source.Read, part); ok {
			return read
		}
	}
	answer = fetch.ReadAnswer{Reads: true, Unsure: !r.source.Sure, By: r.source.By, Note: r.source.Note}
	if r.source.Sure && r.item != "" {
		answer.Note = "of what this target reads; a " + strings.ToLower(r.item) + " finds the target that reads that one"
	}
	return answer
}

// readsAsk is a target the question is asked of.
type readsAsk struct {
	collector *readsCollector
	target    string
	params    map[string]string
	answer    ReadsTarget
}

// ReadsView says which targets read item, narrowed to part when it is set.
func (a *Allocator) ReadsView(item, part string) ReadsView {
	item, part = strings.TrimSpace(item), strings.TrimSpace(part)
	now := a.clock.Now()
	view := ReadsView{GeneratedAt: now.UTC().Format(time.RFC3339), Reads: item, Part: part, Limit: MemberViewLimit, Targets: []ReadsTarget{}, May: []ReadsTarget{}}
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
	a.mu.Unlock()
	// The collectors are asked outside the lock, and so are the targets: a
	// configuration may have thousands of each. Inputs in force are never
	// written.
	collectors := map[string]*readsCollector{}
	for i := range in.Config.Collectors {
		if c := &in.Config.Collectors[i]; item != "" {
			if r := readsCollectorOf(c, item); r != nil {
				collectors[c.Name] = r
			}
		}
	}
	view.Asked = len(in.Config.Collectors)
	a.mu.Lock()
	asks := a.readsAsksLocked(in, collectors, now)
	a.mu.Unlock()

	used, may := map[string]bool{}, map[string]int{}
	failures := map[string]*ReadsFailure{}
	for i := range asks {
		q := &asks[i]
		used[q.collector.Name] = true
		answer := q.collector.reads(q.target, q.params, item, part)
		if answer.Err != "" {
			f := failures[q.collector.Name]
			if f == nil {
				f = &ReadsFailure{Collector: q.collector.Name, Error: redact.Text(answer.Err)}
				failures[q.collector.Name] = f
			}
			f.Targets++
			continue
		}
		if !answer.Reads {
			continue
		}
		q.answer.Target = fetch.DisplayTarget(q.collector.Collector, q.target)
		q.answer.By, q.answer.Note = answer.By, answer.Note
		if answer.Unsure {
			may[q.collector.Name]++
			view.May = append(view.May, q.answer)
		} else {
			view.Targets = append(view.Targets, q.answer)
		}
	}
	view.MayOfMore = max(0, len(may)-maxReadsCollectors)
	for _, name := range slices.Sorted(maps.Keys(may))[:len(may)-view.MayOfMore] {
		view.MayOf = append(view.MayOf, ReadsCollector{Collector: name, Targets: may[name]})
	}
	for _, name := range slices.Sorted(maps.Keys(collectors)) {
		if r := collectors[name]; !used[name] && r.named && r.source.Sure && len(view.Unused) < maxReadsCollectors {
			view.Unused = append(view.Unused, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(failures)) {
		if len(view.Failures) < maxReadsCollectors {
			view.Failures = append(view.Failures, *failures[name])
		}
	}
	view.Targets, view.Total = firstReads(view.Targets)
	view.May, view.MayTotal = firstReads(view.May)
	return view
}

// firstReads are the first MemberViewLimit targets by origin and name, and
// how many there are of all.
func firstReads(targets []ReadsTarget) (first []ReadsTarget, total int) {
	slices.SortFunc(targets, func(x, y ReadsTarget) int {
		return cmp.Or(strings.Compare(y.Kind, x.Kind), strings.Compare(x.Entry, y.Entry), strings.Compare(x.Job, y.Job),
			strings.Compare(x.Name, y.Name), strings.Compare(x.Target, y.Target))
	})
	return slices.Clip(targets[:min(len(targets), MemberViewLimit)]), len(targets)
}

// readsAsksLocked are the targets of collectors, each with the member that
// has it. Called under a.mu.
func (a *Allocator) readsAsksLocked(in *Inputs, collectors map[string]*readsCollector, now time.Time) []readsAsk {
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
					owners = a.routeJob(j, a.routing(j))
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

// readsPage is what the Identify metric source page renders: the form, nil
// on an instance that does not lead, and the view of the metric asked for.
type readsPage struct {
	ReadsView
	Form *readsForm
}

// Own reports whether the metric asked for has a name of the exporter's own.
func (p *readsPage) Own() bool { return strings.HasPrefix(p.Reads, "http_exporter_") }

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
