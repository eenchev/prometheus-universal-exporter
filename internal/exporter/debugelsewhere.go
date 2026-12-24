package exporter

import (
	"context"
	"net/url"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// In allocator mode an exporter holds only its own share of the static
// targets, so its Collectors page can scrape only those. The others of the
// collector chosen are scraped by other exporters, with their own copy of
// the targets' settings and credentials: the page has a table of which
// exporter has each one, and links that exporter's Collectors page with the
// target chosen (/collectors?static_target=<name>), so a run is one click
// away. The page's script asks for the table on its own
// (/debug/collector?name=<name>&elsewhere=1), and the exporter then asks the
// allocator (allocapi.OwnersPath): neither the page nor a collector's YAML
// waits for an allocator that is slow. It asks when the page opens on a
// collector, whenever the collector chosen changes and every half minute
// while the page is in view, as the page's own share is read then too.

// elsewhereTimeout bounds the question to the allocator. The page says that
// the allocator did not answer when it takes longer, and offers to ask again.
const elsewhereTimeout = 2 * time.Second

// elsewhereShown bounds the static targets of other exporters the page
// names; the rest are counted.
const elsewhereShown = 20

// SetStaticTargetOwners makes owners the source of which member scrapes
// each static target of a collector, and member this exporter's own id
// (--allocator.member), in allocator mode.
func (s *Server) SetStaticTargetOwners(member string, owners func(ctx context.Context, collector string) (allocapi.Owners, error)) {
	s.member, s.staticOwners = member, owners
}

// debugElsewhere is the static targets of a collector that other exporters
// scrape, as the Collectors page names them.
type debugElsewhere struct {
	Targets []debugElsewhereTarget `json:"targets"`
	// More counts those left out past elsewhereShown.
	More int `json:"more,omitempty"`
}

// debugElsewhereTarget is one static target another exporter scrapes:
// Member is its id, "" when no member has the target now, and Href the
// exporter's Collectors page with the target chosen, "" when the allocator knows
// no address of it.
type debugElsewhereTarget struct {
	Name   string `json:"name"`
	Member string `json:"member,omitempty"`
	Href   string `json:"href,omitempty"`
}

// debugElsewhereAnswer is what debugCollectorPath answers with elsewhere=1:
// the static targets of the collector Name on other exporters, none when
// Elsewhere is left out, or Unknown when the allocator could not be asked.
type debugElsewhereAnswer struct {
	Name      string          `json:"name"`
	Elsewhere *debugElsewhere `json:"elsewhere,omitempty"`
	Unknown   bool            `json:"elsewhere_unknown,omitempty"`
}

// staticElsewhere is the static targets of collector that are not in held,
// this exporter's own, as the allocator places them: nil outside allocator
// mode, and when there are none. When the allocator cannot be asked, which is
// logged at debug level, they are not known: the page then says so, and one
// that has a table keeps it.
func (s *Server) staticElsewhere(ctx context.Context, collector string, held []debugStaticTarget) (elsewhere *debugElsewhere, known bool) {
	if s.staticOwners == nil || collector == "" {
		return nil, true
	}
	ctx, cancel := context.WithTimeout(ctx, elsewhereTimeout)
	defer cancel()
	owners, err := s.staticOwners(ctx, collector)
	if err != nil {
		s.logger.Debug("asking the target allocator which exporters scrape a collector's static targets failed", "collector", collector, "error", err)
		return nil, false
	}
	own := make(map[string]bool, len(held))
	for _, t := range held {
		own[t.Name] = true
	}
	out := &debugElsewhere{Targets: []debugElsewhereTarget{}}
	for _, t := range owners.Targets {
		if own[t.Name] || (t.Member != "" && t.Member == s.member) {
			continue
		}
		if len(out.Targets) == elsewhereShown {
			out.More++
			continue
		}
		e := debugElsewhereTarget{Name: t.Name, Member: t.Member}
		if t.Member != "" && allocapi.ValidAddress(t.Address) {
			e.Href = "http://" + t.Address + pageCollectors + "?" + url.Values{"static_target": {t.Name}}.Encode()
		}
		out.Targets = append(out.Targets, e)
	}
	if len(out.Targets) == 0 {
		return nil, true
	}
	return out, true
}
