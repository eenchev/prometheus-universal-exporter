package exporter

import (
	"slices"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// In allocator mode this exporter makes the trips of its share alone, so the
// pages of the chained collectors and of the request types are the
// allocator's leader's, which shows every exporter's (allocapi.Views).

// maxViewCellBytes bounds a cell's text and its note as the allocator is
// sent them.
const maxViewCellBytes = 1000

// ViewParts are the parts of this exporter's views by name, for the
// allocator: the last trips of its chained collectors, and the rows of the
// request types' tables. How long ago a time was is left out, so
// that a part is sent again only when there is news.
func (s *Server) ViewParts() map[string]any {
	cfg := s.manager.Get()
	parts := map[string]any{}
	if trips, chained := s.chainTripsOf(cfg); chained {
		parts[allocapi.ChainsPart] = trips
	}
	for _, section := range fetch.StatusSections(cfg.Collectors, time.Now()) {
		for i := range section.Tables {
			table := &section.Tables[i]
			rows := make([][]allocapi.TableCell, len(table.Rows))
			for i, row := range table.Rows {
				rows[i] = make([]allocapi.TableCell, len(row))
				for j, cell := range row {
					cell.Text, cell.Note = model.CutTo(cell.Text, maxViewCellBytes, true), model.CutTo(cell.Note, maxViewCellBytes, true)
					if cell.At {
						cell.Note = ""
					}
					rows[i][j] = allocapi.TableCell(cell)
				}
			}
			part := allocapi.TableRows{More: table.More}
			part.Rows, part.Unlisted = allocapi.FitRows(rows)
			if part.Unlisted > 0 {
				// What fails is what a reader looks for.
				slices.SortStableFunc(rows, allocapi.FailingFirst)
				part.Rows, part.Unlisted = allocapi.FitRows(rows)
			}
			parts[allocapi.TablePart(section.Type, table.Name)] = part
		}
	}
	return parts
}

// chainTripsOf are the last trips of the chained collectors of cfg, those
// that failed first; chained is false when cfg has none.
func (s *Server) chainTripsOf(cfg *model.Config) (out allocapi.ChainTrips, chained bool) {
	var trips []allocapi.ChainTrip
	for i := range cfg.Collectors {
		c := &cfg.Collectors[i]
		if fetch.CollectorPolicy(c).Chain == nil {
			continue
		}
		chained = true
		if trip, ok := s.chains.ofCollector(c.Name); ok && trip.report != nil {
			trips = append(trips, allocapi.ChainTrip{Collector: c.Name, At: trip.at.UTC().Format(time.RFC3339),
				StaticTarget: trip.staticTarget, Target: model.CutTo(trip.target, maxViewCellBytes, true), Requests: trip.requests(),
				Failed: trip.report.Failed != "", Blocks: chainBlocks(trip.report, chainDiagramOptions{})})
		}
	}
	slices.SortStableFunc(trips, func(a, b allocapi.ChainTrip) int {
		switch {
		case a.Failed == b.Failed:
			return 0
		case a.Failed:
			return -1
		}
		return 1
	})
	out.Trips, out.Unlisted = allocapi.FitRows(trips)
	return out, chained
}
