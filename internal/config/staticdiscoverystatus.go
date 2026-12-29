package config

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// What the pages show of the static target file's discovery: each source of
// its discovered_targets entries, what the last expansion in force left out,
// and which entry or rule made each target.

// DiscoverySourceStatus is a discovery source of the static target file as
// the pages show it, in the shape of the allocator's sources: a
// discovered_targets entry's (Kind static, Owner the entry), or an observer
// (Kind observer, Owner its name), which the rules read.
type DiscoverySourceStatus struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Owner string `json:"owner"`
	// Type is the source's kind, such as dns_sd.
	Type string `json:"type"`
	// Result is ok, failing (it keeps what it last found) or pending (it
	// has not answered yet), and Error the last failure's text while it
	// fails, with what reads as a credential masked.
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	// Found are the targets, or an observer's endpoints, of its last
	// answer, and LastSuccess when it came.
	Found       int    `json:"found"`
	LastSuccess string `json:"last_success,omitempty"`
	// RefreshSeconds is how often it is asked, and Refresh the same as a
	// Go duration, for the pages; NextAsk is when it is asked next.
	RefreshSeconds float64 `json:"refresh_interval_seconds"`
	Refresh        string  `json:"-"`
	NextAsk        string  `json:"next_ask,omitempty"`
	// ReadBy are the rules that read an observer, in file order.
	ReadBy []discovery.RuleRef `json:"read_by,omitempty"`
	// What is what it asks, in a few words (discovery.Describe). Names and
	// RecordType are a dns_sd source's lookup: the names asked, and the
	// record type, SRV, A or AAAA. Successes and Failures count its asks.
	What       string   `json:"what"`
	Names      []string `json:"names,omitempty"`
	RecordType string   `json:"record_type,omitempty"`
	Successes  uint64   `json:"successes"`
	Failures   uint64   `json:"failures"`
}

// The kind of a source that is an observer, beside discovery.FileStatic's.
const sourceKindObserver = "observer"

// DiscoveryStatus is the discovery sources of the static target file, its
// discovered_targets entries' by entry and name and then its observers by
// name, and what the last expansion of the file in force left out, a
// sentence each, with what reads as a credential masked.
func (m *Manager) DiscoveryStatus() ([]DiscoverySourceStatus, []string) {
	var readBy map[string][]string
	if f := m.StaticTargetFile(); f != nil {
		if fr, ok := f.Rules.(*fileRules); ok {
			readBy = fr.readBy()
		}
	}
	m.discovery.mu.Lock()
	defer m.discovery.mu.Unlock()
	var out []DiscoverySourceStatus
	for _, s := range m.discovery.sources {
		refresh, _ := discoveryRefresh(&s.source)
		st := DiscoverySourceStatus{
			Name: s.source.Name, Kind: discovery.FileStatic, Owner: s.entry, Type: discovery.Kind(&s.source),
			Result: discovery.SourceResult(s.answered, s.lastErr), Error: redact.Text(s.lastErr), Found: len(s.found),
			RefreshSeconds: refresh.Seconds(), Refresh: refresh.String(), What: discovery.Describe(&s.source),
			Successes: s.successes, Failures: s.failures,
		}
		if d := s.source.DNSSD; d != nil {
			st.Names, st.RecordType = d.Names, cmp.Or(d.Type, "SRV")
		}
		if s.entry == "" {
			st.Kind, st.Owner = sourceKindObserver, s.source.Name
			for _, rule := range readBy[s.source.Name] {
				st.ReadBy = append(st.ReadBy, discovery.RuleRef{Name: rule, File: discovery.FileStatic})
			}
		}
		if !s.lastSuccess.IsZero() {
			st.LastSuccess = s.lastSuccess.UTC().Format(time.RFC3339)
		}
		if !s.running && !s.next.IsZero() {
			st.NextAsk = s.next.UTC().Format(time.RFC3339)
		}
		out = append(out, st)
	}
	slices.SortFunc(out, func(a, b DiscoverySourceStatus) int {
		// The entries' sources first, then the observers.
		observer := func(s DiscoverySourceStatus) int {
			if s.Kind == sourceKindObserver {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(observer(a), observer(b)), strings.Compare(a.Owner, b.Owner), strings.Compare(a.Name, b.Name))
	})
	leftOut := make([]string, len(m.discovery.leftOut))
	for i, text := range m.discovery.leftOut {
		leftOut[i] = redact.Text(text)
	}
	return out, leftOut
}

// TargetOrigin says what made a static target: a discovered_targets entry
// or a discovery rule, by name.
type TargetOrigin struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// The kinds of TargetOrigin.
const (
	OriginEntry = "entry"
	OriginRule  = "rule"
)

// TargetOrigins are the targets of f that its discovered_targets entries
// and rules made, by name. The file writes the targets before them. A
// target is named its entry's or rule's name and _, and no name of one
// begins with another's and _ (discovery.CheckEntryNames), so the name says
// which made it.
func TargetOrigins(f *model.StaticTargetFile) map[string]TargetOrigin {
	if f == nil || f.Written >= len(f.Targets) {
		return nil
	}
	var makers []TargetOrigin
	for _, e := range f.Discovered {
		makers = append(makers, TargetOrigin{OriginEntry, e.Name})
	}
	if fr, ok := f.Rules.(*fileRules); ok {
		for _, name := range fr.set.Names() {
			makers = append(makers, TargetOrigin{OriginRule, name})
		}
	}
	out := map[string]TargetOrigin{}
	for _, t := range f.Targets[f.Written:] {
		for _, o := range makers {
			if strings.HasPrefix(t.Name, o.Name+"_") {
				out[t.Name] = o
				break
			}
		}
	}
	return out
}
