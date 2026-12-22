package allocator

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Two exporters that push over OTLP under one identity (the endpoint, the
// service name and the resource's attributes) are one writer to the
// backend, which mixes their series. Every replica reads one configuration,
// so all of them are, unless otlp.exporter_instance tells them apart. The
// same holds for two allocator instances whose self-metrics file gives both
// one service.instance.id. An exporter cannot see the others, so the
// allocator compares what the heartbeats say, and the instances compare what
// the peers' checks answer. It is shown on the status pages and nowhere else.

// keptOTLPIdentity is the OTLP identity a heartbeat says, as the allocator
// keeps it: none when it is not of an identity's form.
func keptOTLPIdentity(identity string) string {
	if len(identity) != model.OTLPIdentityLength || strings.Trim(identity, "0123456789abcdef") != "" {
		return ""
	}
	return identity
}

// otlpSharedLocked are the other live members that push under the OTLP
// identity of m, whose name is name; nil when there are none, or m
// pushes nothing. Called under a.mu.
func (a *Allocator) otlpSharedLocked(name string, m *member, now time.Time) *allocapi.OTLPShared {
	if m.otlpIdentity == "" || m.shuttingDown {
		return nil
	}
	var names []string
	for id, other := range a.members {
		if id != name && other.otlpIdentity == m.otlpIdentity && a.live(other, now) {
			names = append(names, id)
		}
	}
	if len(names) == 0 {
		return nil
	}
	slices.Sort(names)
	return &allocapi.OTLPShared{Others: len(names), Names: names[:min(len(names), allocapi.MaxOTLPSharedNames)]}
}

// otlpGroupsLocked are the live members of each OTLP identity that more
// than one has. Called under a.mu.
func (a *Allocator) otlpGroupsLocked(now time.Time) [][]string {
	sentAs := map[string][]string{}
	for name, m := range a.members {
		if a.live(m, now) {
			sentAs[m.otlpIdentity] = append(sentAs[m.otlpIdentity], name)
		}
	}
	return sharedGroups(sentAs)
}

// sharedGroups are the lists of sentAs, names by OTLP identity, of more than
// one name, each list sorted and the lists by their first name. The empty
// identity is that of those that push nothing.
func sharedGroups(sentAs map[string][]string) [][]string {
	var groups [][]string
	for identity, names := range sentAs {
		if identity != "" && len(names) > 1 {
			slices.Sort(names)
			groups = append(groups, names)
		}
	}
	slices.SortFunc(groups, func(x, y []string) int { return cmp.Compare(x[0], y[0]) })
	return groups
}
