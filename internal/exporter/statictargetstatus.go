package exporter

import (
	"cmp"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The status page, at the static targets path followed by /status, shows
// how each static target's last scrape went and the probes the exporter
// answered lately (recentprobes.go), for people who have no Prometheus to
// ask. For a static target it shows when its last scrape began and how long
// it took; whether it succeeded, came from the cache, failed and served a
// stale result, or was skipped by failure_backoff; the error of the last
// failed scrape; and whether the target is backing off. ?format=json serves
// the same as JSON, and ?format=fragment serves only the page's content
// section, which the page fetches to refresh itself (statusrefresh.go).
//
// It shows only what the static targets endpoint's series, the self-metrics
// and the exporter's log already show, to whoever may read the endpoints:
// the same Basic Auth protects it. A target is shown as its health series
// and the log show it (fetch.DisplayTarget), with any credential in it
// withheld. An error is shown as the log has it: the URLs it quotes are
// redacted (redact.URLErrors, which the fetch has mostly done already),
// it is masked again for anything that reads as a credential, a URL's
// userinfo included (redact.Text), and it is cut to
// model.MaxFailureBytes. A probe's error is shown by the same rule
// (shownStatusError), and so is a panic's, as a fixed text; the panic itself
// is only in the log. What an error holds for the operator alone is shown
// only with web.ui.debug: full. Below that, it is shown as the probe's caller
// is answered.
//
// What is kept of each static target is one record, replaced by its next
// scrape, so the page holds no more records than there are targets. What is
// kept of the probes is bounded separately (recentprobes.go). The path is
// under the static targets path, so it needs no flag of its own and moves
// with --web.static-targets-path. That path was the static targets' alone,
// and both flags and the chart already keep the self-metrics off it.
//
// The page is served with or without static targets: the recent probes are
// there either way, and most exporters have no static target. The same goes
// for its OTLP section (otlpstatuspage.go), which says so when OTLP export
// is off.

// staticTargetsStatusSuffix follows the static targets path to make the
// status page's.
const staticTargetsStatusSuffix = "/status"

// staticTargetsStatusEndpoint is the path of the status page.
func (s *Server) staticTargetsStatusEndpoint() string {
	return s.staticTargetsEndpoint() + staticTargetsStatusSuffix
}

// errScrapePanicked is the failure of a scrape or a probe that panicked, as
// the status page shows it and a probe answers it: the panic and its stack
// are in the log.
var errScrapePanicked = errors.New("the scrape panicked; the exporter's log has the panic")

// staticScrapeStatus is how one scrape of a static target went, as it ends.
type staticScrapeStatus struct {
	// collector and target are the target's definition the scrape was of.
	collector, target string
	started           time.Time
	duration          time.Duration
	ok                bool
	// err is why the scrape failed; skipped says failure_backoff kept it
	// from the target, stale that a stale result was served for it, cached
	// that the result came from the response cache.
	err                    error
	skipped, stale, cached bool
	// partial says what a scrape that succeeded could not read
	// (model.MetricSet.Partial), "" for a whole one.
	partial string
	// backoffKey is the key failure_backoff tells the target apart by,
	// empty without failure_backoff.
	backoffKey string
}

// staticTargetStatus is what the status page keeps of a target: its last
// scrape, and of its failures the run it is in and the last one's error.
type staticTargetStatus struct {
	last staticScrapeStatus
	// errorText is the shown error of the last failed scrape, which began
	// at failedAt. failures counts the consecutive failed scrapes up to the
	// last one, 0 when it succeeded. A scrape skipped by failure_backoff
	// changes neither: it leaves both as they were.
	errorText string
	failedAt  time.Time
	failures  int
	// callerText is errorText as a probe's caller is answered, whatever
	// web.ui.debug is: what the Target Allocator is told.
	callerText string
	// recent are the last recentProbesPerKey scrapes, oldest first, for
	// the row's strip: a target that fails now and then reads apart from
	// one that failed once. Each keeps its start, length and result alone.
	recent []staticRecentScrape
}

// staticRecentScrape is one scrape of a target's strip.
type staticRecentScrape struct {
	started  time.Time
	duration time.Duration
	result   string
}

// staticResult is the result a scrape that ended with status shows.
func staticResult(status staticScrapeStatus) string {
	switch {
	case status.ok && status.partial != "":
		return statusPartial
	case status.ok:
		return statusSuccess
	case status.skipped:
		return statusBackoff
	case status.stale:
		return statusStale
	}
	return statusFailed
}

// noteStaticStatusLocked records status as the last scrape of the target
// name, under staticMu. Only the text of an error is kept, shown as the
// page shows it, so no error value, and nothing it holds on to, outlives
// the scrape.
func (s *Server) noteStaticStatusLocked(name string, status staticScrapeStatus) {
	if s.staticStatus == nil {
		s.staticStatus = map[string]*staticTargetStatus{}
	}
	st := s.staticStatus[name]
	if st == nil || st.last.collector != status.collector || st.last.target != status.target {
		// A target whose collector or address changed starts again: the
		// failures of what it was are not its own.
		st = &staticTargetStatus{}
		s.staticStatus[name] = st
	}
	switch {
	case status.ok:
		st.failures = 0
	case status.skipped:
		// A scrape that failure_backoff kept from the target tried nothing.
		// The error shown stays that of the last scrape that did try, which
		// is why the target is backed off from. The run of failures counts the
		// scrapes that failed, which the backoff counts separately.
	default:
		st.failures++
		st.errorText = s.shownStatusError(status.err)
		st.callerText = callerStatusError(status.err)
		st.failedAt = status.started
	}
	status.err = nil
	st.last = status
	if len(st.recent) == recentProbesPerKey {
		st.recent = append(st.recent[:0:0], st.recent[1:]...)
	}
	st.recent = append(st.recent, staticRecentScrape{started: status.started, duration: status.duration, result: staticResult(status)})
}

// shownStatusError returns err as the status page shows it. The page is
// readable by whoever may call /probe, behind the same Basic Auth. So what
// an error holds for the operator alone (model.WithOperatorDetail) is shown
// as the probe's caller is answered (model.CallerText), unless web.ui.debug
// is full, the level that already shows those callers what a target
// answers. The caller's text is taken before the error is bounded, because
// bounding keeps only the error's text and would lose the mark.
func (s *Server) shownStatusError(err error) string {
	if err == nil || s.debugLevel() < DebugFull {
		return callerStatusError(err)
	}
	return shownFailureText(boundedTripFailure(redact.URLErrors(err)).Error())
}

// callerStatusError is err as shownStatusError shows it below web.ui.debug
// full.
func callerStatusError(err error) string {
	if err == nil {
		return "the scrape failed"
	}
	err = &callerShownError{text: model.CallerText(err), err: err}
	return shownFailureText(boundedTripFailure(redact.URLErrors(err)).Error())
}

// callerShownError is err with the text a probe's caller is answered: what
// it wraps stays readable, so that its URLs are still redacted.
type callerShownError struct {
	text string
	err  error
}

func (e *callerShownError) Error() string { return e.text }

func (e *callerShownError) Unwrap() error { return e.err }

// staticStatusScrape is one scrape of a row's strip, in the JSON and as a
// mark of the strip: ✓ success, ✗ failed, ~ stale result served, …
// skipped by backoff, ! partial, as the recent probes' strip marks them.
type staticStatusScrape struct {
	At       string  `json:"at"`
	Duration float64 `json:"duration_seconds"`
	Result   string  `json:"result"`
	Mark     string  `json:"-"`
	Good     bool    `json:"-"`
}

// stripText describes a strip of the results of scrapes or probes (noun),
// oldest first, for a screen reader. Its marks, ✓ and ✗, read as symbols
// one at a time, say nothing of what they stand for. So the strip is told
// as how many of each result it holds, in the order each first came, and
// how the latest went: "last 3 scrapes, oldest first: 2 success,
// 1 failed; the latest failed". It is empty for no strip.
func stripText(results []string, noun string) string {
	if len(results) == 0 {
		return ""
	}
	counts := map[string]int{}
	var order []string
	for _, r := range results {
		if counts[r] == 0 {
			order = append(order, r)
		}
		counts[r]++
	}
	parts := make([]string, len(order))
	for i, r := range order {
		parts[i] = strconv.Itoa(counts[r]) + " " + r
	}
	text := "last " + strconv.Itoa(len(results)) + " " + noun
	if len(results) != 1 {
		text += "s, oldest first"
	}
	return text + ": " + strings.Join(parts, ", ") + "; the latest " + results[len(results)-1]
}

// staticMark is the strip's mark of a scrape with result.
func staticMark(result string) string {
	switch result {
	case statusSuccess:
		return "✓"
	case statusPartial:
		return "!"
	case statusStale:
		return "~"
	case statusBackoff:
		return "…"
	}
	return "✗"
}

// The results a row shows, which the Target Allocator is told of too.
const (
	statusSuccess    = allocapi.ResultSuccess
	statusPartial    = allocapi.ResultPartial
	statusFailed     = allocapi.ResultFailed
	statusStale      = allocapi.ResultStale
	statusBackoff    = allocapi.ResultBackoff
	statusNotScraped = allocapi.ResultNotScraped
)

// staticStatusRow is one target's row, and its object in the JSON.
type staticStatusRow struct {
	Name string `json:"name"`
	// DiscoveredBy is the discovered_targets entry or discovery rule that
	// made the target, nil for one the file writes.
	DiscoveredBy  *config.TargetOrigin `json:"discovered_by,omitempty"`
	Collector     string               `json:"collector"`
	Target        string               `json:"target"`
	Labels        map[string]string    `json:"labels"`
	Interval      string               `json:"interval"`
	ExportViaOTLP bool                 `json:"export_via_otlp"`
	Result        string               `json:"result"`
	Failing       bool                 `json:"failing"`
	LastScrape    string               `json:"last_scrape,omitempty"`
	LastScrapeAge *float64             `json:"last_scrape_age_seconds,omitempty"`
	Duration      *float64             `json:"duration_seconds,omitempty"`
	Cached        bool                 `json:"cached"`
	Stale         bool                 `json:"stale"`
	Failures      int                  `json:"consecutive_failures"`
	// Partial says what the last scrape could not read, of one that
	// succeeded with the rest.
	Partial        string `json:"partial,omitempty"`
	LastError      string `json:"last_error,omitempty"`
	LastErrorAt    string `json:"last_error_at,omitempty"`
	Backoff        string `json:"backoff,omitempty"`
	BackoffUntil   string `json:"backoff_until,omitempty"`
	BackoffTrial   bool   `json:"backoff_trial"`
	BackoffFailure int    `json:"backoff_failures,omitempty"`
	// LastErrorRecovered, given with LastError alone, says the last error
	// is of a scrape before the last, which succeeded: the error is kept,
	// so that a failure in the night can still be read in the morning, but
	// the target is past it.
	LastErrorRecovered *bool `json:"last_error_recovered,omitempty"`
	// Recent are its last scrapes, oldest first, as the strip shows them.
	Recent []staticStatusScrape `json:"recent"`
	// Chain is the workflow diagram of the last scrape of a target whose
	// collector makes a chain, "" for another (chaindiagram.go).
	Chain template.HTML `json:"-"`
	// PartialCount is how much of a partial scrape was read, such as "11 of
	// 53 read", the start of Partial.
	PartialCount string `json:"-"`
	// LabelText, Age and DurationText are the row's values as the page
	// writes them.
	LabelText    string `json:"-"`
	Age          string `json:"-"`
	DurationText string `json:"-"`
	// LastErrorAge is how long ago the last error's scrape began, as the
	// page writes it.
	LastErrorAge string `json:"-"`
	// IntervalSeconds, ScrapedAt (Unix seconds, 0 before the first scrape)
	// and RecentBad (the strip's scrapes that were not a success) are the
	// values the page's script sorts the row's numbers by. Match is the text
	// its filter matches: name, collector, target, labels and result, one
	// per line.
	IntervalSeconds float64 `json:"-"`
	// StripText is the strip as a screen reader is told it (stripText).
	StripText string `json:"-"`
	ScrapedAt int64  `json:"-"`
	RecentBad int    `json:"-"`
	Match     string `json:"-"`
}

// staticStatusPage is the page, and the JSON: the static targets, then the
// recent probes, then the OTLP export.
type staticStatusPage struct {
	GeneratedAt string `json:"generated_at"`
	// Allocator says the targets are those the allocator gave this
	// replica, in allocator mode, and not every target there is.
	Allocator bool `json:"allocator_mode"`
	// Bundle is, in allocator mode, the member this replica is, the
	// allocator's view of it and the bundle in force.
	Bundle     *allocatorBundleStatus `json:"allocator,omitempty"`
	Total      int                    `json:"targets"`
	Failing    int                    `json:"failing"`
	NotScraped int                    `json:"not_yet_scraped"`
	// Partial is how many targets' last scrape succeeded without all it was
	// to read.
	Partial int               `json:"partial"`
	Rows    []staticStatusRow `json:"static_targets"`
	// Filter is ?filter=, the text the rows are cut to, Matching how many
	// targets hold it, and More says that the page lists fewer: with tens of
	// thousands, a page of them all took seconds to make and to draw.
	// FilterKeeps are the page's other parameters, which its form sends again.
	Filter      string          `json:"-"`
	Matching    int             `json:"-"`
	More        bool            `json:"-"`
	FilterKeeps []pagekit.Param `json:"-"`
	// ProbeKeys is how many keys the recent probes have, FailingProbes how
	// many of them failed their latest probe.
	ProbeKeys     int              `json:"probe_keys"`
	FailingProbes int              `json:"failing_probe_keys"`
	Probes        []probeStatusRow `json:"probes"`
	// Chains are the chained collectors' last trips (chainStatusRows).
	Chains []chainStatusRow `json:"chains,omitempty"`
	// TypeSections are the request types' own sections, such as
	// gcpmonitoring's Cloud Monitoring (fetch.RequestType.Status).
	TypeSections []fetch.StatusSection `json:"type_sections,omitempty"`
	// DiscoverySources are the discovery sources of the static target file,
	// its discovered_targets entries' and its observers, and Rules its
	// discovery rules, in a build that has them (docs/DISCOVERY-RULES.md).
	// DiscoveryLeftOut is what the targets in force left out of what they
	// found, a sentence each, LeftOutShown as many of them as the page
	// lists, and DiscoveryFailing the sources failing, as the page names
	// them.
	DiscoverySources []discoverySourceRow   `json:"discovery_sources,omitempty"`
	Rules            []discovery.RuleStatus `json:"rules,omitempty"`
	DiscoveryLeftOut []string               `json:"discovery_left_out,omitempty"`
	LeftOutShown     []string               `json:"-"`
	DiscoveryFailing []string               `json:"-"`
	// ExplainRule and ExplainEndpoint are the rule and the endpoint's key
	// the page was asked to explain (?rule=&endpoint=), which its form
	// keeps, and Explanation what the rule makes of the endpoint, or
	// UnknownRule that the file has no such rule.
	ExplainRule, ExplainEndpoint string           `json:"-"`
	Explanation                  *ruleExplanation `json:"-"`
	UnknownRule                  bool             `json:"-"`
	// ExplainKeeps are the page's other parameters, such as refresh, which
	// its explanation form sends again, so that asking keeps them.
	ExplainKeeps []pagekit.Param `json:"-"`
	// OTLP is how OTLP exports are going.
	OTLP otlpStatusSection `json:"otlp"`
	// PerKey and MaxKeys are the bounds of the recent probes, as the page
	// says them.
	PerKey  int `json:"-"`
	MaxKeys int `json:"-"`
	// StaticTargetsPath is the static targets endpoint. SeriesLink is the
	// endpoint relative to the page, which is served at its path followed
	// by /status. A target's name links to the endpoint narrowed to it
	// (?targets=), so the link holds behind a proxy that serves the
	// exporter under a prefix, as the bar's links do. DebugLinks says
	// web.ui.debug is full; then a scraped target's row also links its
	// debug scrape (?debug=).
	StaticTargetsPath string `json:"-"`
	SeriesLink        string `json:"-"`
	DebugLinks        bool   `json:"-"`
	// CollectorsLink is the collectors page relative to this one: each
	// row's collector links its section there, #collector-<name>.
	CollectorsLink string `json:"-"`
	// Chrome is the page's bar (pagechrome.go); the content section, which
	// a refresh swaps in, has none.
	Chrome pageChrome `json:"-"`
	// Refresh is the page's refresh controls (statusrefresh.go).
	Refresh statusRefreshControl `json:"-"`
	// AllViaOTLP says every static target is exported over OTLP, which the
	// page then says once rather than on each row. ProbesFirst opens the
	// targets' card on the probes, as without a static target.
	AllViaOTLP  bool `json:"-"`
	ProbesFirst bool `json:"-"`
	// View is the page of its own that is shown in place of the status,
	// nil for the status (statusviews.go).
	View *statusView `json:"-"`
}

// discoverySourceRow is a source as the status page shows it: its status,
// how long ago it last answered and how soon it is asked again ("now" when
// due), and, of an
// entry's source, how many targets in force the entry made.
type discoverySourceRow struct {
	config.DiscoverySourceStatus
	Age, NextIn  string `json:"-"`
	EntryTargets int    `json:"-"`
}

// discoveryStatus puts the static target file's discovery in page: its
// sources, rules, what was left out and the sources failing.
func (s *Server) discoveryStatus(page *staticStatusPage, origins map[string]config.TargetOrigin, now time.Time) {
	page.Rules = s.manager.RulesStatus()
	sources, leftOut := s.manager.DiscoveryStatus()
	made := map[string]int{}
	for _, o := range origins {
		if o.Kind == config.OriginEntry {
			made[o.Name]++
		}
	}
	for _, src := range sources {
		row := discoverySourceRow{DiscoverySourceStatus: src}
		if src.Kind == discovery.FileStatic {
			row.EntryTargets = made[src.Owner]
		}
		if at, err := time.Parse(time.RFC3339, src.LastSuccess); err == nil {
			row.Age = shortDuration(max(now.Sub(at), 0))
		}
		if at, err := time.Parse(time.RFC3339, src.NextAsk); err == nil {
			row.NextIn = "now"
			if at.After(now) {
				row.NextIn = shortDuration(at.Sub(now))
			}
		}
		if src.Result == discovery.ResultFailing {
			page.DiscoveryFailing = append(page.DiscoveryFailing, sourceName(src))
		}
		page.DiscoverySources = append(page.DiscoverySources, row)
	}
	page.DiscoveryLeftOut = leftOut
	page.LeftOutShown = leftOut[:min(len(leftOut), leftOutShown)]
}

// sourceName names a source as the pages do: an entry's as entry/source, an
// observer by its name.
func sourceName(src config.DiscoverySourceStatus) string {
	if src.Kind != discovery.FileStatic {
		return src.Name
	}
	return src.Owner + "/" + src.Name
}

// leftOutShown bounds the sentences of what discovery left out that the
// page lists; the JSON has them all.
const leftOutShown = 20

// lastScrapesLocked is what is kept of the last scrapes of target, nil when it
// has none as it is now configured. The caller holds staticMu.
func (s *Server) lastScrapesLocked(target *model.StaticTarget) *staticTargetStatus {
	st := s.staticStatus[target.Name]
	if st == nil || st.last.collector != target.Collector || st.last.target != target.Target {
		return nil
	}
	return st
}

// failingStaticTargets counts those of targets whose last scrape failed, as
// the status page does.
func (s *Server) failingStaticTargets(targets []model.StaticTarget) int {
	s.staticMu.Lock()
	defer s.staticMu.Unlock()
	failing := 0
	for i := range targets {
		if st := s.lastScrapesLocked(&targets[i]); st != nil && !st.last.ok {
			failing++
		}
	}
	return failing
}

// staticStatusLimit is the most static targets the page lists, as many as a
// list of the allocator's (allocator.MemberViewLimit). The JSON has them all.
const staticStatusLimit = 1000

// staticStatuses is the record of the last scrapes of each of targets, nil for
// one not yet scraped. They are copied under the lock and read after it: the
// backoff state is under a lock of its own, which is never taken under this
// one.
func (s *Server) staticStatuses(targets []model.StaticTarget) []*staticTargetStatus {
	statuses := make([]*staticTargetStatus, len(targets))
	s.staticMu.Lock()
	defer s.staticMu.Unlock()
	for i := range targets {
		if st := s.lastScrapesLocked(&targets[i]); st != nil {
			kept := *st
			kept.recent = slices.Clone(st.recent)
			statuses[i] = &kept
		}
	}
	return statuses
}

// listTargets counts the targets by the result of their last scrape and is
// those the page lists, by index and in the page's order: those that hold its
// Filter, limit of them at most when limit is not 0. shown is a target's
// address as the page has it.
func (page *staticStatusPage) listTargets(targets []model.StaticTarget, statuses []*staticTargetStatus, shown func(*model.StaticTarget) string, limit int) []int {
	listed := make([]int, 0, len(targets))
	results := make([]string, len(targets))
	needle := strings.ToLower(page.Filter)
	for i := range targets {
		target := &targets[i]
		results[i] = statusNotScraped
		if st := statuses[i]; st != nil {
			results[i] = staticResult(st.last)
			if !st.last.ok {
				page.Failing++
			}
		}
		switch results[i] {
		case statusNotScraped:
			page.NotScraped++
		case statusPartial:
			page.Partial++
		}
		if needle == "" || strings.Contains(strings.ToLower(staticMatchText(target, shown(target), results[i])), needle) {
			listed = append(listed, i)
		}
	}
	page.Matching = len(listed)
	// Failing targets first, then the partial ones, then the rest, each by
	// name.
	rank := func(i int) int {
		switch {
		case statuses[i] != nil && !statuses[i].last.ok:
			return 0
		case results[i] == statusPartial:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(listed, func(a, b int) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(targets[a].Name, targets[b].Name))
	})
	if limit > 0 && len(listed) > limit {
		listed, page.More = listed[:limit], true
	}
	return listed
}

// staticStatusPageFor builds the page of targets, those in force with cfg,
// as of now, with a row for those that hold filter, limit of them at most
// when limit is not 0.
func (s *Server) staticStatusPageFor(cfg *model.Config, targets []model.StaticTarget, filter string, limit int, now time.Time) staticStatusPage {
	collectors := make(map[string]*model.Collector, len(cfg.Collectors))
	for i := range cfg.Collectors {
		collectors[cfg.Collectors[i].Name] = &cfg.Collectors[i]
	}
	page := staticStatusPage{
		GeneratedAt:       now.UTC().Format(time.RFC3339),
		Allocator:         s.allocatorStatus != nil,
		Total:             len(targets),
		StaticTargetsPath: s.staticTargetsEndpoint(),
		SeriesLink:        "../" + path.Base(s.staticTargetsEndpoint()),
		DebugLinks:        s.debugLevel() >= DebugFull,
		CollectorsLink:    rootLink(s.staticTargetsStatusEndpoint()) + relativeLink(pageCollectors),
		PerKey:            recentProbesPerKey,
		MaxKeys:           recentProbeKeys,
		Filter:            strings.TrimSpace(filter),
	}
	if s.allocatorStatus != nil {
		page.Bundle = allocatorBundleFor(s.allocatorStatus(), s.manager.Generation(), now)
	}
	page.Chains = s.chainStatusRows(cfg, now)
	page.TypeSections = fetch.StatusSections(cfg.Collectors, now)
	origins := config.TargetOrigins(s.manager.StaticTargetFile())
	s.discoveryStatus(&page, origins, now)
	page.Probes = s.probeRowsAt(now)
	page.ProbeKeys = len(page.Probes)
	for i := range page.Probes {
		if page.Probes[i].Failing {
			page.FailingProbes++
		}
	}
	statuses := s.staticStatuses(targets)
	exported := 0
	for i := range targets {
		if targets[i].ExportViaOTLP {
			exported++
		}
	}
	page.OTLP = s.otlpStatusSectionFor(cfg.OTLP, exported, now)
	page.AllViaOTLP = len(targets) > 0 && exported == len(targets)
	page.ProbesFirst = len(targets) == 0 && page.ProbeKeys > 0
	shown := func(target *model.StaticTarget) string {
		if c := collectors[target.Collector]; c != nil {
			return fetch.DisplayTarget(c, target.Target)
		}
		return fetch.DisplayTarget(&model.Collector{}, target.Target)
	}
	listed := page.listTargets(targets, statuses, shown, limit)
	page.Rows = make([]staticStatusRow, 0, len(listed))
	for _, i := range listed {
		target := &targets[i]
		row := staticStatusRow{
			Name: target.Name, Collector: target.Collector, Target: shown(target),
			Labels:        map[string]string{},
			Interval:      time.Duration(target.Interval).String(),
			ExportViaOTLP: target.ExportViaOTLP,
			Result:        statusNotScraped,
			Recent:        []staticStatusScrape{},
		}
		if o, ok := origins[target.Name]; ok {
			row.DiscoveredBy = &o
		}
		for name, value := range target.Labels {
			// A label written "" is the label left out (withTargetLabels).
			if value != "" {
				row.Labels[name] = value
			}
		}
		row.LabelText = staticLabelText(target)
		if trip, ok := s.chains.ofTarget(target.Name); ok {
			// The workflow of the target's last scrape that made its
			// chain; one answered from the cache since is one grey block.
			options := chainDiagramOptions{}
			if st := statuses[i]; st != nil && st.last.cached {
				options.cached = trip.at
			}
			row.Chain = chainDiagram(trip.report, options)
		}
		if st := statuses[i]; st != nil {
			s.showLastScrape(&row, target.Collector, st, now)
		}
		row.IntervalSeconds = time.Duration(target.Interval).Seconds()
		results := make([]string, len(row.Recent))
		for i, r := range row.Recent {
			results[i] = r.Result
		}
		row.StripText = stripText(results, "scrape")
		for _, r := range row.Recent {
			if !r.Good {
				row.RecentBad++
			}
		}
		row.Match = staticMatchText(target, row.Target, row.Result)
		page.Rows = append(page.Rows, row)
	}
	return page
}

// staticLabelText is a target's labels as the page writes them.
func staticLabelText(target *model.StaticTarget) string {
	var labels []string
	for _, name := range model.SortedKeys(target.Labels) {
		if value := target.Labels[name]; value != "" {
			labels = append(labels, name+"="+value)
		}
	}
	return strings.Join(labels, ", ")
}

// staticMatchText is what a filter of the static targets matches of one,
// shown and with a result as its row has them: ?filter=, and as it is typed
// the page's box.
func staticMatchText(target *model.StaticTarget, shown, result string) string {
	return strings.Join([]string{target.Name, target.Collector, shown, staticLabelText(target), result}, "\n")
}

// showLastScrape fills row with what st says of the target's last scrape, as
// of now, and of its collector's backoff for it.
func (s *Server) showLastScrape(row *staticStatusRow, collector string, st *staticTargetStatus, now time.Time) {
	last := st.last
	age := max(now.Sub(last.started), 0).Seconds()
	duration := last.duration.Seconds()
	row.LastScrape = last.started.UTC().Format(time.RFC3339)
	row.ScrapedAt = last.started.Unix()
	row.LastScrapeAge, row.Duration = &age, &duration
	row.Age = shortDuration(time.Duration(age * float64(time.Second)))
	row.DurationText = shownScrapeDuration(last.duration)
	row.Cached, row.Stale = last.cached, last.stale
	row.Failures = st.failures
	row.LastError = st.errorText
	row.LastErrorAt, row.LastErrorAge = whenAndAge(st.failedAt, now)
	// A scrape that succeeded began after every one that failed
	// before it, so the error kept is older than it.
	row.LastErrorRecovered = errorRecovered(st.errorText, last.ok)
	row.Result = staticResult(last)
	row.Failing = !last.ok
	if last.ok {
		row.Partial = last.partial
		row.PartialCount, _, _ = strings.Cut(last.partial, ":")
	}
	for _, r := range st.recent {
		row.Recent = append(row.Recent, staticStatusScrape{At: r.started.UTC().Format(time.RFC3339), Duration: r.duration.Seconds(), Result: r.result, Mark: staticMark(r.result), Good: r.result == statusSuccess})
	}
	if b := s.backoffs.state(collector, last.backoffKey); b.backingOff {
		row.BackoffFailure = b.failures
		row.BackoffTrial = b.trial
		if b.trial {
			row.Backoff = "next try in progress"
		} else {
			row.BackoffUntil = b.until.UTC().Format(time.RFC3339)
			row.Backoff = "backing off until " + row.BackoffUntil
		}
	}
}

// allocatorBundleStatus is what the status page shows about the allocator
// in allocator mode. It holds the member this replica is, with a link to
// the allocator's view of it; the generation of the bundle in force (the
// manager's) and since when, which the client reports when the bundle it
// last saw put in force is that one; and when the allocator was last heard
// from. A time is RFC 3339, in UTC.
type allocatorBundleStatus struct {
	Member       string `json:"member"`
	MemberView   string `json:"member_view"`
	Generation   string `json:"generation,omitempty"`
	InForceSince string `json:"in_force_since,omitempty"`
	LastSync     string `json:"last_sync,omitempty"`
	// MissingRequestTypes are the request types the allocator said this
	// build lacks, which keep it out of the members.
	MissingRequestTypes []string `json:"missing_request_types,omitempty"`
	// Version is this exporter's, and RequiredVersion the allocator's,
	// said while it keeps this exporter, of another, out of the members
	// (--members.same-version).
	Version         string `json:"version"`
	RequiredVersion string `json:"required_version,omitempty"`
	// InForceAge and LastSyncAge are how long ago, as the page writes it.
	InForceAge  string `json:"-"`
	LastSyncAge string `json:"-"`
	// allocator is the allocator's URL, "" when it is not known.
	allocator string
}

// viewLink is the allocator's page of name, a param such as member, "" when
// its URL is not known.
func (b *allocatorBundleStatus) viewLink(param, name string) string {
	if b.allocator == "" {
		return ""
	}
	return b.allocator + "/?" + param + "=" + url.QueryEscape(name)
}

// allocatorBundleFor is the page's allocatorBundleStatus of st, the
// manager's bundle in force being generation.
func allocatorBundleFor(st AllocatorStatus, generation string, now time.Time) *allocatorBundleStatus {
	b := &allocatorBundleStatus{Member: st.Member, Generation: generation, MissingRequestTypes: st.MissingRequestTypes,
		Version: BuildVersion().Version, RequiredVersion: st.RequiredVersion}
	if st.URL != "" {
		b.allocator = strings.TrimSuffix(st.URL, "/")
		b.MemberView = b.viewLink("member", st.Member)
	}
	if generation != "" && st.Generation == generation && !st.InForceAt.IsZero() {
		b.InForceSince, b.InForceAge = whenAndAge(st.InForceAt, now)
	}
	b.LastSync, b.LastSyncAge = whenAndAge(st.LastSync, now)
	return b
}

// lastErrorCell is a Last error cell of the status page, as the template
// "lasterror" writes it. Text is the error of an attempt that began At, Age
// ago. Recovered is set when a later attempt, the latest, succeeded. A
// recovered error is still shown, muted and said to be past, so the cell
// does not contradict the result beside it.
type lastErrorCell struct {
	Text, At, Age string
	Recovered     bool
}

// errorRecovered is a LastErrorRecovered: nil without an error, so that the
// JSON has it beside last_error alone, and otherwise whether what failed has
// succeeded since.
func errorRecovered(errorText string, succeededSince bool) *bool {
	if errorText == "" {
		return nil
	}
	return &succeededSince
}

// statusLastError is the template function lastError.
func statusLastError(text, at, age string, recovered bool) lastErrorCell {
	return lastErrorCell{Text: text, At: at, Age: age, Recovered: recovered}
}

// rootLink is the landing page as a link relative to the page at path.
func rootLink(path string) string {
	if up := strings.Count(path, "/") - 1; up > 0 {
		return strings.Repeat("../", up)
	}
	return "./"
}

// shownScrapeDuration is d to the millisecond, or to the microsecond under
// one, as a scrape answered from the cache or a request to a neighbour takes,
// as the pages write a duration (pagekit.Duration).
func shownScrapeDuration(d time.Duration) string {
	if d < time.Millisecond {
		return pagekit.Duration(d.Round(time.Microsecond))
	}
	return pagekit.Duration(d.Round(time.Millisecond))
}

// shortDuration is d in whole seconds, minutes and hours, as an age reads
// and as the pages write a duration (pagekit.Duration): 1m, not 1m0s.
func shortDuration(d time.Duration) string {
	if d < time.Second {
		return "0s"
	}
	return pagekit.Duration(d.Truncate(time.Second))
}

// whenAndAge is t, RFC 3339 in UTC, and how long before now it was, as the
// status pages write the two; both are "" for a t that never was.
func whenAndAge(t, now time.Time) (when, age string) {
	if t.IsZero() {
		return "", ""
	}
	return t.UTC().Format(time.RFC3339), shortDuration(max(now.Sub(t), 0))
}

func (s *Server) staticTargetsStatusHandler(w http.ResponseWriter, r *http.Request) {
	if !readOnly(w, r, "use GET or HEAD to read the status page") {
		return
	}
	format := r.URL.Query().Get("format")
	if format != "" && format != "html" && format != "json" && format != "fragment" {
		http.Error(w, "the format parameter is html, json or fragment", http.StatusBadRequest)
		return
	}
	query := r.URL.Query()
	if query.Has("rule") && format == "json" {
		s.explainRule(w, query.Get("rule"), query.Get("endpoint"))
		return
	}
	cfg, file := s.manager.InForce()
	targets := staticTargetsOf(file)
	limit := staticStatusLimit
	if format == "json" {
		limit = 0
	}
	page := s.staticStatusPageFor(cfg, targets, query.Get("filter"), limit, time.Now())
	page.FilterKeeps = pagekit.OtherParams(query, "filter", "format")
	page.ExplainKeeps = pagekit.OtherParams(query, "rule", "endpoint", "format")
	if rule, endpoint := query.Get("rule"), query.Get("endpoint"); rule != "" {
		// The page explains the match under its form, which keeps them.
		page.ExplainRule, page.ExplainEndpoint = rule, endpoint
		if endpoint != "" {
			if lines, ok := s.manager.ExplainRule(rule, endpoint); ok {
				page.Explanation = &ruleExplanation{Rule: rule, Endpoint: endpoint, Lines: lines}
			} else {
				page.UnknownRule = true
			}
		}
	}
	if format == "json" {
		body, err := json.Marshal(page)
		if err != nil {
			s.logger.Error("rendering the status page failed", "error", err)
			http.Error(w, "the status could not be rendered", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(append(body, '\n'))
		return
	}
	if view := query.Get("view"); view != "" {
		page.View = statusViewFor(view, &page)
	}
	if format == "fragment" {
		// What a refresh swaps in: the content section, rendered by the
		// page's own template, with the page's headers, so it is never
		// cached either.
		s.renderFragment(w, staticStatusContentTemplate, page)
		return
	}
	page.Chrome = s.chromeFor(s.staticTargetsStatusEndpoint())
	if page.View != nil {
		page.Chrome.markView(query.Get("view"))
	}
	page.Refresh = s.statusRefreshControlFor(r.URL.Query().Get("refresh"))
	s.renderPage(w, staticStatusTemplate, page)
}

var staticStatusTemplate = pageTemplate("static-status", page("static-status.html"))

// explainRule answers ?rule=<name>&endpoint=<key>&format=json: what the
// discovery rule of the static target file makes of the endpoint, line by
// line, as JSON.
func (s *Server) explainRule(w http.ResponseWriter, rule, endpoint string) {
	if rule == "" || endpoint == "" {
		http.Error(w, "the rule parameter names a discovery rule of the static target file, and endpoint the key of an endpoint of its observers", http.StatusBadRequest)
		return
	}
	lines, ok := s.manager.ExplainRule(rule, endpoint)
	if !ok {
		http.Error(w, "the static target file has no discovery rule "+strconv.Quote(rule), http.StatusNotFound)
		return
	}
	body, err := json.Marshal(ruleExplanation{Rule: rule, Endpoint: endpoint, Lines: lines})
	if err != nil {
		http.Error(w, "the explanation could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(append(body, '\n'))
}

// ruleExplanation is what a discovery rule makes of one endpoint, line by
// line, as the allocator's /v1/status?rule= answers it.
type ruleExplanation struct {
	Rule     string   `json:"rule"`
	Endpoint string   `json:"endpoint"`
	Lines    []string `json:"lines"`
}

// staticStatusContentTemplate is the page's content section alone, which a
// refresh swaps in.
var staticStatusContentTemplate = staticStatusTemplate.Lookup("content")

// chainStatusRow is a chained collector's last trip as the status page
// shows it: when it ended, what made it (a scrape of a static target, or a
// probe) and of which target, how many requests it sent, and its workflow
// diagram. A debug run's trip is in its own report alone.
type chainStatusRow struct {
	Collector    string        `json:"collector"`
	At           string        `json:"last_trip,omitempty"`
	StaticTarget string        `json:"static_target,omitempty"`
	Target       string        `json:"target,omitempty"`
	Requests     int           `json:"requests_per_trip"`
	Failed       bool          `json:"-"` // the trip failed at a step
	Age          string        `json:"-"`
	Diagram      template.HTML `json:"-"`
}

// chainStatusRows are the chained collectors of cfg, each with its last
// trip, in the order of the configuration.
func (s *Server) chainStatusRows(cfg *model.Config, now time.Time) []chainStatusRow {
	var rows []chainStatusRow
	for i := range cfg.Collectors {
		c := &cfg.Collectors[i]
		if fetch.CollectorPolicy(c).Chain == nil {
			continue
		}
		row := chainStatusRow{Collector: c.Name}
		if trip, ok := s.chains.ofCollector(c.Name); ok {
			row.At, row.Age = whenAndAge(trip.at, now)
			row.StaticTarget, row.Target = trip.staticTarget, trip.target
			row.Requests, row.Diagram = trip.requests(), chainDiagram(trip.report, chainDiagramOptions{})
			row.Failed = trip.report != nil && trip.report.Failed != ""
		}
		rows = append(rows, row)
	}
	return rows
}
