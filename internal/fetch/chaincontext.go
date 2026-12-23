//go:build !select_request_types || request_type_http

package fetch

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"time"
)

// What only a chain (chain.go) puts in the context of its requests, read by
// the shared request code (chainreport.go, requesttrace.go).

// withChainTrip returns ctx for the requests of a chain whose origin is
// origin.
func withChainTrip(ctx context.Context, origin *url.URL) context.Context {
	jar, _ := cookiejar.New(nil)
	ctx = context.WithValue(ctx, chainLoginKey{}, new(chainLogin))
	return context.WithValue(ctx, chainTripKey{}, &chainTrip{origin: origin, jar: jar})
}

// withChainStep returns ctx for the requests of a step, or of one of its
// items.
func withChainStep(ctx context.Context, state *chainStepState) context.Context {
	return context.WithValue(ctx, chainStepKey{}, state)
}

// keepSecret notes the text of a value marked secret, of each entry of a
// list one, and of each field of an entry that is an object, which
// {{each.<field>}} sends.
func (t *chainTrip) keepSecret(value any) {
	texts := secretTexts(nil, value)
	t.mu.Lock()
	defer t.mu.Unlock()
	secrets := slices.Clone(t.secrets)
	for _, text := range texts {
		secrets = append(secrets, newChainSecret(text))
	}
	slices.SortFunc(secrets, func(a, b chainSecret) int {
		return cmp.Or(cmp.Compare(len(b.forms[0]), len(a.forms[0])), cmp.Compare(a.forms[0], b.forms[0]))
	})
	t.secrets = slices.CompactFunc(secrets, func(a, b chainSecret) bool { return a.forms[0] == b.forms[0] })
}

// newChainSecret is text with its forms: path-escaped, query-escaped and as
// JSON writes it, each when it differs. They are made once, since a secret
// list of 1000 entries is looked for in every header of 1000 items.
func newChainSecret(text string) chainSecret {
	inJSON, _ := json.Marshal(text)
	secret := chainSecret{forms: []string{text}}
	for _, form := range []string{url.PathEscape(text), url.QueryEscape(text), string(inJSON[1 : len(inJSON)-1])} {
		if !slices.Contains(secret.forms, form) {
			secret.forms = append(secret.forms, form)
		}
	}
	return secret
}

// shortestSecretNumber is the fewest characters of a number in a secret
// list's object that is masked: a count or a place such as 1 stands in every
// address and port, which would be shown as ***.
const shortestSecretNumber = 4

// secretTexts adds the texts of a secret value to texts. A field's true,
// false or null is no secret, and would mask the word wherever it stands.
func secretTexts(texts []string, value any) []string {
	switch v := value.(type) {
	case nil, bool:
		return texts
	case []any:
		for _, entry := range v {
			texts = secretTexts(texts, entry)
		}
		return texts
	case map[string]any:
		for _, field := range v {
			if n, ok := field.(json.Number); ok && len(n) < shortestSecretNumber {
				continue
			}
			texts = secretTexts(texts, field)
		}
	}
	if text := chainText(value); text != "" {
		texts = append(texts, text)
	}
	return texts
}

// cancelLastRequest records the last request of ctx's trace, a fan-out
// item's, that ended without an answer, or has not ended, as cancelled for
// why rather than failed.
func cancelLastRequest(ctx context.Context, why string) {
	onLastRequest(ctx, func(r *TracedRequest) {
		if r.Outcome != "" && !r.Failed {
			return
		}
		if r.Duration == 0 {
			r.Duration = time.Since(r.started)
		}
		r.Outcome, r.Failed, r.Cancelled = why, false, true
	})
}

// markTripFailed records that the trip failed on the last request of ctx's
// trace that was made for step, and for its fan-out item, from 1, when
// item is not 0.
func markTripFailed(ctx context.Context, step string, item int) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.requests) - 1; i >= 0; i-- {
		if r := &t.requests[i]; r.Step == step && (item == 0 || r.Item == item) {
			r.TripFailed = true
			return
		}
	}
}
