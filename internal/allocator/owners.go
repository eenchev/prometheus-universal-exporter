package allocator

import (
	"fmt"
	"net/http"
	"sort"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// Owners is the answer at allocapi.OwnersPath for collector: its static
// targets, sorted by name, each with the member that owns it. An exporter's
// Collectors page offers only its own share of the static targets, and asks this
// for the rest, to say which exporter scrapes each one and link its Collectors
// page. It is ErrNotSettled before the first member list. A follower answers
// it as the leader would: both place the same targets over the same members.
// Only names and owners are given, never a target's address or settings,
// which the member that owns it shows.
func (a *Allocator) Owners(collector string) (allocapi.Owners, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := allocapi.Owners{Collector: collector, Targets: []allocapi.OwnedTarget{}}
	if !a.settled {
		return out, ErrNotSettled
	}
	in := a.inputs
	if in == nil || in.Targets == nil {
		return out, nil
	}
	var plan *placement
	if len(a.effective) > 0 {
		plan = a.currentPlan()
	}
	for i := range in.Targets.Targets {
		t := &in.Targets.Targets[i]
		if t.Collector != collector {
			continue
		}
		owned := allocapi.OwnedTarget{Name: t.Name}
		if plan != nil {
			owned.Member = plan.owner[in.shardKeys[i]]
		}
		if m := a.members[owned.Member]; m != nil && allocapi.ValidAddress(m.advertise) {
			owned.Address = m.advertise
		}
		out.Targets = append(out.Targets, owned)
	}
	sort.Slice(out.Targets, func(i, j int) bool { return out.Targets[i].Name < out.Targets[j].Name })
	return out, nil
}

func (a *Allocator) serveOwners(w http.ResponseWriter, r *http.Request) {
	collector := r.URL.Query().Get("collector")
	if collector == "" {
		http.Error(w, "the collector parameter names the collector whose static targets to list", http.StatusBadRequest)
		return
	}
	owners, err := a.Owners(collector)
	if err != nil {
		w.Header().Set("Retry-After", "5")
		http.Error(w, fmt.Sprint(err), http.StatusServiceUnavailable)
		return
	}
	writeJSONTo(w, r, owners)
}
