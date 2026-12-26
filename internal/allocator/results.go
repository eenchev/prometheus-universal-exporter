package allocator

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The static targets are scraped by the members that own them, so each
// exporter's status page has the results of its share alone. The heartbeats
// tell the allocator of them (allocapi.TargetResults): the count of each
// result, and the targets whose last scrape was not a whole success. The
// status shows them together (ScrapesStatus), and the views of an entry, a
// rule and a member show each target's.

// resultUnknown is the result of a target its member has not told of: the
// member has yet to put the bundle with the target in force, says no
// results, or left the target out of a list grown too long.
const resultUnknown = "not reported"

// maxProblems bounds the targets a ScrapesStatus lists. The views, which can
// be filtered, list more.
const maxProblems = 50

// ScrapeResult is how the last scrape of a static target went, as the member
// that scrapes it reported.
type ScrapeResult struct {
	// Result is one of allocapi.Results, or "not reported".
	Result string `json:"result"`
	// Error says why it failed, or what a partial one could not read, At is
	// when it started, RFC 3339 in UTC, and Failures counts the failed
	// scrapes in a row. All are left out of a success.
	Error    string `json:"error,omitempty"`
	At       string `json:"at,omitempty"`
	Failures int    `json:"failures,omitempty"`
	// StatusPage is the status page of the exporter that scrapes it, ""
	// without a member or while its heartbeats say no path.
	StatusPage string `json:"status_page,omitempty"`
}

// rank orders results for a list: what needs attention first, then what is
// not known, then the successes.
func (r ScrapeResult) rank() int {
	switch r.Result {
	case resultUnknown:
		return 2*allocapi.ResultRank(allocapi.ResultSuccess) - 1
	default:
		return 2 * allocapi.ResultRank(r.Result)
	}
}

// problem says a result needs attention.
func problem(result string) bool {
	switch result {
	case allocapi.ResultFailed, allocapi.ResultStale, allocapi.ResultBackoff, allocapi.ResultPartial:
		return true
	}
	return false
}

// matchTexts are the texts of the result a filter is matched against.
func (r ScrapeResult) matchTexts() []string { return []string{r.Result, r.Error} }

// memberResults are the results a member's last heartbeat told of, by the
// target's name.
type memberResults struct {
	counts   map[string]int
	targets  map[string]allocapi.TargetResult
	unlisted int
}

// keptResults are the results a heartbeat says, as the allocator keeps them,
// nil for none. Whoever may heartbeat writes them, and they are shown, so a
// result that is none is left out, and an error is cut, freed of control
// characters and of what reads as a credential. The heartbeat's size bounds
// their number.
func keptResults(in *allocapi.TargetResults) *memberResults {
	if in == nil {
		return nil
	}
	out := &memberResults{counts: map[string]int{}, targets: make(map[string]allocapi.TargetResult, len(in.Targets)), unlisted: max(in.Unlisted, 0)}
	for result, n := range in.Counts {
		if slices.Contains(allocapi.Results, result) && n > 0 {
			out.counts[result] = n
		}
	}
	for _, t := range in.Targets {
		if !slices.Contains(allocapi.Results, t.Result) {
			continue
		}
		t.Error = model.CutTo(fetch.RedactText(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, t.Error)), allocapi.MaxResultErrorBytes, true)
		if _, err := time.Parse(time.RFC3339, t.At); err != nil {
			t.At = ""
		}
		t.Failures = max(t.Failures, 0)
		out.targets[t.Name] = t
	}
	return out
}

// resultReader gives the result of a static target by the member that
// scrapes it and its name.
type resultReader struct {
	members map[string]*member
	current map[string]bool
	pages   map[string]string
}

// resultsLocked reads the results of the members of list. The reader is used
// under a.mu too.
func (a *Allocator) resultsLocked(list []MemberStatus) resultReader {
	r := resultReader{members: a.members, current: map[string]bool{}, pages: map[string]string{}}
	for i := range list {
		m := &list[i]
		r.current[m.ID], r.pages[m.ID] = m.UpToDate, exporterStatus(m)
	}
	return r
}

func (r resultReader) of(id, name string) ScrapeResult {
	out := ScrapeResult{Result: resultUnknown, StatusPage: r.pages[id]}
	m := r.members[id]
	if m == nil || m.results == nil {
		return out
	}
	if t, ok := m.results.targets[name]; ok {
		out.Result, out.Error, out.At, out.Failures = t.Result, t.Error, t.At, t.Failures
		return out
	}
	// A member lists every target of its bundle that did not succeed. So one
	// it does not list succeeded, unless its bundle is an earlier one, which
	// may lack the target, or its list is cut.
	if r.current[id] && m.results.unlisted == 0 {
		out.Result = allocapi.ResultSuccess
	}
	return out
}

// ResultCount is how many static targets have a result.
type ResultCount struct {
	Result string `json:"result"`
	Count  int    `json:"count"`
}

// countResults counts results in the order the pages show them.
func countResults(counts map[string]int) []ResultCount {
	out := []ResultCount{}
	for result, n := range counts {
		if n > 0 {
			out = append(out, ResultCount{Result: result, Count: n})
		}
	}
	slices.SortFunc(out, func(x, y ResultCount) int {
		return cmp.Compare(ScrapeResult{Result: x.Result}.rank(), ScrapeResult{Result: y.Result}.rank())
	})
	return out
}

// ScrapesStatus is how the last scrapes of the static targets went over all
// the members of the member list, as their last heartbeats told.
type ScrapesStatus struct {
	// Results counts the targets by result, those that need attention first.
	// A target that drains is counted by both of its members.
	Results []ResultCount `json:"results"`
	// Problems are the first targets whose last scrape did not read all it
	// was to, the failed ones first, and ProblemsTotal counts them all.
	Problems      []ProblemTarget `json:"problems"`
	ProblemsTotal int             `json:"problems_total"`
	// Unreported are the members of the list that tell no results: they
	// have no bundle yet, or are of a version that does not tell them.
	Unreported []string `json:"unreported,omitempty"`
}

// Failed counts the targets whose last scrape failed, and OtherProblems the
// others that need attention.
func (s *ScrapesStatus) Failed() int {
	for _, r := range s.Results {
		if r.Result == allocapi.ResultFailed {
			return r.Count
		}
	}
	return 0
}

// OtherProblems says what Failed leaves out of ProblemsTotal.
func (s *ScrapesStatus) OtherProblems() int { return s.ProblemsTotal - s.Failed() }

// ProblemTarget is a static target whose last scrape needs attention.
type ProblemTarget struct {
	Name string `json:"name"`
	// Entry is the discovered_targets entry or rule it is of, "" for a
	// target the file writes, and Rule says it is a rule.
	Entry  string `json:"entry,omitempty"`
	Rule   bool   `json:"rule,omitempty"`
	Member string `json:"member"`
	ScrapeResult
}

// scrapesLocked is the results of the members of list that are in the member
// list; nil without static targets. Called under a.mu.
func (a *Allocator) scrapesLocked(list []MemberStatus) *ScrapesStatus {
	in := a.inputs
	if in == nil || in.Targets == nil || len(in.Targets.Targets) == 0 {
		return nil
	}
	out := &ScrapesStatus{Problems: []ProblemTarget{}}
	counts := map[string]int{}
	results := a.resultsLocked(list)
	for i := range list {
		id := list[i].ID
		m := a.members[id]
		if !list[i].InList || m == nil {
			continue
		}
		if m.results == nil {
			out.Unreported = append(out.Unreported, id)
			continue
		}
		for result, n := range m.results.counts {
			counts[result] += n
			if problem(result) {
				out.ProblemsTotal += n
			}
		}
		for name, t := range m.results.targets {
			if !problem(t.Result) {
				continue
			}
			p := ProblemTarget{Name: name, Member: id, ScrapeResult: results.of(id, name)}
			if at, ok := in.targetIndex[name]; ok && at < len(in.origins) {
				p.Entry = in.origins[at]
				p.Rule = in.rules != nil && in.rules.staticNames[p.Entry]
			}
			out.Problems = append(out.Problems, p)
		}
	}
	out.Results = countResults(counts)
	slices.SortFunc(out.Problems, func(x, y ProblemTarget) int {
		return cmp.Or(cmp.Compare(x.rank(), y.rank()), strings.Compare(x.Name, y.Name), strings.Compare(x.Member, y.Member))
	})
	out.Problems = slices.Clip(out.Problems[:min(len(out.Problems), maxProblems)])
	return out
}

// problemsOfLocked counts the targets of each origin whose owner told of a
// result that needs attention, by the origin's name. Called under a.mu.
func (a *Allocator) problemsOfLocked(plan *placement) map[string]int {
	out := map[string]int{}
	in := a.inputs
	for id, m := range a.members {
		if m.results == nil {
			continue
		}
		for name, t := range m.results.targets {
			if i, ok := in.targetIndex[name]; ok && problem(t.Result) && i < len(in.origins) && plan.owner[in.shardKeys[i]] == id {
				out[in.origins[i]]++
			}
		}
	}
	return out
}

// sortByResult orders the targets of a view: those whose last scrape needs
// attention first, and by name.
func sortByResult[T any](targets []T, of func(*T) *MemberStaticTarget) {
	slices.SortFunc(targets, func(x, y T) int {
		a, b := of(&x), of(&y)
		return cmp.Or(cmp.Compare(a.Scrape.rank(), b.Scrape.rank()), strings.Compare(a.Name, b.Name))
	})
}
