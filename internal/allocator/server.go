package allocator

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/webguard"
)

// MaxWait is the longest the wait parameter of a request for a bundle, or
// for a snapshot, holds it: a longer one is shortened to it.
const MaxWait = 60 * time.Second

// maxHeartbeatBytes bounds a heartbeat's body.
const maxHeartbeatBytes = 64 << 10

// Handler serves the allocator's API. With a token, every endpoint but
// /health and /ready answers 401 to a request whose Authorization header is
// not "Bearer <token>". A browser cannot send a bearer token, so what a
// person reads in one also takes the token as Basic auth's password (browsable).
func (a *Allocator) Handler(token string) http.Handler {
	if token == "" {
		return a.handler(nil)
	}
	return a.handler(func() (string, error) { return token, nil })
}

// HandlerReading is Handler with the token of f, read again when the file
// changes (TokenFile).
func (a *Allocator) HandlerReading(f *TokenFile) http.Handler {
	return a.handler(f.Token)
}

// handler is Handler with token giving the token for each request, nil for
// none.
func (a *Allocator) handler(token func() (string, error)) http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("POST "+allocapi.HeartbeatPath, a.serveHeartbeat)
	api.HandleFunc("POST "+allocapi.ViewsPath, a.serveViews)
	api.HandleFunc("GET "+allocapi.BundlePath, a.serveBundle)
	api.HandleFunc("GET "+allocapi.SDPathPrefix+"{job}", a.serveSD)
	api.HandleFunc("GET "+allocapi.OwnersPath, a.serveOwners)
	api.HandleFunc("GET /metrics", a.serveMetrics)
	api.HandleFunc("GET "+PeerPath, a.servePeer)
	api.HandleFunc("POST "+VotePath, a.serveVote)
	api.HandleFunc("GET "+SnapshotPath, a.serveSnapshot)
	api.HandleFunc("GET /{$}", a.uiPage(a.serveStatusPage))
	api.HandleFunc("GET "+StatusPath, a.serveStatus)
	api.HandleFunc("GET "+EndpointsPath, a.uiPage(a.serveEndpointsPage))
	mux := http.NewServeMux()
	guarded := http.Handler(api)
	if token == nil && a.allowedHosts != nil {
		guarded = a.hostGuard(api)
	}
	mux.Handle("/", sameOriginOnly(authorized(token, guarded)))
	// /health is the exporter's name for it, which --healthcheck=health and
	// the chart ask.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("OK\n")) })
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) {
		if !a.Ready() {
			http.Error(w, "the allocator is shutting down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("OK\n"))
	})
	return mux
}

// sameOriginOnly refuses with 403, before the token is looked at, a request
// that is not a GET or HEAD and that a browser marks as made by a page of
// another site or of another origin of the same site (webguard.CrossSite:
// Sec-Fetch-Site cross-site or same-site, or, over plain HTTP, where the
// browser sends no Sec-Fetch-Site, an Origin that is not the allocator's). An allocator without a token answers whoever
// reaches it, and a page open in a browser on its network reaches it. A form
// posted from there is a heartbeat, and a heartbeat names the address that
// Prometheus is sent to for a member's probes. An exporter, Prometheus and
// curl send no such header, and pass.
//
// A GET is let through, though the exporter refuses it too
// (exporter/crosssite.go). No GET of the allocator changes anything, a page
// of another site cannot read its answer, and the exporter's status page
// links to the allocator's view of its member, which is a navigation from
// another origin.
func sameOriginOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		why, cross := webguard.CrossSite(r)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && cross {
			http.Error(w, fmt.Sprintf("the browser says this request comes from a page of another site (%s); the allocator takes a heartbeat from its exporters only", why), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authorized refuses a request without the token, when there is one, and
// every request while the token cannot be had. The token is compared in
// constant time.
//
// A browser cannot send a bearer token. So the requests a person makes to
// read the allocator (GET or HEAD of the status page, the status and
// /metrics; browsable) also take the token as the Basic auth password, with
// any user name, and their 401 asks for it, so the browser prompts. Only
// those requests do: a browser sends Basic credentials it was given with any
// request to the allocator, including one from a page of another site. None
// of those requests changes anything, and another site cannot read their
// answers. The token is never taken from the URL, which logs and browser
// history keep.
func authorized(token func() (string, error), next http.Handler) http.Handler {
	if token == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current, err := token()
		if err == nil && (bearerToken(r, current) || browsable(r) && basicToken(r, current)) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="pue-allocator"`)
		if browsable(r) {
			w.Header().Add("WWW-Authenticate", `Basic realm="pue-allocator", charset="UTF-8"`)
			http.Error(w, "this page needs the allocator's token: as the password of Basic auth, of any user name, or as a bearer token in the Authorization header", http.StatusUnauthorized)
			return
		}
		http.Error(w, "this endpoint needs the allocator's bearer token in the Authorization header", http.StatusUnauthorized)
	})
}

// browsable says r reads what a person reads in a browser: the status page,
// the status, the endpoints page or /metrics.
func browsable(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.URL.Path {
	case "/", StatusPath, EndpointsPath, "/metrics":
		return true
	}
	return false
}

// basicToken says r carries Basic auth whose password is token, compared in
// constant time; the user name is not looked at.
func basicToken(r *http.Request, token string) bool {
	_, password, ok := r.BasicAuth()
	return ok && sameToken(password, token)
}

// bearerToken says r's Authorization is the bearer token token. The scheme's
// name is taken in any case (RFC 9110).
func bearerToken(r *http.Request, token string) bool {
	scheme, given, found := strings.Cut(r.Header.Get("Authorization"), " ")
	return found && strings.EqualFold(scheme, "Bearer") && sameToken(strings.TrimLeft(given, " "), token)
}

// sameToken compares the SHA-256 digests of given and token in constant
// time. The tokens themselves would be compared faster when their lengths
// differ, which would tell the token's length.
func sameToken(given, token string) bool {
	a, b := sha256.Sum256([]byte(given)), sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// readPosted reads the JSON an exporter posts into v, and answers the request
// itself, returning false, when it is larger than most bytes or not the JSON of
// kind. what opens the refusal, such as "the heartbeat is".
func readPosted(w http.ResponseWriter, r *http.Request, most int64, v any, what, kind string) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, most)).Decode(v)
	if err == nil {
		return true
	}
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		http.Error(w, fmt.Sprintf("%s larger than %d bytes, more than any exporter posts", what, most), http.StatusRequestEntityTooLarge)
		return false
	}
	http.Error(w, what+" not a JSON object as "+kind+" describes: "+err.Error(), http.StatusBadRequest)
	return false
}

func (a *Allocator) serveHeartbeat(w http.ResponseWriter, r *http.Request) {
	var hb allocapi.Heartbeat
	if !readPosted(w, r, maxHeartbeatBytes, &hb, "the heartbeat is", "allocapi.Heartbeat") {
		return
	}
	reply, err := a.Heartbeat(hb)
	switch {
	case errors.Is(err, ErrTooManyMembers):
		// Retry-After is the member TTL: the soonest a silent member can
		// have freed its place.
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(a.memberTTL.Seconds()))))
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, reply)
}

// maxInstanceBytes bounds a heartbeat's instance, which the allocator keeps
// for each member.
const maxInstanceBytes = 64

// checkHeartbeat refuses a heartbeat without a member, an address to probe
// it at, an instance or a sequence.
func checkHeartbeat(hb allocapi.Heartbeat) error {
	if strings.TrimSpace(hb.Member) == "" || len(hb.Member) > 253 || model.HasControl(hb.Member) {
		return fmt.Errorf("%w; member %q is not a replica's id: give its pod or host name, at most 253 bytes", ErrBadHeartbeat, hb.Member)
	}
	if !allocapi.ValidAddress(hb.Advertise) {
		return fmt.Errorf("%w; advertise %q is not a host:port, a host name or an IP address without a scheme and a port from 1 to 65535", ErrBadHeartbeat, hb.Advertise)
	}
	if hb.Instance == "" || len(hb.Instance) > maxInstanceBytes {
		return fmt.Errorf("%w; instance %q is not a replica process's name of 1 to %d bytes", ErrBadHeartbeat, hb.Instance, maxInstanceBytes)
	}
	if hb.Sequence == 0 {
		return fmt.Errorf("%w; the sequence counts a replica's heartbeats from 1", ErrBadHeartbeat)
	}
	return nil
}

// linkablePath is a heartbeat's static targets path, which the allocator
// keeps for each member, when the page can link it, and "" otherwise. A
// linkable path is a clean absolute path of at most
// maxStaticTargetsPathBytes, not /, without a query, a fragment, an escape, a
// backslash, a space or a control character. A path it cannot link is
// dropped, and the heartbeat is taken all the same. The path is only for the
// page's links, and the exporter takes a --web.static-targets-path of any
// length, so a replica is never kept out of the member list over it.
func linkablePath(p string) string {
	if len(p) > maxStaticTargetsPathBytes || !strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "/" || strings.ContainsAny(p, "?#%\\") || strings.ContainsFunc(p, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return ""
	}
	return p
}

// maxStaticTargetsPathBytes bounds a heartbeat's static targets path that
// the allocator keeps.
const maxStaticTargetsPathBytes = 256

// serveBundle answers GET /v1/bundle?member=<id>[&wait=<duration>]. An
// If-None-Match naming the generation the replica has makes it a long poll:
// the answer waits, for wait at most, until the member's bundle is another,
// and is 304 if it never is. Until the member list has formed the answer is
// 503: the allocator cannot yet tell a replica's share from nothing, and the
// replica keeps what it has.
func (a *Allocator) serveBundle(w http.ResponseWriter, r *http.Request) {
	member := r.URL.Query().Get("member")
	if strings.TrimSpace(member) == "" {
		http.Error(w, "the member parameter is required: the replica's id, as its heartbeats give it", http.StatusBadRequest)
		return
	}
	expired, stop, ok := a.waitOf(w, r)
	if !ok {
		return
	}
	defer stop()
	have := etagValue(r.Header.Get("If-None-Match"))
	for {
		changes := a.changes()
		b := a.Bundle(member)
		if b != nil && (have == "" || b.Generation != have) {
			w.Header().Set("ETag", `"`+b.Generation+`"`)
			writeJSONTo(w, r, b)
			return
		}
		select {
		case <-changes:
			continue
		case <-r.Context().Done():
			return
		case <-a.stopping:
		case <-expired:
		}
		if b = a.Bundle(member); b == nil {
			w.Header().Set("Retry-After", "5")
			http.Error(w, ErrNotSettled.Error(), http.StatusServiceUnavailable)
			return
		}
		if b.Generation != have {
			continue
		}
		w.Header().Set("ETag", `"`+b.Generation+`"`)
		w.WriteHeader(http.StatusNotModified)
		return
	}
}

// waitOf reads the wait parameter of a long poll, for MaxWait at most:
// expired is closed once it is over, at once without one, and stop ends the
// wait. ok is false when it is no duration, which has then been answered.
func (a *Allocator) waitOf(w http.ResponseWriter, r *http.Request) (expired <-chan struct{}, stop func(), ok bool) {
	var wait time.Duration
	if raw := r.URL.Query().Get("wait"); raw != "" {
		var err error
		if wait, err = time.ParseDuration(raw); err != nil || wait < 0 {
			http.Error(w, fmt.Sprintf("the wait parameter %q is not a duration such as 30s", raw), http.StatusBadRequest)
			return nil, nil, false
		}
	}
	over := make(chan struct{})
	if wait == 0 {
		close(over)
		return over, func() {}, true
	}
	timer := a.clock.AfterFunc(min(wait, MaxWait), func() { close(over) })
	return over, func() { timer.Stop() }, true
}

// etagValue is the generation an If-None-Match names: the first entity tag,
// with its quotes and a weak tag's W/ taken off.
func etagValue(header string) string {
	first, _, _ := strings.Cut(header, ",")
	first = strings.TrimPrefix(strings.TrimSpace(first), "W/")
	return strings.Trim(first, `"`)
}

func (a *Allocator) serveSD(w http.ResponseWriter, r *http.Request) {
	groups, err := a.SD(r.PathValue("job"))
	switch {
	case errors.Is(err, ErrUnknownJob):
		http.Error(w, fmt.Sprintf("there is no probe job %q in the allocator's probe targets file", r.PathValue("job")), http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSONTo(w, r, groups)
}

func (a *Allocator) serveMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_ = a.WriteMetrics(w)
}

func writeJSON(w http.ResponseWriter, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(body, '\n'))
}

// SetAllowedHosts sets --web.allowed-hosts, the names besides those that
// cannot be rebound that an allocator without a token answers by, and turns
// the guard on, as main always does, before Handler. An Allocator it is not
// set on, as in tests that ask by httptest's example.com, answers every
// Host.
func (a *Allocator) SetAllowedHosts(h *webguard.Hosts) { a.allowedHosts = h }

// hostGuard refuses, with 403, a request whose Host is a name that DNS
// rebinding could have pointed at the allocator, unless --web.allowed-hosts
// lists it (webguard.Hosts). It guards an allocator without a token, which
// answers whoever reaches it: a page of another site, its name pointed at
// the allocator's address, would reach it as one of its own pages, and could
// heartbeat a member of its own, which Prometheus then sends probes to.
func (a *Allocator) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := a.allowedHosts.Allow(r.Host); err != nil {
			http.Error(w, fmt.Sprintf("the allocator has no token (--web.token-file), and this request reached it by the name %q, which a page of another site could point at it (DNS rebinding); reach it by its address, by localhost or by an internal name, list the name in --web.allowed-hosts, or give it a token", r.Host), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
