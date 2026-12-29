package fetch

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// heldToken is an access token got with a request and kept while it lasts,
// for the sources the exporter logs in to itself: a vault store, and Google's
// token endpoints. The logins of collectors keep theirs in caches of their
// own, by collector and target (logincache.go, internal/fetch/mailauth).
type heldToken struct {
	// asking is held by the request that asks for a token, so the others
	// wait for the one token, each no longer than its own deadline.
	asking chan struct{}

	mu sync.Mutex
	// token is the one kept, "" for none, and expires when it is used no
	// more, zero for one kept until it is refused.
	token   string
	expires time.Time
}

func newHeldToken() *heldToken { return &heldToken{asking: make(chan struct{}, 1)} }

// current is the token kept, false when there is none that lasts.
func (h *heldToken) current() (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.token, h.token != "" && (h.expires.IsZero() || secretNow.Get()().Before(h.expires))
}

// get is the token kept while it lasts, which kept says, and otherwise the
// one ask gives, which is kept until the time it gives with it.
func (h *heldToken) get(ctx context.Context, ask func() (token string, expires time.Time, err error)) (token string, kept bool, err error) {
	if token, ok := h.current(); ok {
		return token, true, nil
	}
	select {
	case h.asking <- struct{}{}:
		defer func() { <-h.asking }()
	case <-ctx.Done():
		return "", false, fmt.Errorf("waiting for the access token another request asks for: %w", ctx.Err())
	}
	if token, ok := h.current(); ok {
		return token, true, nil
	}
	token, expires, err := ask()
	if err != nil {
		return "", false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.token, h.expires = token, expires
	return token, false, nil
}

// forget drops token, after it was refused, so the next request asks for
// another. A newer one that another request asked for meanwhile is kept.
func (h *heldToken) forget(token string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.token == token {
		h.token = ""
	}
}
