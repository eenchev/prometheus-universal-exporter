package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// What every request type that retries shares: the retry a request makes
// (RetryOf), the wait before each retry (RetryWait), the time each attempt
// has (AttemptContext), the retry that is not made because it could not end
// in time (NoRoom) or the collector's retry budget is spent (retryBudget),
// the count of the retries made (WithRetryCounts), and the retry of the
// connections of the types that retry nothing else (ConnectRetried).

// RetryOf is the retry of a request of c: its request.retry, each key a
// static target's retry sets replacing the collector's.
func RetryOf(c *model.Collector, overrides RequestOverrides) model.RetryConfig {
	return overrides.Retry.Over(c.Request.Retry)
}

// CheckRetry checks a retry block, a collector's or a static target's with
// the keys it leaves out at zero.
func CheckRetry(r model.RetryConfig) error {
	if r.Attempts < 0 || r.Attempts > MaxRetryAttempts {
		return fmt.Errorf("request.retry.attempts must be from 0 to %d", MaxRetryAttempts)
	}
	for _, d := range []struct {
		key   string
		value model.Duration
	}{{"backoff", r.Backoff}, {"max_backoff", r.MaxBackoff}, {"attempt_timeout", r.AttemptTimeout}} {
		if d.value < 0 {
			return fmt.Errorf("request.retry.%s must not be negative", d.key)
		}
	}
	if r.Budget != nil {
		for _, limit := range []struct {
			key   string
			value *float64
		}{{"ratio", r.Budget.Ratio}, {"min_per_second", r.Budget.MinPerSecond}} {
			if limit.value != nil && !(*limit.value >= 0 && *limit.value <= maxRetryBudget) {
				return fmt.Errorf("request.retry.budget.%s must be from 0 to %d", limit.key, maxRetryBudget)
			}
		}
	}
	return nil
}

// maxRetryBudget bounds the budget's ratio and least retries a second. A
// request retries at most MaxRetryAttempts times, so a ratio of it refuses
// none of the retries made within retryBudgetWindow of their request.
const maxRetryBudget = MaxRetryAttempts

// RetryWait is the wait before retry n of r, the first being 0: a random
// time from half to all of retry.backoff doubled n times, at most
// retry.max_backoff when that is set. The retries of many probes that failed
// together are so spread out, rather than all sent again at once to a target
// that is coming back, and each still waits at least half as long as asked.
func RetryWait(r model.RetryConfig, n int) time.Duration {
	ceiling := retryCeiling(r, n)
	if ceiling <= 0 {
		return 0
	}
	return ceiling - rand.N(ceiling/2+1) //nolint:gosec // G404: a wait's spread, no secret
}

// LeastRetryWaits is the least the waits before all of r's retries come to,
// each the half of its ceiling RetryWait never waits less than; at most the
// longest Duration, which a sum of huge waits would otherwise wrap past.
func LeastRetryWaits(r model.RetryConfig) time.Duration {
	var least time.Duration
	for n := range max(r.Attempts, 0) {
		ceiling := retryCeiling(r, n)
		wait := ceiling - ceiling/2
		if least > math.MaxInt64-wait {
			return math.MaxInt64
		}
		least += wait
	}
	return least
}

// retryCeiling is the most RetryWait waits before retry n of r: backoff
// doubled n times, at most max_backoff when that is set.
func retryCeiling(r model.RetryConfig, n int) time.Duration {
	ceiling := max(time.Duration(r.Backoff), 0)
	for i := 0; i < n && ceiling < math.MaxInt64/2; i++ {
		ceiling *= 2
	}
	if most := time.Duration(r.MaxBackoff); most > 0 {
		ceiling = min(ceiling, most)
	}
	return ceiling
}

// AttemptContext is ctx held to r's attempt_timeout, ctx itself when it sets
// none.
func AttemptContext(ctx context.Context, r model.RetryConfig) (context.Context, context.CancelFunc) {
	if r.AttemptTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Duration(r.AttemptTimeout))
}

// attemptTimedOut is err, of an attempt whose context was attempt, saying
// that the attempt ran out of retry.attempt_timeout when that, and not the
// probe's time, ended it.
func attemptTimedOut(attempt, probe context.Context, r model.RetryConfig, err error) error {
	if attempt.Err() != nil && probe.Err() == nil {
		return fmt.Errorf("%w (the attempt ran out of its retry.attempt_timeout of %s)", err, time.Duration(r.AttemptTimeout))
	}
	return err
}

// tripRetries is what a trip's retries share, which FetchCollector puts in
// its context: the trip's deadline, which a wait never passes even in a
// connection made on for later scrapes (sshclient), the trip's retry and the
// collector's retry budget, and, for a type that retries only its
// connections, the retries its connections made, which they all share.
type tripRetries struct {
	until  time.Time
	budget *retryBudget
	// connecting says the type retries only its connections, under retry;
	// made counts their retries.
	connecting bool
	retry      model.RetryConfig
	made       atomic.Int32
}

type tripRetriesKey struct{}

// withTripRetries is ctx carrying the tripRetries of a trip of c, for a
// type with request.retry.
func withTripRetries(ctx context.Context, rt *RequestType, c *model.Collector, overrides RequestOverrides) context.Context {
	if !rt.Takes("retry") {
		return ctx
	}
	st := &tripRetries{budget: budgetOf(c), connecting: rt.RetriesConnecting, retry: RetryOf(c, overrides)}
	if debugRun(ctx) {
		// A debug run leaves nothing behind: it is held to the budget as
		// it stands, and spends a copy.
		st.budget = st.budget.copied()
	}
	st.until, _ = ctx.Deadline()
	return context.WithValue(ctx, tripRetriesKey{}, st)
}

// CountRequest counts a request of ctx's trip in its collector's retry
// budget: what may be retried, each http, graphite, jmx or gcpmonitoring
// request, page and chain step, each grpc call, each connection of a type
// that retries its connections and each dns question.
func CountRequest(ctx context.Context) {
	if st := tripRetriesOf(ctx); st != nil {
		st.budget.deposit(time.Now())
	}
}

// TripRetry is the retry of ctx's trip: its collector's request.retry, with
// a static target's keys over it (RetryOf); none outside a trip.
func TripRetry(ctx context.Context) model.RetryConfig {
	if st := tripRetriesOf(ctx); st != nil {
		return st.retry
	}
	return model.RetryConfig{}
}

// tripRetriesOf is ctx's tripRetries, nil for a trip without.
func tripRetriesOf(ctx context.Context) *tripRetries {
	st, _ := ctx.Value(tripRetriesKey{}).(*tripRetries)
	return st
}

// NoRoom says why a retry is not made: a wait of wait, then an attempt as
// long as the last one, took, would not end before ctx's deadline, or the
// trip's. That retry would fail as the probe's time ran out, and the failure
// it ends with would say less than the last attempt's. "" when there is
// room.
func NoRoom(ctx context.Context, wait, took time.Duration) string {
	deadline, ok := ctx.Deadline()
	if st := tripRetriesOf(ctx); st != nil && !st.until.IsZero() && (!ok || st.until.Before(deadline)) {
		deadline, ok = st.until, true
	}
	if !ok {
		return ""
	}
	left := time.Until(deadline)
	if wait+took < left {
		return ""
	}
	return fmt.Sprintf("a wait of %s and an attempt as long as the last, %s, would not end within the %s left of the probe's time",
		wait.Round(time.Millisecond), took.Round(time.Millisecond), max(left, 0).Round(time.Millisecond))
}

// RetryReason is why a retry was made, the reason label of
// http_exporter_retries_total.
type RetryReason int

// The reasons a retry is made: an answer, or a gRPC status or a DNS
// server's SERVFAIL, the collector retries; an attempt that ran out of
// time, its attempt_timeout or the connection's; a connection that could not
// be made or broke; an HTTP/2 connection closed for a protocol error; and a
// name the resolver could not look up for now.
const (
	RetryStatus RetryReason = iota
	RetryTimeout
	RetryConnection
	RetryProtocol
	RetryDNS
)

// RetryReasons are the reason labels, by RetryReason.
var RetryReasons = [...]string{"status", "timeout", "connection", "protocol", "dns"}

// FailureReason is the reason of a retry after err, an attempt's failure
// with no answer: a lookup, a timeout, or a connection.
func FailureReason(err error) RetryReason {
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return RetryDNS
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout() {
		return RetryTimeout
	}
	return RetryConnection
}

// unresolvedName says err is that of a name that does not exist (NXDOMAIN),
// which asking again does not change, unlike a lookup the resolver could
// not answer for now.
func unresolvedName(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// unresolvedNote is what the error of a failure that would have been
// retried but for its name not resolving adds.
const unresolvedNote = "not retried: the name does not resolve"

// RetryCounts counts a trip's retries by reason, and those the collector's
// retry budget refused.
type RetryCounts struct {
	Made    [len(RetryReasons)]atomic.Uint64
	Refused atomic.Uint64
}

// Any says something was counted.
func (c *RetryCounts) Any() bool {
	for i := range c.Made {
		if c.Made[i].Load() > 0 {
			return true
		}
	}
	return c.Refused.Load() > 0
}

type retryCountsKey struct{}

// WithRetryCounts is ctx whose retries are counted in counts.
func WithRetryCounts(ctx context.Context, counts *RetryCounts) context.Context {
	return context.WithValue(ctx, retryCountsKey{}, counts)
}

// retryCountsOf is ctx's RetryCounts, nil without.
func retryCountsOf(ctx context.Context) *RetryCounts {
	counts, _ := ctx.Value(retryCountsKey{}).(*RetryCounts)
	return counts
}

// RetryingWait waits for the retry after an attempt that took took,
// counting it for reason once the wait is over. It returns why the retry is
// not made: the probe's time would not hold it (NoRoom) or the collector's
// retry budget is spent, each a NotRetriedError, or the wait was cut short.
// wait is the wait, why where it comes from, for the debug report.
func RetryingWait(ctx context.Context, wait time.Duration, why string, took time.Duration, reason RetryReason) error {
	if reason := NoRoom(ctx, wait, took); reason != "" {
		traceWait(ctx, "not retried: "+reason)
		return NotRetriedError{reason}
	}
	if st := tripRetriesOf(ctx); st != nil {
		if refused := st.budget.take(time.Now(), st.retry.Budget); refused != "" {
			if counts := retryCountsOf(ctx); counts != nil {
				counts.Refused.Add(1)
			}
			traceWait(ctx, "not retried: "+refused)
			return NotRetriedError{refused}
		}
	}
	if err := WaitRetry(ctx, wait); err != nil {
		traceWait(ctx, fmt.Sprintf("then the wait of %s, %s, was cut short: %v", wait.Round(time.Millisecond), why, err))
		return fmt.Errorf("the wait before retrying was cut short: %w", err)
	}
	traceWait(ctx, fmt.Sprintf("then waited %s, %s", wait.Round(time.Millisecond), why))
	if counts := retryCountsOf(ctx); counts != nil {
		counts.Made[reason].Add(1)
	}
	return nil
}

// NotRetriedError says why a retry was not made: NoRoom's reason, or the
// retry budget's.
type NotRetriedError struct{ Reason string }

func (e NotRetriedError) Error() string { return "not retried: " + e.Reason }

// retryBudgetWindow is how far back a retry budget counts requests and
// retries.
const retryBudgetWindow = 10

// retryBudget bounds a collector's retries, those of its probes and static
// target scrapes together, by its requests (CountRequest): over the last
// retryBudgetWindow seconds, at most request.retry.budget.ratio of its
// requests, and min_per_second more for each second whatever its requests.
// When most of a collector's targets fail, their retries so stop
// multiplying what they are sent, while a single target that failed is
// still retried. It counts by the second, in a ring of the window's seconds.
type retryBudget struct {
	mu       sync.Mutex
	last     int64
	requests [retryBudgetWindow]int
	retries  [retryBudgetWindow]int
}

// budgetOf is c's retry budget, the one checking its request gave it
// (ValidateRequest), and nil, no budget, for one never checked. Copies of
// the collector share it.
func budgetOf(c *model.Collector) *retryBudget {
	b, _ := c.RetryBudget.(*retryBudget)
	return b
}

// roll empties the seconds since the last one counted, up to now's; a clock
// that went back counts into the last.
func (b *retryBudget) roll(now time.Time) int {
	second := now.Unix()
	if second <= b.last {
		return int(b.last % retryBudgetWindow)
	}
	for s := max(b.last+1, second-retryBudgetWindow+1); s <= second; s++ {
		b.requests[s%retryBudgetWindow], b.retries[s%retryBudgetWindow] = 0, 0
	}
	b.last = second
	return int(second % retryBudgetWindow)
}

// copied is a copy of the budget as it stands; nil's is nil.
func (b *retryBudget) copied() *retryBudget {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return &retryBudget{last: b.last, requests: b.requests, retries: b.retries}
}

// deposit counts a request; a nil budget counts none.
func (b *retryBudget) deposit(now time.Time) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests[b.roll(now)]++
}

// take counts a retry when the budget limits allow one, and says why not
// otherwise; a nil budget allows every one.
func (b *retryBudget) take(now time.Time, limits *model.RetryBudget) string {
	if b == nil {
		return ""
	}
	ratio, minPerSecond := limits.Limits()
	b.mu.Lock()
	defer b.mu.Unlock()
	slot := b.roll(now)
	requests, retries := 0, 0
	for i := range retryBudgetWindow {
		requests, retries = requests+b.requests[i], retries+b.retries[i]
	}
	allowed := ratio*float64(requests) + minPerSecond*retryBudgetWindow
	if float64(retries+1) > allowed {
		return fmt.Sprintf("the collector's retry budget is spent: %d retries in the last %ds, of %d requests, the most retry.budget allows (ratio %g, min_per_second %g)", retries, retryBudgetWindow, requests, ratio, minPerSecond)
	}
	b.retries[slot]++
	return ""
}

// connectingKey marks the context of an attempt of ConnectRetried, whose
// connection RetriedDial dials once: the attempt as a whole is retried.
type connectingKey struct{}

// ConnectRetried makes a connection with connect, retrying it as a whole
// under the trip's retry, for a type that retries only its connections
// (RequestType.RetriesConnecting). connect dials, through PolicyDialer, and
// may make the connection's handshake, TLS or its protocol's own, and read
// its greeting: what is done before the client has sent the server anything
// that could change something. It is given the attempt's context, held to
// retry.attempt_timeout, and binds what outlives the attempt, such as the
// connection's deadline, to the trip's, ctx. An attempt is retried when it
// could not connect, or the server closed or reset the connection, or it
// ran out of time (RetriableConnect). The retries of every connection of a
// trip together are at most retry.attempts.
func ConnectRetried[T any](ctx context.Context, connect func(attempt context.Context) (T, error)) (T, error) {
	st := tripRetriesOf(ctx)
	if st == nil || !st.connecting || st.retry.Attempts <= 0 || ctx.Value(connectingKey{}) != nil {
		return connect(ctx)
	}
	marked := context.WithValue(ctx, connectingKey{}, true)
	CountRequest(ctx)
	for {
		attempt, cancel := AttemptContext(marked, st.retry)
		began := time.Now()
		v, err := connect(attempt)
		if err != nil {
			err = attemptTimedOut(attempt, ctx, st.retry, err)
		}
		cancel()
		if err == nil {
			return v, nil
		}
		if again, err := st.again(ctx, err, began); !again {
			return v, err
		}
		// The connection's phases are those of the attempt that makes it.
		timing, _ := ctx.Value(connTimingKey{}).(*ConnTiming)
		timing.restart()
	}
}

// again says whether a connection that failed with err, after its attempt
// began at began, is made again, having waited for it; err is the
// connection's error otherwise, saying why it was not retried when that is
// not plain.
func (st *tripRetries) again(ctx context.Context, err error, began time.Time) (bool, error) {
	if ctx.Err() != nil || !RetriableConnect(err) {
		if unresolvedName(err) {
			err = fmt.Errorf("%w (%s)", err, unresolvedNote)
		}
		return false, err
	}
	n := int(st.made.Add(1)) - 1
	if n >= st.retry.Attempts {
		return false, err
	}
	if waitErr := RetryingWait(ctx, RetryWait(st.retry, n), "retry.backoff", time.Since(began), FailureReason(err)); waitErr != nil {
		return false, fmt.Errorf("%w (%w)", err, waitErr)
	}
	return true, nil
}

// RetriableConnect says a connection that failed with err may be made again:
// it could not be made, its name not resolving and the target lists
// refusing it aside; the server closed or reset it; or it ran out of time. A
// handshake the server refused, a certificate that does not verify and an
// account it does not take are refused again on every attempt.
func RetriableConnect(err error) bool {
	if errors.Is(err, ErrTargetRefused) || unresolvedName(err) {
		return false
	}
	var opErr *net.OpError
	var dnsErr *net.DNSError
	var netErr net.Error
	return errors.As(err, &opErr) && opErr.Op == "dial" || errors.As(err, &dnsErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) && netErr.Timeout()
}

// RetriedDial is dial retrying, under the trip's retry, a TCP or Unix socket
// connection that could not be made, for a type that retries only its
// connections, as ConnectRetried does with a connect that only dials. UDP
// makes no connection, and is dialed once.
func RetriedDial(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if !strings.HasPrefix(network, "tcp") && network != "unix" {
			return dial(ctx, network, address)
		}
		return ConnectRetried(ctx, func(attempt context.Context) (net.Conn, error) {
			return dial(attempt, network, address)
		})
	}
}
