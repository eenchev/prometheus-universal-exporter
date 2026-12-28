package allocator

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"sort"
)

// SDGroup is one target group of Prometheus's HTTP service discovery.
type SDGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

// The labels of a probe target besides the job's own and its parameters.
const (
	// ProbePath is the exporter's probe endpoint.
	ProbePath = "/probe"
	// MemberMetaLabel names the member a probe is routed to. Prometheus
	// drops a __meta_ label after relabeling, so a probe that moves keeps
	// its series; a relabeling rule may keep it.
	MemberMetaLabel = "__meta_pue_allocator_member"
)

var (
	// ErrUnknownJob is the answer for a probe job the probe targets file
	// does not have.
	ErrUnknownJob = errors.New("no such probe job in the probe targets file")
	// ErrNotSettled is the answer while the member list has not been
	// formed, or no member is live to route a probe to: Prometheus keeps
	// its last good targets when service discovery fails, rather than
	// dropping them all.
	ErrNotSettled = errors.New("no member to route probes to yet: no replica has been heard from long enough for the member list to form")
)

// SD is the service discovery answer for the probe job named job: a group
// per target, at the replica it is routed to.
//
// A probe is routed among the effective members that are live, or among all
// live members when none is. Among those, it goes to the members whose
// heartbeat reports a bundle whose configuration has the job's collector,
// when any does. So a collector just added draws no "unknown collector"
// answers while its bundle spreads. The member is the one the placement
// gives the target's shard key (placement.go) when it is among them, and
// otherwise the one of them that routeJob places the key on.
func (a *Allocator) SD(job string) ([]SDGroup, error) {
	j, owners, addresses, err := a.routesOf(job)
	if err != nil {
		return nil, err
	}
	groups := make([]SDGroup, 0, len(j.Targets))
	for _, target := range j.Targets {
		owner := owners[target]
		found := j.labelsOf[target]
		labels := make(map[string]string, len(found)+len(j.Labels)+len(j.Params)+5)
		// A discovered target's labels give way to the job's, and a job
		// label written "" takes one away; the labels set below, which
		// make the probe, give way to none.
		maps.Copy(labels, found)
		for name, value := range j.Labels {
			if value != "" {
				labels[name] = value
			} else {
				delete(labels, name)
			}
		}
		for name, value := range j.Params {
			labels["__param_"+name] = value
		}
		for name, value := range j.paramsOf[target] {
			labels["__param_"+name] = value
		}
		labels["__metrics_path__"] = ProbePath
		labels["__param_collector"] = cmp.Or(j.collectorOf[target], j.Collector)
		labels["__param_target"] = target
		labels["instance"] = target
		labels[MemberMetaLabel] = owner
		groups = append(groups, SDGroup{Targets: []string{addresses[owner]}, Labels: labels})
	}
	return groups, nil
}

// routesOf is the probe job named job with the member each of its targets is
// routed to and the members' addresses. SD writes its answer from them without
// the lock, which the heartbeats wait for: the inputs in force are never
// changed, only replaced.
func (a *Allocator) routesOf(job string) (j *ProbeJob, owners, addresses map[string]string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if j = a.probeJob(job); j == nil {
		return nil, nil, nil, ErrUnknownJob
	}
	pool := a.routing(j)
	if len(pool) == 0 {
		return nil, nil, nil, ErrNotSettled
	}
	addresses = make(map[string]string, len(pool))
	for _, name := range pool {
		addresses[name] = a.members[name].advertise
	}
	return j, a.routeJob(j, pool), addresses, nil
}

// probeJob is the probe job named name, nil when there is none.
func (a *Allocator) probeJob(name string) *ProbeJob {
	if a.inputs == nil || a.inputs.Probes == nil {
		return nil
	}
	for i := range a.inputs.Probes.Jobs {
		if a.inputs.Probes.Jobs[i].Name == name {
			return &a.inputs.Probes.Jobs[i]
		}
	}
	return nil
}

// routing are the members j's probes are routed among, sorted; none while
// the member list has not been formed or no member is live. While no member
// of the list is live, they are the live members not kept out (keptOut),
// which would refuse their bundle or run another version.
func (a *Allocator) routing(j *ProbeJob) []string {
	if !a.settled {
		return nil
	}
	now := a.clock.Now()
	var base, all []string
	for name, m := range a.members {
		if !a.live(m, now) {
			continue
		}
		if !a.keptOut(m) {
			all = append(all, name)
		}
		if slices.Contains(a.effective, name) {
			base = append(base, name)
		}
	}
	if len(base) == 0 {
		base = all
	}
	var qualified []string
	needed := []string{j.Collector}
	if j.Collector == "" {
		needed = j.collectors
	}
	for _, name := range base {
		has := a.collectorsOf[a.members[name].generation]
		if !slices.ContainsFunc(needed, func(c string) bool { return !has[c] }) {
			qualified = append(qualified, name)
		}
	}
	if len(qualified) > 0 {
		base = qualified
	}
	sort.Strings(base)
	return base
}
