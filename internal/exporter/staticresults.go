package exporter

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// In allocator mode the static targets are spread over the replicas, and so
// are their results: each replica's status page has those of its own share.
// The heartbeats tell the Target Allocator of them, so its page can show the
// result of every target, wherever it is scraped, as one table.

// StaticResults is how the last scrape of each static target in force went,
// for a heartbeat: the count of each result, and the targets that need
// attention with why, as many as allocapi.MaxResultsBytes holds, those that
// failed first. An error is told as a probe's caller is, whatever
// web.ui.debug is: the allocator's page has readers of its own.
func (s *Server) StaticResults() *allocapi.TargetResults {
	_, file := s.manager.InForce()
	targets := staticTargetsOf(file)
	out := &allocapi.TargetResults{Counts: map[string]int{}}
	var listed []allocapi.TargetResult
	s.staticMu.Lock()
	for i := range targets {
		t := &targets[i]
		r := allocapi.TargetResult{Name: t.Name, Result: statusNotScraped}
		if st := s.staticStatus[t.Name]; st != nil && st.last.collector == t.Collector && st.last.target == t.Target {
			r.Result = staticResult(st.last)
			if r.Result != statusSuccess {
				r.At = st.last.started.UTC().Format(time.RFC3339)
				r.Failures = st.failures
				r.Error = st.callerText
				if st.last.ok {
					r.Error = st.last.partial
				}
			}
		}
		out.Counts[r.Result]++
		if r.Result != statusSuccess {
			listed = append(listed, r)
		}
	}
	s.staticMu.Unlock()
	slices.SortFunc(listed, func(a, b allocapi.TargetResult) int {
		return cmp.Or(cmp.Compare(allocapi.ResultRank(a.Result), allocapi.ResultRank(b.Result)), strings.Compare(a.Name, b.Name))
	})
	size := 0
	for i := range listed {
		r := &listed[i]
		r.Error = model.CutTo(r.Error, allocapi.MaxResultErrorBytes, true)
		body, err := json.Marshal(r)
		if err != nil {
			continue
		}
		if size += len(body) + 1; size > allocapi.MaxResultsBytes {
			out.Unlisted = len(listed) - i
			break
		}
		out.Targets = append(out.Targets, *r)
	}
	return out
}
