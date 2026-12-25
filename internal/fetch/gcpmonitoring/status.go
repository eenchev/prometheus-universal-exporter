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
)

// What the status page's Cloud Monitoring section shows: the calls and
// series of each project charged, over the last minute and hour, and the
// series billed in a month at that rate, the unit Google bills a read by,
// which a reader multiplies by the price they pay: the page names no
// price, which would go stale or be another's; the rate limits the calls
// are held to; each target's last scrape; and the listings kept.

// targetStatus is a target's last scrape.
type targetStatus struct {
	at                                 time.Time
	charged                            string
	typesRead, typesListed             int
	calls, series, duplicates, dropped int64
	slowest                            string
	slowestSeconds                     float64
	errors                             []string
}

var status = struct {
	mu      sync.Mutex
	targets map[targetKey]*targetStatus
}{targets: map[targetKey]*targetStatus{}}

// targetKey is a row of the targets table: a collector's target and what
// it reads, its entries' prefixes and types filled, so the targets of one
// regional scoping project and different prefixes are rows of their own.
type targetKey struct{ collector, target, reads string }

// statusNow is the clock of the counts; a test sets it.
var statusNow = hook.New(time.Now)

// recordTarget keeps how a target's last scrape went, and drops the
// targets not scraped for targetStatusTTL, and, past maxTargetRows, those
// scraped longest ago: a row's key holds what a probe's parameters filled,
// which may differ at every probe.
func recordTarget(key targetKey, doc *document, charged string) {
	t := &targetStatus{at: statusNow.Get()(), charged: charged, typesListed: len(doc.Types), typesRead: doc.typesRead(), calls: doc.Calls, series: doc.SeriesReturned, duplicates: doc.Duplicates, dropped: doc.Dropped, errors: slices.Clone(doc.Errors)}
	for _, r := range doc.Types {
		if r.Seconds > t.slowestSeconds {
			t.slowest, t.slowestSeconds = r.Type, r.Seconds
		}
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	for key, other := range status.targets {
		if other.at.Before(t.at.Add(-targetStatusTTL)) {
			delete(status.targets, key)
		}
	}
	status.targets[key] = t
	for len(status.targets) > maxTargetRows.Get() {
		var oldest targetKey
		var at time.Time
		for key, other := range status.targets {
			if at.IsZero() || other.at.Before(at) {
				oldest, at = key, other.at
			}
		}
		delete(status.targets, oldest)
	}
}

// maxTargetRows bounds the targets table, as maxListings the listings; a
// test sets it.
var maxTargetRows = hook.New(10_000)

// targetStatusTTL is how long a target's last scrape is shown: a target
// that discovery no longer finds goes from the page after it.
const targetStatusTTL = 24 * time.Hour

// keepStatus drops the targets of the collectors keep does not keep.
func keepStatus(keep func(collector string) bool) {
	status.mu.Lock()
	defer status.mu.Unlock()
	for key := range status.targets {
		if !keep(key.collector) {
			delete(status.targets, key)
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
		Title: "GCP Cloud Monitoring",
		About: "What this instance's gcpmonitoring collectors read of GCP Cloud Monitoring, and what it is billed by.",
	}
	section.Tables = append(section.Tables, projectsTable(now), rateLimitsTable(apis), targetsTable(names, now), listingsTable(now))
	return section
}

// projectsTable is a row for each project billed in the last hour.
func projectsTable(now time.Time) fetch.StatusTable {
	t := fetch.StatusTable{
		Name:    "projects",
		Title:   "Billing",
		Caption: "What this instance reads of each project billed. Google bills reads by the million series, and a read that returns none as one. Multiply the series a month, estimated from the last hour, by your price a million; the free first million is not taken off. An estimate, not a bill.",
		Columns: []string{"Project billed", "Calls, last minute", "Calls, last hour", "Answered 429, last hour", "Series, last hour", "Series billed a month"},
		Empty:   "No call yet.",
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
		Caption: "The rate_limits entries that hold these calls: the whole rate, the share of it this instance has (with share: cluster, the Target Allocator hands it out) and the rate that gives, how many calls may start at once now, and how many waited or were refused.",
		Columns: []string{"Entry", "Rate a second", "This instance's share", "Its rate a second", "Calls at once now", "Waited, refused"},
		Empty:   "No rate_limits entry holds these calls.",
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
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	keys := make([]targetKey, 0, len(status.targets))
	for key := range status.targets {
		if collectors[key.collector] {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b targetKey) int {
		return cmp.Or(strings.Compare(a.collector, b.collector), compareTargets(a.target, b.target), strings.Compare(a.reads, b.reads))
	})
	for _, key := range keys {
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

// compareTargets orders targets by name, and the shards of one by number.
func compareTargets(a, b string) int {
	nameA, partA, errA := parseTarget(a)
	nameB, partB, errB := parseTarget(b)
	if errA != nil || errB != nil {
		return strings.Compare(a, b)
	}
	return cmp.Or(strings.Compare(nameA, nameB), cmp.Compare(partA.count, partB.count), cmp.Compare(partA.index, partB.index))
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
		Caption: "The metric types found under each prefix, kept and shared by the collectors and targets that read it, the descriptors of types read alone, and the projects a scoping project monitors, where shard_by splits them. A listing that fails to refresh stays in force until one succeeds.",
		Columns: []string{"Project", "Prefix or type", "Found", "Listed", "Expires", "Last failure"},
		Empty:   "No listing kept.",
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
		expires := fetch.StatusCell{Text: "in " + pagekit.Age(l.expires.Sub(now))}
		if !now.Before(l.expires) {
			expires = fetch.StatusCell{Text: "expired", Note: "listed again at the next scrape"}
		}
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
