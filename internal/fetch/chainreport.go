package fetch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// What a chain of requests (chain.go) tells the rest of the exporter, and
// the state its requests share through their context. These are outside
// the http type's build constraint because the shared request code reads
// them: the cookie jar, the one relogin of a trip, the redirects kept to
// the target's origin, and the step a request is counted and traced under.

// ChainReport is how the requests of a chain went, in the order of its
// steps, the first request included, each step that was not reached too.
type ChainReport struct {
	// Answer is the collector's answer: last or all.
	Answer string
	Steps  []ChainStepReport
	// Failed is where the trip failed, written as an error starts, such as
	// step "detail" or step "last_build" item 3 of 40 ("web"); "" when no
	// step failed. FailedStep is the step's name.
	Failed     string
	FailedStep string
	// FailedItem and Items are, for a fan-out item that failed the trip,
	// its place from 1 and how many items the fan-out asked for.
	FailedItem, Items int
}

// The states of a step, as a report and the workflow diagram name them.
const (
	ChainStepOK         = "ok"
	ChainStepFailed     = "failed"
	ChainStepTimedOut   = "timed out"
	ChainStepNotReached = "not reached"
	// ChainStepSkipped is a step whose when gave false.
	ChainStepSkipped = "skipped"
)

// ChainStepReport is how one step went.
type ChainStepReport struct {
	Name   string
	Method string
	// When is the step's condition, "" for none.
	When string
	// URL is the URL the step's request was sent to, its credentials and
	// query values masked; for a fan-out, its first item's. "" for a step
	// not reached.
	URL string
	// State is one of the ChainStep states.
	State string
	// Error is why the step failed: a status, a message, or the value not
	// found; for a fan-out under skip, the first item's that failed.
	Error string
	// Deadline is whose deadline ran out, for a step that timed out.
	Deadline string
	// Status, Headers and Bytes are the step's answer: its status, its
	// headers and its body's size; for a fan-out, those of its last item
	// answered.
	Status  int
	Headers http.Header
	Bytes   int
	// Started is when the step began, and Duration how long it took.
	Started  time.Time
	Duration time.Duration
	// Requests is how many requests the step sent, each fan-out item and
	// each retry counted.
	Requests int
	// Values are the values the step read, in name order.
	Values []ChainValueReport
	// ForEach says the step is a fan-out. ItemsTotal is how many entries
	// its list had, ItemsCut how many max_items left out, ItemsFailed how
	// many items failed, and Items each item asked for, in order.
	ForEach                           bool
	OnItemError                       string
	ItemsTotal, ItemsCut, ItemsFailed int
	Items                             []ChainItemReport
	// Excerpt is the start of the step's answer, for a debug report.
	Excerpt string
	// Trip is how the step's request went ($timings and the rest), nil for
	// a fan-out and for a step without one.
	Trip *HTTPTrip
}

// ChainValueReport is a value a step read: its name, and its text, *** for
// a secret value.
type ChainValueReport struct {
	Name   string
	Text   string
	Secret bool
	// Found says the value was found; an optional value not found is
	// empty.
	Found bool
}

// ChainItemReport is how one item of a fan-out went.
type ChainItemReport struct {
	// Index is the item's place, from 0, and Each its entry as text.
	Index int
	Each  string
	// Entry is the entry as the list held it, for the answer document.
	Entry    any
	URL      string
	Status   int
	Headers  http.Header
	Bytes    int
	Duration time.Duration
	// Error is why the item failed, "" when it did not.
	Error string
	// Body is the item's answer, kept for the answer document.
	Body []byte
	// Trip is how the item's request went.
	Trip *HTTPTrip
}

// Cancelled says the item was in flight when another failed the fan-out
// under on_item_error: fail. Its Error says so, but it did not fail.
func (i ChainItemReport) Cancelled() bool { return i.Error == ChainItemCancelled }

// Failed says the item failed.
func (i ChainItemReport) Failed() bool { return i.Error != "" && !i.Cancelled() }

// ItemsCancelled is how many of a fan-out's items were cancelled.
func (s ChainStepReport) ItemsCancelled() int {
	n := 0
	for _, item := range s.Items {
		if item.Cancelled() {
			n++
		}
	}
	return n
}

// Reached says the step was made: the trip came to it, and its when did not
// skip it.
func (s ChainStepReport) Reached() bool {
	return s.State != ChainStepNotReached && s.State != ChainStepSkipped
}

// ChainError is a chain that failed at a step: the error, which starts
// with where, and how the chain went until then.
type ChainError struct {
	Report *ChainReport
	err    error
}

func (e *ChainError) Error() string { return e.Report.Failed + ": " + e.err.Error() }

func (e *ChainError) Unwrap() error { return e.err }

// pastedChain runs a chain on answers pasted on the Collectors page, nil in a
// build without the http type (chain.go).
var pastedChain func(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, first *HTTPResponse, steps map[string]*HTTPResponse) (*HTTPResponse, error)

// PastedChain runs c's chain on the answers pasted on the Collectors page: first
// is the first request's, and steps each step's by name. It returns ok
// false for a collector without a chain, or a build without the http type.
func PastedChain(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, first *HTTPResponse, steps map[string]*HTTPResponse) (response *HTTPResponse, ok bool, err error) {
	if pastedChain == nil || CollectorPolicy(c).Chain == nil {
		return nil, false, nil
	}
	response, err = pastedChain(ctx, target, c, overrides, first, steps)
	return response, true, err
}

// chainTrip is what the requests of one trip of a chain share.
type chainTrip struct {
	// origin is the target's origin, the first request's URL, which every
	// request of the chain, redirects included, keeps to.
	origin *url.URL
	// jar holds the cookies the answers set, sent with the later steps.
	// It starts empty at each trip and is never kept.
	jar http.CookieJar
	// mu guards what follows.
	mu sync.Mutex
	// relogged is set once a step's answer made the login log in again:
	// once per trip. refused is the token that answer refused.
	relogged bool
	refused  string
	// secrets are the texts of the values marked secret read so far, the
	// longest first, which a URL, a header or an error shows as ***
	// (maskSecrets). The slice is replaced, never changed, so it may be read
	// without mu once taken.
	secrets []chainSecret
}

// chainSecret is the text of a secret value, first, and the other ways it may
// be written where it is masked (newChainSecret).
type chainSecret struct{ forms []string }

// secretsRead are the secrets read so far.
func (t *chainTrip) secretsRead() []chainSecret {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.secrets
}

// maskSecrets is s with each secret value of the chain ctx's request
// belongs to written as ***, as it is, path-escaped, query-escaped and as
// JSON writes it; s as it is outside a chain. The longest secrets go first,
// so one that begins another leaves none of the other's rest shown.
func maskSecrets(ctx context.Context, s string) string {
	trip := chainTripOf(ctx)
	if trip == nil {
		return s
	}
	for _, secret := range trip.secretsRead() {
		for _, form := range secret.forms {
			s = strings.ReplaceAll(s, form, "***")
		}
	}
	return s
}

// maskHeaderSecrets is header with the secret values in its values masked
// (maskSecrets), header itself when there is none to mask.
func maskHeaderSecrets(ctx context.Context, header http.Header) http.Header {
	trip := chainTripOf(ctx)
	if trip == nil || header == nil {
		return header
	}
	if len(trip.secretsRead()) == 0 {
		return header
	}
	masked := make(http.Header, len(header))
	for name, values := range header {
		for _, value := range values {
			masked[name] = append(masked[name], maskSecrets(ctx, value))
		}
	}
	return masked
}

type chainTripKey struct{}

// chainStepState is the step a request is made for, and the count of the
// requests it sent.
type chainStepState struct {
	name     string
	item     int // the fan-out item, from 1; 0 for none
	requests *atomic.Int64
}

type chainStepKey struct{}

// chainTripOf is the chain ctx's requests belong to, nil for none.
func chainTripOf(ctx context.Context) *chainTrip {
	trip, _ := ctx.Value(chainTripKey{}).(*chainTrip)
	return trip
}

// chainStepOf is the step ctx's request is made for, nil for none.
func chainStepOf(ctx context.Context) *chainStepState {
	state, _ := ctx.Value(chainStepKey{}).(*chainStepState)
	return state
}

// countChainRequest counts a request a step sends.
func countChainRequest(ctx context.Context) {
	if state := chainStepOf(ctx); state != nil {
		state.requests.Add(1)
	}
}

// mayRelogin reports whether the login may give another token for an answer
// that refused token to the request in ctx: always outside a chain, and in
// one for the first token refused. Items of a fan-out sent at once may all be
// refused that token: the first one's login serves them all, so each is
// sent again with its token.
func mayRelogin(ctx context.Context, token string) bool {
	trip := chainTripOf(ctx)
	if trip == nil {
		return true
	}
	trip.mu.Lock()
	defer trip.mu.Unlock()
	if !trip.relogged {
		trip.relogged, trip.refused = true, token
		return true
	}
	return token == trip.refused
}

// chainRedirect refuses a redirect, to u, that leaves the origin of the
// chain ctx's request belongs to.
func chainRedirect(ctx context.Context, u *url.URL) error {
	trip := chainTripOf(ctx)
	if trip == nil || sameOrigin(trip.origin, u) {
		return nil
	}
	return fmt.Errorf("redirect to %s refused: it leads to another origin than the target's, %s; a chain asks one target only: %w", RedactURL(u, MaskQueryValues), originOf(trip.origin), ErrTargetRefused)
}

// JQSteps is $steps, and a Python script's steps: each step of the chain
// that was reached, by name, as an object of its status, headers (their
// names in lower case, each one's values joined by ", ", as $headers has
// them), duration_seconds and url, the values of its query parameters
// named as credentials masked (MaskCredentialQueryValues); a fan-out step
// as a list of those, one per item, in order. It is nil, null to a rule,
// for a response without a chain.
func (r *ChainReport) JQSteps() any {
	if r == nil {
		return nil
	}
	steps := make(map[string]any, len(r.Steps))
	for _, step := range r.Steps {
		if !step.Reached() {
			continue
		}
		if !step.ForEach {
			steps[step.Name] = jqStep(step.Status, step.Headers, step.Duration, step.URL)
			continue
		}
		items := make([]any, 0, len(step.Items))
		for _, item := range step.Items {
			described := jqStep(item.Status, item.Headers, item.Duration, item.URL)
			if item.Error != "" {
				described["error"] = item.Error
			}
			items = append(items, described)
		}
		steps[step.Name] = items
	}
	return steps
}

// jqStep is one request of $steps.
func jqStep(status int, header http.Header, duration time.Duration, shown string) map[string]any {
	headers := make(map[string]any, len(header))
	for name, values := range header {
		headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	var statusValue any
	if status != 0 {
		statusValue = status
	}
	return map[string]any{"status": statusValue, "headers": headers, "duration_seconds": duration.Seconds(), "url": shown}
}

// Summary is a copy of the report with what a workflow diagram shows and no
// more: no answer's body, start, headers or trip, which a report kept after
// its trip, such as the status page's of the last trip, need not hold. A
// fan-out of 1000 items answered with 1 MiB each would keep 1 GiB.
func (r *ChainReport) Summary() *ChainReport {
	if r == nil {
		return nil
	}
	out := *r
	out.Steps = make([]ChainStepReport, len(r.Steps))
	for i, step := range r.Steps {
		step.Headers, step.Trip, step.Excerpt = nil, nil, ""
		items := make([]ChainItemReport, len(step.Items))
		for j, item := range step.Items {
			items[j] = ChainItemReport{Index: item.Index, Each: item.Each, URL: item.URL, Status: item.Status, Bytes: item.Bytes, Duration: item.Duration, Error: item.Error}
		}
		step.Items = items
		out.Steps[i] = step
	}
	return &out
}
