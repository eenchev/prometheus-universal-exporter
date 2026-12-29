package fetch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"math/big"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// What the logins that trade a refresh token for an access token share: an
// oauth2 login of an http or graphite collector (loginoauth2.go), and the
// xoauth2 of the mail types (internal/fetch/mailauth). It is outside the
// build tags of the types that log in.

// maxRefreshGrants bounds the refresh tokens kept in place of a file's, beside
// one for each static target (StaticTargets).
const maxRefreshGrants = 1000

// mostRefreshGrants is how many refresh tokens are kept in place of a file's.
func mostRefreshGrants() int { return maxRefreshGrants + StaticTargets() }

// refreshGrants holds the refresh tokens that token endpoints returned in
// place of the ones sent, by the endpoint and the token the file holds
// (refreshGrantKey). An endpoint that rotates refresh tokens (Microsoft's
// identity platform, and Okta and Auth0 with rotation on) expects the new
// one from then on and may refuse the old. One that is sent a token twice may
// take it for stolen and revoke every token that came of it. So every login
// that sends the same file's token to the same endpoint, of whichever
// collector and scopes, shares one entry, and they are made one at a time.
//
// The new token is sent until the file changes, which means the operator put
// another one in place. The file itself is never written, since it lives in
// a Secret mounted read-only: a login's keep_file is what a restart reads the
// new token from.
var refreshGrants = struct {
	sync.Mutex
	byKey map[string]*refreshGrant
}{byKey: map[string]*refreshGrant{}}

// refreshGrant is one refresh token of a file, at one endpoint. Its fields
// are locked by refreshGrants, asking excepted.
type refreshGrant struct {
	// current is the token the endpoint answered in place of the file's, ""
	// while it has answered none; at is when it was answered, as a keep file
	// says of one read from it.
	current string
	at      time.Time
	// asking is a channel of one place that the login asking the endpoint
	// takes.
	asking chan struct{}
	// users are the logins that ask or wait: the entry stays while there
	// are any.
	users int
	used  time.Time
	// kept are the keep files of the logins that sent the token, by path.
	kept map[string]keptRefresh
}

// keptRefresh is what this exporter knows of a grant's token in one keep file:
// the token it last read from it or wrote to it, "" for none, and whether it
// has done either yet.
type keptRefresh struct {
	token string
	known bool
}

// keptRefreshToken is the name of the value a keep file holds a refresh
// token as.
const keptRefreshToken = "refresh_token"

// refreshKeepWarning is told of a keep file that a new refresh token could
// not be written to.
var refreshKeepWarning = hook.New(func(path string, err error) {
	slog.Default().Warn("the refresh token a token endpoint answered could not be written to keep_file; it is used until the exporter stops, and the next login tries to write it again. An exporter started before that sends the old one, which the endpoint may refuse", "keep_file", path, "error", err)
})

// RefreshTurn is a login's turn to send a refresh token, until Release.
type RefreshTurn struct {
	key   string
	grant *refreshGrant
	// Token is the refresh token to send.
	Token string
	// done lets go of what a login with a keep file holds (beginKept).
	done func()
}

// TakeRefreshTurn waits, within ctx, for the logins sending the refresh token
// file, a file's content, to the endpoint, and returns the token to send: the
// file's, or the one the endpoint answered last in its place. endpoint is the
// URL the token is sent to, and host the virtual host it is asked for, "" for
// the URL's own. keep is the login's keep_file, "" for none: the token the
// endpoint answered before a restart, or another exporter that writes the
// file, is read from it, and an exporter that shares the file waits for its own
// turn as another login here does.
func TakeRefreshTurn(ctx context.Context, endpoint, host, file, keep string) (*RefreshTurn, error) {
	key := refreshGrantKey(endpoint, host, file)
	refreshGrants.Lock()
	g := refreshGrants.byKey[key]
	if g == nil {
		trimRefreshGrantsLocked(mostRefreshGrants() - 1)
		g = &refreshGrant{asking: make(chan struct{}, 1)}
		refreshGrants.byKey[key] = g
	}
	g.users++
	g.used = time.Now()
	refreshGrants.Unlock()
	t := &RefreshTurn{key: key, grant: g, Token: file, done: func() {}}
	select {
	case g.asking <- struct{}{}:
	case <-ctx.Done():
		t.leave()
		return nil, fmt.Errorf("waiting for another login that sends the same refresh token: %w", context.Cause(ctx))
	}
	if keep != "" {
		done, err := beginKept(ctx, keep, key)
		if err != nil {
			t.Release()
			return nil, err
		}
		t.done = done
		t.readKept(keep)
	}
	refreshGrants.Lock()
	defer refreshGrants.Unlock()
	if g.current != "" {
		t.Token = g.current
	}
	return t, nil
}

// readKept takes over the token the keep file path holds, when it is one
// this exporter has neither read there nor written: another exporter's, or
// this one's before a restart. Of a file not read before, it is taken over
// only when it was answered after the one this exporter has, which may come of
// another keep file: two that were written one after the other differ when
// the exporter was stopped in between, and the older one's token was used
// already. A token of the endpoint's that the file does not hold, since a
// login without keep_file was answered it or the file could not be written, is
// written instead. A file that is there and cannot be read says nothing, and
// what was known of it stays.
func (t *RefreshTurn) readKept(path string) {
	saved, _, err := keepFiles.look(path, t.key)
	held := saved.Kept[keptRefreshToken].Text
	refreshGrants.Lock()
	g := t.grant
	if g.kept == nil {
		g.kept = map[string]keptRefresh{}
	}
	last := g.kept[path]
	if err == nil {
		if held != "" && held != last.token && (last.known || g.current == "" || saved.Written.After(g.at)) {
			g.current, g.at = held, saved.Written
		}
		last = keptRefresh{token: held, known: true}
	}
	g.kept[path] = last
	behind := g.current != "" && (err != nil || g.current != held)
	refreshGrants.Unlock()
	if behind {
		t.writeKept(path)
	}
}

// writeKept writes the endpoint's token to the keep file path.
func (t *RefreshTurn) writeKept(path string) {
	refreshGrants.Lock()
	token, at := t.grant.current, t.grant.at
	refreshGrants.Unlock()
	if err := keepFiles.write(path, t.key, keptLogin{Kept: map[string]loginValue{keptRefreshToken: {Text: token}}, Written: at}); err != nil {
		refreshKeepWarning.Get()(path, err)
		return
	}
	refreshGrants.Lock()
	defer refreshGrants.Unlock()
	t.grant.kept[path] = keptRefresh{token: token, known: true}
}

// Answered keeps the refresh token the endpoint answered, when it is another
// than the one sent, for the next login. It is written at once to the keep
// files of every login that sends the same file's token.
func (t *RefreshTurn) Answered(token string) {
	if token == "" || token == t.Token {
		return
	}
	refreshGrants.Lock()
	t.grant.current, t.grant.at = token, loginNow.Get()()
	files := slices.Sorted(maps.Keys(t.grant.kept))
	refreshGrants.Unlock()
	for _, path := range files {
		t.writeKept(path)
	}
}

// Refused is the error said of an endpoint that refused the token sent with
// the RFC 6749 error code: a refresh token it takes no more, which no later
// login changes, needs a user.
func (t *RefreshTurn) Refused(code string, said error) error {
	if t == nil || code != "invalid_grant" {
		return said
	}
	return fmt.Errorf("%w; the endpoint takes the refresh token no more: put a new one in refresh_token_file, such as with --login.authorize", said)
}

// Release ends the turn, and lets the next login have its own.
func (t *RefreshTurn) Release() {
	t.done()
	<-t.grant.asking
	t.leave()
}

// leave takes the login off its grant, and drops the grant after the last
// one when the file's token is still the one to send. More grants than are
// kept may have been in use at once, so those that are too many go then.
func (t *RefreshTurn) leave() {
	refreshGrants.Lock()
	defer refreshGrants.Unlock()
	t.grant.users--
	t.grant.used = time.Now()
	if t.grant.users == 0 && t.grant.current == "" && refreshGrants.byKey[t.key] == t.grant {
		delete(refreshGrants.byKey, t.key)
	}
	trimRefreshGrantsLocked(mostRefreshGrants())
}

// refreshGrantKey is what a grant is kept by. Every type of login makes it
// here, so that an http collector's and a mail collector's that send one
// token to one endpoint find the same grant.
func refreshGrantKey(endpoint, host, file string) string {
	if u, err := url.Parse(endpoint); err == nil {
		if strings.EqualFold(host, u.Host) {
			host = ""
		}
		u.Host = strings.ToLower(u.Host)
		endpoint = u.String()
	}
	return endpoint + "\x00" + strings.ToLower(host) + "\x00" + file
}

// trimRefreshGrantsLocked drops grants until at most most are left, the ones
// used longest ago first, but none that a login uses.
func trimRefreshGrantsLocked(most int) {
	used := func(g *refreshGrant) time.Time { return g.used }
	DropOldest(refreshGrants.byKey, most, used, func(_ string, g *refreshGrant) bool { return g.users == 0 })
}

// ResetRefreshTokens forgets every refresh token kept, for the exporter's
// shutdown.
func ResetRefreshTokens() {
	refreshGrants.Lock()
	defer refreshGrants.Unlock()
	clear(refreshGrants.byKey)
	keptLogins.reopen()
}

// TokenSeconds reads a lifetime in seconds: a number above 0, or text of
// one, as some servers write expires_in.
func TokenSeconds(value any) (time.Duration, bool) {
	var seconds float64
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		seconds = f
	case int:
		seconds = float64(v)
	case float64:
		seconds = v
	case *big.Int:
		f, _ := new(big.Float).SetInt(v).Float64()
		seconds = f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		seconds = f
	default:
		return 0, false
	}
	if math.IsNaN(seconds) || seconds <= 0 {
		return 0, false
	}
	// A lifetime too long for a duration is as good as none.
	if seconds > float64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(seconds * float64(time.Second)), true
}
