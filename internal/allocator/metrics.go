package allocator

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// WriteMetrics writes the allocator's own metrics in the Prometheus text
// format, every name prefixed pue_allocator_.
//
// An instance with --peers that does not lead, before its first round
// included, writes what is its own alone, whatever the groups switch on:
// the reloads of its input files and the peers' families
// (writePeerMetrics), is_leader 0, the leader, the peers and their
// liveness, the snapshot's age and the failures, then its runtime and otlp
// groups (finishMetrics). So it stays observable, and a cluster without a
// leader shows. The allocation, the members and the discovery sources are
// in the leader's metrics only, so a Prometheus scraping every instance
// keeps one series of each and a sum counts each once. Which families an
// instance writes follows its role at each scrape.
func (a *Allocator) WriteMetrics(w io.Writer) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	var b strings.Builder
	family := func(name, kind, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	groups := a.selfMetrics.Groups
	if st := a.peersStatusLocked(a.clock.Now()); st != nil && st.Role != "leader" {
		a.writeReloadsLocked(&b, family)
		if groups.On(SelfMetricsPeers) {
			writePeerFamilies(&b, family, st)
		}
		return a.finishMetrics(w, &b, family)
	}
	family("pue_allocator_members", "gauge", "Members in the member list allocation uses: the replicas heard from within three heartbeat intervals (--members.heartbeat-interval), once the list has held for the settle time.")
	fmt.Fprintf(&b, "pue_allocator_members %d\n", len(a.effective))

	if groups.On(SelfMetricsAllocation) {
		a.writeLoadMetricsLocked(&b, family)
		a.writeWeightFallbacksLocked(&b, family)
		a.writeResultMetricsLocked(&b, family)
	}
	family("pue_allocator_generation_info", "gauge", "The generation of the bundle each member of the member list is to have; a replica reports the one it has in force in its heartbeats.")
	members := make([]string, 0, len(a.bundles))
	for name := range a.bundles {
		members = append(members, name)
	}
	sort.Strings(members)
	for _, name := range members {
		fmt.Fprintf(&b, "pue_allocator_generation_info{generation=\"%s\",member=\"%s\"} 1\n", a.bundles[name].Generation, escape(name))
	}

	a.writeReloadsLocked(&b, family)

	family("pue_allocator_member_changes_total", "counter", "Changes of the member list allocation uses, after the one it was first formed with.")
	fmt.Fprintf(&b, "pue_allocator_member_changes_total %d\n", a.memberChanges)

	family("pue_allocator_members_refused_total", "counter", "Heartbeats of new members refused because as many members as --members.max allows were live.")
	fmt.Fprintf(&b, "pue_allocator_members_refused_total %d\n", a.membersRefused)

	sameName, sameNameNow := 0, a.clock.Now()
	for _, m := range a.members {
		if a.twice(m, sameNameNow) {
			sameName++
		}
	}
	missing, otherVersion := 0, 0
	for _, m := range a.members {
		if a.live(m, sameNameNow) && len(a.missingTypes(m)) > 0 {
			missing++
		}
		if a.live(m, sameNameNow) && a.otherVersion(m) {
			otherVersion++
		}
	}
	family("pue_allocator_members_missing_request_types", "gauge", "Live replicas kept out of the member list because their build lacks request types of the configuration's collectors, which would make them refuse their bundle.")
	fmt.Fprintf(&b, "pue_allocator_members_missing_request_types %d\n", missing)
	family("pue_allocator_members_other_version", "gauge", "Live replicas kept out of the member list because they run another version than the allocator's, with --members.same-version; 0 without it.")
	fmt.Fprintf(&b, "pue_allocator_members_other_version %d\n", otherVersion)
	family("pue_allocator_members_same_name", "gauge", "Members under whose name two exporters heartbeat, each scraping the member's share of the static targets; 0 unless two exporters were given one --allocator.member.")
	fmt.Fprintf(&b, "pue_allocator_members_same_name %d\n", sameName)

	if groups.On(SelfMetricsDiscovery) {
		a.writeDiscoveryMetricsLocked(&b, family)
		a.writeRuleMetricsLocked(&b, family)
	}
	if groups.On(SelfMetricsPeers) {
		a.writePeerMetrics(&b, family)
	}
	return a.finishMetrics(w, &b, family)
}

// writeReloadsLocked writes the reloads of this instance's own input files,
// which every instance publishes, a follower too. Called under a.mu.
func (a *Allocator) writeReloadsLocked(b *strings.Builder, family func(name, kind, help string)) {
	family("pue_allocator_reloads_total", "counter", "Reloads of the input files that changed them, by result: success when the changed files were put in force, failure when they were refused and the last good ones stayed; one refusal is counted once while it stays the same.")
	fmt.Fprintf(b, "pue_allocator_reloads_total{result=\"failure\"} %d\npue_allocator_reloads_total{result=\"success\"} %d\n", a.reloadsFailed, a.reloadsOK)
}

// finishMetrics writes the otlp group's families and the runtime group's
// go_ and process_ series after b, which every instance publishes, a
// follower too: they are its own process's.
func (a *Allocator) finishMetrics(w io.Writer, b *strings.Builder, family func(name, kind, help string)) error {
	a.writeOTLPFamilies(b, family)
	out := []byte(b.String())
	if a.runtimeMetrics != nil && a.selfMetrics.Groups.On(SelfMetricsRuntime) {
		out = a.runtimeMetrics(out)
	}
	_, err := w.Write(out)
	return err
}

// writeLoadMetricsLocked writes the targets of the input files and what each
// member of the member list is allocated of them, under a.mu.
func (a *Allocator) writeLoadMetricsLocked(b *strings.Builder, family func(name, kind, help string)) {
	static, probes := 0, 0
	if in := a.inputs; in != nil {
		if in.Targets != nil {
			static = len(in.Targets.Targets)
		}
		if in.Probes != nil {
			for i := range in.Probes.Jobs {
				probes += len(in.Probes.Jobs[i].Targets)
			}
		}
	}
	family("pue_allocator_targets", "gauge", "Targets of the input files in force, by kind: static, from the static target file, or probe, from the probe targets file.")
	fmt.Fprintf(b, "pue_allocator_targets{kind=\"probe\"} %d\npue_allocator_targets{kind=\"static\"} %d\n", probes, static)

	family("pue_allocator_assigned", "gauge", "Targets allocated to each member of the member list, by kind: static targets it owns, without those it keeps draining, and probe targets service discovery routes to it.")
	loads := a.loadsLocked()
	names := loads.names
	for _, name := range names {
		fmt.Fprintf(b, "pue_allocator_assigned{kind=\"probe\",member=\"%s\"} %d\n", escape(name), loads.rows[name].probe)
		fmt.Fprintf(b, "pue_allocator_assigned{kind=\"static\",member=\"%s\"} %d\n", escape(name), loads.rows[name].static)
	}
	family("pue_allocator_assigned_weight", "gauge", "The weight of the targets allocated to each member of the member list, by kind, as pue_allocator_assigned counts them: a static target that moved weighs on its new owner, not on the member that keeps it draining.")
	for _, name := range names {
		fmt.Fprintf(b, "pue_allocator_assigned_weight{kind=\"probe\",member=\"%s\"} %s\n", escape(name), formatMilli(loads.rows[name].probeWeight))
		fmt.Fprintf(b, "pue_allocator_assigned_weight{kind=\"static\",member=\"%s\"} %s\n", escape(name), formatMilli(loads.rows[name].staticWeight))
	}
	family("pue_allocator_member_capacity", "gauge", "The capacity each member is placed by: its --allocator.capacity in the member list, or, for a live member outside it that a probe is routed to, its last heartbeat's.")
	for _, name := range names {
		fmt.Fprintf(b, "pue_allocator_member_capacity{member=\"%s\"} %s\n", escape(name), formatMilli(loads.rows[name].capacity))
	}
	family("pue_allocator_member_load_ratio", "gauge", "Each member's static and probe weight over its fair share, the weight of every member times its capacity over theirs: 1 for weight in proportion to capacity; 0 for a member of no fair share.")
	overloaded := 0
	for _, name := range names {
		r := loads.rows[name]
		ratio := 0.0
		if r.fair > 0 {
			ratio = float64(r.staticWeight+r.probeWeight) / float64(r.fair)
		}
		if r.overloaded {
			overloaded++
		}
		fmt.Fprintf(b, "pue_allocator_member_load_ratio{member=\"%s\"} %s\n", escape(name), strconv.FormatFloat(ratio, 'g', -1, 64))
	}
	family("pue_allocator_overloaded_members", "gauge", "Members whose static and probe weight is above --allocation.balance-factor times their fair share because a target, or the targets of one shard key, weigh too much for any member's room: still above it without their lightest unit, or filled by one unit above it alone.")
	fmt.Fprintf(b, "pue_allocator_overloaded_members %d\n", overloaded)

	// The average is what one more member would take off each. It is the
	// figure to scale the exporter's replicas by when each is to keep so
	// many targets. An empty member list has no average and shows 0, as it
	// shows no member assigned anything.
	family("pue_allocator_targets_per_member", "gauge", "Targets allocated to the members of the member list, by kind, divided by the number of members: static targets and probe targets per member on average; 0 with no member.")
	var allStatic, allProbe int
	for _, name := range names {
		allStatic += loads.rows[name].static
		allProbe += loads.rows[name].probe
	}
	perMember := func(total int) string {
		if len(a.effective) == 0 {
			return "0"
		}
		return strconv.FormatFloat(float64(total)/float64(len(a.effective)), 'g', -1, 64)
	}
	fmt.Fprintf(b, "pue_allocator_targets_per_member{kind=\"probe\"} %s\npue_allocator_targets_per_member{kind=\"static\"} %s\n", perMember(allProbe), perMember(allStatic))
}

// resultLabels are the result labels of the scrape results.
var resultLabels = map[string]string{
	allocapi.ResultFailed:     "failed",
	allocapi.ResultStale:      "stale",
	allocapi.ResultBackoff:    "backoff",
	allocapi.ResultPartial:    "partial",
	allocapi.ResultNotScraped: "not_scraped",
	allocapi.ResultSuccess:    "success",
}

// writeResultMetricsLocked writes how the last scrapes of the static targets
// went, as the status page counts them (scrapesLocked), under a.mu.
func (a *Allocator) writeResultMetricsLocked(b *strings.Builder, family func(name, kind, help string)) {
	family("pue_allocator_static_target_results", "gauge", "Static targets by the result of their last scrape, as the last heartbeats of the member list's exporters told: success, partial (it succeeded without all it was to read), failed, stale (it failed and the last good result is served), backoff (failure_backoff skipped it) or not_scraped (its first scrape has not ended). A target that moves is counted by both of its members until the old one drops it.")
	counts := map[string]int{}
	for _, id := range a.effective {
		if m := a.members[id]; m != nil && m.results != nil {
			for result, n := range m.results.counts {
				counts[result] += n
			}
		}
	}
	for _, result := range allocapi.Results {
		fmt.Fprintf(b, "pue_allocator_static_target_results{result=\"%s\"} %d\n", resultLabels[result], counts[result])
	}
}

// writeWeightFallbacksLocked writes the weight label's fallbacks, under a.mu.
func (a *Allocator) writeWeightFallbacksLocked(b *strings.Builder, family func(name, kind, help string)) {
	family("pue_allocator_weight_label_fallbacks_total", "counter", "Discovered targets whose owner's weight_label gave no weight, which took the owner's weight instead, by kind (probe or static), owner (the probe job or the discovered_targets entry) and reason: missing, not_a_number, out_of_range (not above 0 and at most 1000) or too_many_decimals; a target is counted when it begins to fall back.")
	keys := make([]fallbackKey, 0, len(a.fallbacksTotal))
	for key := range a.fallbacksTotal {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		x, y := keys[i], keys[j]
		if x.kind != y.kind {
			return x.kind < y.kind
		}
		if x.owner != y.owner {
			return x.owner < y.owner
		}
		return x.reason < y.reason
	})
	for _, key := range keys {
		fmt.Fprintf(b, "pue_allocator_weight_label_fallbacks_total{kind=\"%s\",owner=\"%s\",reason=\"%s\"} %d\n", key.kind, escape(key.owner), key.reason, a.fallbacksTotal[key])
	}
}

// writeDiscoveryMetricsLocked writes what each discovery source found and
// how its refreshes went, under a.mu.
func (a *Allocator) writeDiscoveryMetricsLocked(b *strings.Builder, family func(name, kind, help string)) {
	var sources, observers []sourceMetric
	for _, m := range a.sourceMetrics() {
		if m.kind == observerKind {
			observers = append(observers, m)
		} else {
			sources = append(sources, m)
		}
	}
	defer writeObserverMetrics(b, family, observers)
	labels := func(m sourceMetric) string {
		return fmt.Sprintf("kind=\"%s\",owner=\"%s\",source=\"%s\"", m.kind, escape(m.owner), escape(m.name))
	}
	family("pue_allocator_discovered_targets", "gauge", "Targets in the last good answer of each discovery source, by kind (probe or static), owner (the probe job or the discovered_targets entry) and source; 0 for a source that has never answered.")
	for _, m := range sources {
		fmt.Fprintf(b, "pue_allocator_discovered_targets{%s} %d\n", labels(m), m.found)
	}
	family("pue_allocator_discovery_refreshes_total", "counter", "Refreshes of each discovery source, by result: success for every answer taken, failure once for a failure while its text stays the same.")
	for _, m := range sources {
		fmt.Fprintf(b, "pue_allocator_discovery_refreshes_total{%s,result=\"failure\"} %d\n", labels(m), m.failures)
		fmt.Fprintf(b, "pue_allocator_discovery_refreshes_total{%s,result=\"success\"} %d\n", labels(m), m.successes)
	}
	family("pue_allocator_discovery_last_success_timestamp_seconds", "gauge", "When each discovery source last answered, in seconds since the Unix epoch; 0 for a source that has never answered.")
	for _, m := range sources {
		at := 0.0
		if !m.lastGood.IsZero() {
			at = float64(m.lastGood.UnixNano()) / 1e9
		}
		fmt.Fprintf(b, "pue_allocator_discovery_last_success_timestamp_seconds{%s} %s\n", labels(m), strconv.FormatFloat(at, 'f', -1, 64))
	}
}

// writeObserverMetrics writes how each observer's refreshes went, as
// writeDiscoveryMetricsLocked writes a discovery source's.
func writeObserverMetrics(b *strings.Builder, family func(name, kind, help string), observers []sourceMetric) {
	if len(observers) == 0 {
		return
	}
	family("pue_allocator_observer_refreshes_total", "counter", "Refreshes of each observer, by result: success for every answer taken, failure once for a failure while its text stays the same.")
	for _, m := range observers {
		fmt.Fprintf(b, "pue_allocator_observer_refreshes_total{observer=\"%s\",result=\"failure\"} %d\n", escape(m.owner), m.failures)
		fmt.Fprintf(b, "pue_allocator_observer_refreshes_total{observer=\"%s\",result=\"success\"} %d\n", escape(m.owner), m.successes)
	}
	family("pue_allocator_observer_last_success_timestamp_seconds", "gauge", "When each observer last answered, in seconds since the Unix epoch; 0 for an observer that has never answered.")
	for _, m := range observers {
		at := 0.0
		if !m.lastGood.IsZero() {
			at = float64(m.lastGood.UnixNano()) / 1e9
		}
		fmt.Fprintf(b, "pue_allocator_observer_last_success_timestamp_seconds{observer=\"%s\"} %s\n", escape(m.owner), strconv.FormatFloat(at, 'f', -1, 64))
	}
}

// escape writes a label value as the text format quotes it.
func escape(value string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(value)
}
