package gcpmonitoring

import (
	"cmp"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// What the status page's Cloud Monitoring section shows: the calls and
// series of each project charged, over the last minute and hour, and the
// series billed in a month at that rate, the unit Google bills a read by,
// which a reader multiplies by the price they pay: the page names no
// price, which would go stale or be another's; the rate limits the calls
// are held to; each target's last scrape; and the listings kept.

// statusTitle is the section's title, and callsTab the tab of what the calls
// cost and what holds them.
const (
	statusTitle = "GCP Cloud Monitoring"
	callsTab    = "Calls and limits"
)

// targetStatus is a target's last scrape.
type targetStatus struct {
	at                                 time.Time
	charged                            string
	typesRead, typesListed             int
	calls, series, duplicates, dropped int64
	slowest                            string
	slowestSeconds                     float64
	errors                             []string
	// static is the static target scraped, the zero value for a probe.
	static staticTarget
	// types is how each type's read went, a type read several times, for
	// parts of the monitored projects, once (typeStatuses).
	types []typeStatus
	// typesDropped says types was dropped for room (maxTypeRows).
	typesDropped bool
}

// staticTarget is the static target a scrape was of: its name and what it
// was scraped as, its collector and its target as written.
type staticTarget struct{ name, collector, target string }

// typeStatus is how the reads of one type, or one query, of a target's last
// scrape went.
type typeStatus struct {
	name    string
	reads   int
	series  int64
	seconds float64
	err     string
}

var status = struct {
	mu      sync.Mutex
	targets map[targetKey]*targetStatus
	// statics are the static targets in force, by name, as follow was last
	// given them; nil before it was.
	statics map[string]staticTarget
	// types counts the types kept of every target.
	types int
}{targets: map[targetKey]*targetStatus{}}

// gone says the row is of a static target no longer in force: one removed,
// or one the Target Allocator has since given another instance, whose rows
// say how it goes. It is held under status.mu.
func (t *targetStatus) gone() bool {
	return t.static.name != "" && status.statics != nil && status.statics[t.static.name] != t.static
}

// dropLocked drops a row, under status.mu.
func dropLocked(key targetKey) {
	if t := status.targets[key]; t != nil {
		status.types -= len(t.types)
		delete(status.targets, key)
	}
}

// targetKey is a row of the targets table: a collector's target and what
// it reads, its entries' prefixes and types filled, so the targets of one
// regional scoping project and different prefixes are rows of their own.
type targetKey struct{ collector, target, reads string }

// statusNow is the clock of the counts; a test sets it.
var statusNow = hook.New(time.Now)

// recordTarget keeps how a target's last scrape went, and drops the
// targets not scraped for targetStatusTTL, and, past maxTargetRows, those
// scraped longest ago: a row's key holds what a probe's parameters filled,
// which may differ at every probe. static is the static target scraped. A
// row it left under another key, before its parameters changed, goes too.
func recordTarget(key targetKey, doc *document, charged string, static staticTarget) {
	t := &targetStatus{at: statusNow.Get()(), charged: charged, static: static, types: typeStatuses(doc.Types), typesListed: len(doc.Types), typesRead: doc.typesRead(), calls: doc.Calls, series: doc.SeriesReturned, duplicates: doc.Duplicates, dropped: doc.Dropped, errors: slices.Clone(doc.Errors)}
	for _, r := range doc.Types {
		if r.Seconds > t.slowestSeconds {
			t.slowest, t.slowestSeconds = r.Type, r.Seconds
		}
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	for key, other := range status.targets {
		if other.at.Before(t.at.Add(-targetStatusTTL)) || static.name != "" && other.static.name == static.name {
			dropLocked(key)
		}
	}
	dropLocked(key)
	status.targets[key] = t
	status.types += len(t.types)
	for len(status.targets) > maxTargetRows.Get() {
		oldest, _ := fetch.OldestEntry(status.targets, scrapedAt, nil)
		dropLocked(oldest)
	}
	for status.types > maxTypeRows.Get() {
		key, _ := fetch.OldestEntry(status.targets, scrapedAt, func(_ targetKey, t *targetStatus) bool { return len(t.types) > 0 })
		oldest := status.targets[key]
		status.types -= len(oldest.types)
		oldest.types, oldest.typesDropped = nil, true
	}
}

// scrapedAt is when the row's target was last scraped.
func scrapedAt(t *targetStatus) time.Time { return t.at }

// typeStatuses are reads by type, in the order each type first came. A type
// read for several parts of the monitored projects has the series and the
// time of them all, and the first error.
func typeStatuses(reads []typeRead) []typeStatus {
	out := make([]typeStatus, 0, len(reads))
	at := make(map[string]int, len(reads))
	for _, r := range reads {
		i, seen := at[r.Type]
		if !seen {
			i = len(out)
			at[r.Type] = i
			out = append(out, typeStatus{name: r.Type})
		}
		t := &out[i]
		t.reads++
		t.series += int64(r.Series)
		t.seconds += r.Seconds
		if t.err == "" {
			t.err = r.Error
		}
	}
	return out
}

// maxTypeRows bounds the types kept of every target together, those of the
// targets scraped longest ago dropped first; a test sets it.
var maxTypeRows = hook.New(20_000)

// maxTargetRows bounds the targets table, as maxListings the listings; a
// test sets it.
var maxTargetRows = hook.New(10_000)

// targetStatusTTL is how long a target's last scrape is shown: a target
// that discovery no longer finds goes from the page after it.
const targetStatusTTL = 24 * time.Hour

// keepStatus drops the targets of the collectors keep does not keep, and
// those of the static targets not among targets, which are in force now. A
// scrape that ends after its target went leaves a row that is not shown
// (targetStatus.gone), and goes here the next time.
func keepStatus(keep func(collector string) bool, targets []model.StaticTarget) {
	status.mu.Lock()
	defer status.mu.Unlock()
	status.statics = map[string]staticTarget{}
	for i := range targets {
		if t := &targets[i]; keep(t.Collector) {
			status.statics[t.Name] = staticTarget{t.Name, t.Collector, t.Target}
		}
	}
	for key, t := range status.targets {
		if !keep(key.collector) || t.gone() {
			dropLocked(key)
		}
	}
}

// statusSection is the type's section of the status page, nil without a
// gcpmonitoring collector in force.
func statusSection(collectors []model.Collector, now time.Time) *fetch.StatusSection {
	names := map[string]bool{}
	var apis []string
	for i := range collectors {
		if collectors[i].Request.Type == fetch.RequestTypeGCPMonitoring {
			names[collectors[i].Name] = true
			if api := gcpRequest(&collectors[i]).APIURL; !slices.Contains(apis, api) {
				apis = append(apis, api)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	section := &fetch.StatusSection{
		Type:  fetch.RequestTypeGCPMonitoring,
		ID:    "gcpmonitoring",
		Title: statusTitle,
		About: "What the gcpmonitoring collectors read of GCP Cloud Monitoring, and what it is billed by.",
	}
	section.Tables = append(section.Tables, targetsTable(names, now), typesTable(names, now), listingsTable(now), projectsTable(now), rateLimitsTable(apis))
	return section
}

// projectsTable is a row for each project billed in the last hour.
func projectsTable(now time.Time) fetch.StatusTable {
	t := fetch.StatusTable{
		Name:    "projects",
		Title:   "Billing",
		Tab:     callsTab,
		Caption: "The reads of each project billed. Google bills reads by the million series, and a read that returns none as one. Multiply the series a month, estimated from the last hour, by your price a million; the free first million is not taken off. An estimate, not a bill.",
		Columns: []string{"Project billed", "Calls, last minute", "Calls, last hour", "Answered 429, last hour", "Series, last hour", "Series billed a month"},
		Empty:   "No call yet.",
		Compare: compareTexts,
		Sum:     true,
	}
	sums := chargedSums(now)
	for _, project := range model.SortedKeys(sums) {
		minute, hour := sums[project][0], sums[project][1]
		if hour.calls == 0 {
			continue
		}
		month := hour.billed * 24 * 30
		t.Rows = append(t.Rows, []fetch.StatusCell{
			{Text: project}, {Text: strconv.FormatInt(minute.calls, 10)}, {Text: strconv.FormatInt(hour.calls, 10)},
			{Text: strconv.FormatInt(hour.refusals, 10), Bad: hour.refusals > 0}, {Text: strconv.FormatInt(hour.series, 10)},
			{Text: strconv.FormatInt(month, 10)},
		})
	}
	return t
}

// rateLimitsTable is a row for each entry of rate_limits that the calls to
// one of apis are held to: its whole rate, this instance's share and the
// rate it gives, the turns left now, and the calls it held back.
func rateLimitsTable(apis []string) fetch.StatusTable {
	t := fetch.StatusTable{
		Name:    "rate_limits",
		Title:   "Rate limits",
		Tab:     callsTab,
		Caption: "The rate_limits entries that hold these calls: the whole rate, the share of it an exporter has (with share: cluster, the Target Allocator hands it out) and the rate that gives, how many calls may start at once now, and how many waited or were refused.",
		Columns: []string{"Entry", "Rate a second", "Exporter's share", "Its rate a second", "Calls at once now", "Waited, refused"},
		Empty:   "No rate_limits entry holds these calls.",
		Compare: compareTexts,
	}
	seen := map[string]bool{}
	for _, api := range apis {
		u, err := url.Parse(api)
		if err != nil {
			continue
		}
		v, ok := fetch.HostRateLimitOf(u)
		if !ok || seen[v.Name] {
			continue
		}
		seen[v.Name] = true
		share := fetch.StatusCell{Text: "the whole rate", Note: "share: instance"}
		if v.Cluster {
			share = fetch.StatusCell{Text: pagekit.Percent(v.Share), Note: "share: cluster"}
		}
		t.Rows = append(t.Rows, []fetch.StatusCell{
			{Text: v.Name, Note: strings.Join(v.Hosts, ", "), Wide: true},
			{Text: pagekit.Rate(v.RequestsPerSecond)},
			share,
			{Text: pagekit.Rate(v.Rate), Note: fmt.Sprintf("burst %d", v.Burst)},
			{Text: strconv.FormatFloat(math.Floor(max(v.Turns, 0)), 'f', 0, 64)},
			{Text: fmt.Sprintf("%d, %d", v.Waited, v.Refused), Bad: v.Refused > 0},
		})
	}
	return t
}

// targetsTable is a row for each target of the collectors in force that
// was scraped.
func targetsTable(collectors map[string]bool, now time.Time) fetch.StatusTable {
	t := fetch.StatusTable{
		Name:    "targets",
		Title:   "Targets",
		Caption: "The last scrape of each target. Read counts the metric types read of those listed, or the PromQL queries answered of those asked. Weight is what the series suggest for the target in the Target Allocator's static target file: one for each 100 series. Calls are billed to the target's own project unless another is named.",
		Columns: []string{"Collector", "Target", "Last scrape", "Read", "Errors", "Calls", "Series", "Weight", "Duplicates, left out", "Slowest read"},
		Empty:   "No target scraped yet.",
		Key:     []int{0, 1},
		Compare: func(a, b []fetch.StatusCell) int {
			return cmp.Or(strings.Compare(a[0].Text, b[0].Text), compareTargets(a[1].Text, b[1].Text), strings.Compare(a[1].Note, b[1].Note))
		},
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	for _, key := range shownTargetsLocked(collectors) {
		s := status.targets[key]
		target := fetch.StatusCell{Text: key.target, Note: key.reads, Wide: true}
		slowest := fetch.StatusCell{Text: "–"}
		if s.slowest != "" {
			slowest = fetch.StatusCell{Text: s.slowest, Note: took(s.slowestSeconds), Wide: true}
		}
		errs := fetch.StatusCell{Text: strings.Join(s.errors, "\n"), Bad: len(s.errors) > 0 && s.typesRead == 0, Warn: len(s.errors) > 0 && s.typesRead > 0, Long: true}
		// A scrape that read no type, as one that failed, suggests none.
		weight := fetch.StatusCell{Text: "–"}
		if s.typesRead > 0 {
			weight.Text = strconv.FormatInt(weightOf(s.series), 10)
		}
		// Most targets' calls are billed to the target itself: only another
		// project is worth a line.
		calls := fetch.StatusCell{Text: strconv.FormatInt(s.calls, 10)}
		if name, _, err := parseTarget(key.target); err != nil || s.charged != name {
			calls.Note = "billed to " + s.charged
		}
		t.Rows = append(t.Rows, []fetch.StatusCell{
			{Text: key.collector}, target,
			{Text: s.at.UTC().Format(time.RFC3339), Note: pagekit.Age(now.Sub(s.at)) + " ago", At: true},
			{Text: fmt.Sprintf("%d of %d", s.typesRead, s.typesListed)},
			errs, calls,
			{Text: strconv.FormatInt(s.series, 10)},
			weight,
			{Text: fmt.Sprintf("%d, %d", s.duplicates, s.dropped)},
			slowest,
		})
	}
	return t
}

// shownTargetsLocked are the rows of the collectors in force, but those of
// static targets that are not, in the page's order, under status.mu.
func shownTargetsLocked(collectors map[string]bool) []targetKey {
	keys := make([]targetKey, 0, len(status.targets))
	for key, t := range status.targets {
		if collectors[key.collector] && !t.gone() {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b targetKey) int {
		return cmp.Or(strings.Compare(a.collector, b.collector), compareTargets(a.target, b.target), strings.Compare(a.reads, b.reads))
	})
	return keys
}

// maxTypesShown bounds the rows of the types table; a test sets it.
var maxTypesShown = hook.New(1000)

// typesTable is a row for each type, or query, of each target's last scrape:
// first those that failed or are incomplete, then those that returned no
// series, which say why a series is missing, then those with the most.
func typesTable(collectors map[string]bool, now time.Time) fetch.StatusTable {
	t := fetch.StatusTable{
		Name:    "types",
		Title:   "Metric types",
		Caption: "Each metric type, or PromQL query, of each target's last scrape: the series it returned and how long its reads took. Those that failed are first, then those that returned nothing, then those with the most series, which cost the most. A type that is not here was not read: its prefix's listing lacks it, or another shard reads it.",
		Columns: []string{"Metric type or query", "Collector", "Target", "Series", "Took", "Last scrape", "Error"},
		Empty:   "No metric type read yet.",
		Filter:  "Filter: metric type, collector, target or error",
		Noun:    "metric types",
		Compare: compareTypes,
		Key:     []int{0, 1, 2},
	}
	type row struct {
		key  targetKey
		at   time.Time
		read typeStatus
	}
	var rows []row
	dropped := 0
	status.mu.Lock()
	for _, key := range shownTargetsLocked(collectors) {
		s := status.targets[key]
		if s.typesDropped {
			dropped++
		}
		for _, read := range s.types {
			rows = append(rows, row{key, s.at, read})
		}
	}
	status.mu.Unlock()
	slices.SortStableFunc(rows, func(a, b row) int {
		return compareReads(a.read.err != "", b.read.err != "", float64(a.read.series), float64(b.read.series))
	})
	var more []string
	if n := len(rows); n > maxTypesShown.Get() {
		rows = rows[:maxTypesShown.Get()]
		more = append(more, fmt.Sprintf("The first %d of %d are shown.", len(rows), n))
	}
	if dropped > 0 {
		more = append(more, fmt.Sprintf("The types of %d targets, scraped longest ago, are not kept: %d are, over all targets.", dropped, maxTypeRows.Get()))
	}
	t.More = strings.Join(more, " ")
	number := func(v float64) *float64 { return &v }
	for _, r := range rows {
		series := fetch.StatusCell{Text: strconv.FormatInt(r.read.series, 10), Num: number(float64(r.read.series))}
		duration := fetch.StatusCell{Text: took(r.read.seconds), Num: number(r.read.seconds)}
		if r.read.reads > 1 {
			duration.Note = fmt.Sprintf("in %d reads", r.read.reads)
		}
		t.Rows = append(t.Rows, []fetch.StatusCell{
			{Text: r.read.name, Wide: true}, {Text: r.key.collector}, {Text: r.key.target, Wide: true}, series, duration,
			{Text: r.at.UTC().Format(time.RFC3339), Note: pagekit.Age(now.Sub(r.at)) + " ago", At: true, Num: number(float64(r.at.Unix()))},
			{Text: r.read.err, Bad: r.read.err != "" && r.read.series == 0, Warn: r.read.err != "" && r.read.series > 0, Long: true},
		})
	}
	return t
}

// compareReads orders the reads of two types: those that failed first, then
// those that returned nothing, then those with the most series.
func compareReads(failedA, failedB bool, seriesA, seriesB float64) int {
	rank := func(failed bool, series float64) int {
		switch {
		case failed:
			return 0
		case series == 0:
			return 1
		}
		return 2
	}
	return cmp.Or(cmp.Compare(rank(failedA, seriesA), rank(failedB, seriesB)), cmp.Compare(seriesB, seriesA))
}

// compareTypes orders rows of the types table as compareReads does.
func compareTypes(a, b []fetch.StatusCell) int {
	series := func(row []fetch.StatusCell) float64 {
		if row[3].Num == nil {
			return 0
		}
		return *row[3].Num
	}
	return compareReads(a[6].Text != "", b[6].Text != "", series(a), series(b))
}

// compareTexts orders rows by the texts of their first two cells.
func compareTexts(a, b []fetch.StatusCell) int {
	return cmp.Or(strings.Compare(a[0].Text, b[0].Text), strings.Compare(a[1].Text, b[1].Text))
}

// compareTargets orders targets by name, and the shards of one by number.
func compareTargets(a, b string) int {
	nameA, partA, errA := parseTarget(a)
	nameB, partB, errB := parseTarget(b)
	if errA != nil || errB != nil {
		return strings.Compare(a, b)
	}
	return cmp.Or(strings.Compare(nameA, nameB), cmp.Compare(partA.Count, partB.Count), cmp.Compare(partA.Index, partB.Index))
}

// took is how long a read took, to the millisecond, or to a hundredth of a
// second from one second on.
func took(seconds float64) string {
	d := time.Duration(seconds * float64(time.Second))
	switch {
	case d < time.Millisecond:
		return "<1ms"
	case d < time.Second:
		return pagekit.Duration(d.Round(time.Millisecond))
	}
	return pagekit.Duration(d.Round(10 * time.Millisecond))
}

// weightOf is the weight a target's series suggest for the Target
// Allocator: one for each 100 series a scrape, rounded up, from 1 to the
// allocator's most, 1000.
func weightOf(series int64) int64 { return min(max((series+99)/100, 1), 1000) }

// listingsTable is a row for each listing kept.
func listingsTable(now time.Time) fetch.StatusTable {
	t := fetch.StatusTable{
		Name:    "listings",
		Title:   "Listings",
		Caption: "The metric types found under each prefix, kept and shared by the collectors and targets that read it, the descriptors of types read alone, and the projects a scoping project monitors, where shard_by splits them. One past its expiry is listed again at the next scrape that needs it. A listing that fails to refresh stays in force until one succeeds.",
		Columns: []string{"Project", "Prefix or type", "Found", "Listed", "Expires", "Last failure"},
		Empty:   "No listing kept.",
		Compare: compareTexts,
	}
	listings.mu.Lock()
	defer listings.mu.Unlock()
	keys := make([]listingKey, 0, len(listings.kept))
	for key := range listings.kept {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b listingKey) int {
		return strings.Compare(a.name+"\x00"+a.prefix+"\x00"+a.credentials, b.name+"\x00"+b.prefix+"\x00"+b.credentials)
	})
	for _, key := range keys {
		l := listings.kept[key]
		what := fetch.StatusCell{Text: key.prefix, Wide: true}
		if key.activeOnly {
			what.Note = "active only"
		}
		found := len(l.types)
		if key.projects {
			what, found = fetch.StatusCell{Text: "monitored projects"}, len(l.projects)
		}
		expires := fetch.StatusCell{Text: l.expires.UTC().Format(time.RFC3339), Note: statusviews.AgeNote(l.expires, now), At: true}
		failure := fetch.StatusCell{Text: "–"}
		if l.err != "" {
			failure = fetch.StatusCell{Text: l.err, Note: l.failed.UTC().Format(time.RFC3339), Bad: true, Long: true}
		}
		t.Rows = append(t.Rows, []fetch.StatusCell{
			{Text: key.name}, what, {Text: strconv.Itoa(found)},
			{Text: l.listed.UTC().Format(time.RFC3339), Note: pagekit.Age(now.Sub(l.listed)) + " ago", At: true},
			expires, failure,
		})
	}
	return t
}
