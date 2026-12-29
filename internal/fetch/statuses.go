package fetch

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// MaxRetryAttempts is the most retries one request may make, whatever the
// collector or a static target asks for.
const MaxRetryAttempts = 10

// IdempotentMethod reports whether sending a request with method twice has the
// effect of sending it once, so a failed one may be retried without asking:
// GET, HEAD, OPTIONS, TRACE, PUT and DELETE (RFC 9110). An empty method is
// GET.
func IdempotentMethod(method string) bool {
	switch strings.ToUpper(method) {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, http.MethodPut, http.MethodDelete:
		return true
	}
	return false
}

// DefaultRetryStatuses are the statuses an http or graphite request retries
// when retry.statuses is left out: those that say the target could not
// answer now, and may on the next attempt — 408 Request Timeout, 425 Too
// Early, 429 Too Many Requests and every 5xx.
var DefaultRetryStatuses = []string{"408", "425", "429", "5xx"}

// RetryStatuses are the statuses a request of c retries: a static target's
// retry.statuses, else the collector's, else DefaultRetryStatuses. An empty
// list is no status at all, not the default.
func RetryStatuses(c *model.Collector, overrides RequestOverrides) []string {
	retried := RetryOf(c, overrides).Statuses
	if retried == nil {
		retried = DefaultRetryStatuses
	}
	return retried
}

// RetriesOf says, for the debug report, how a request of c with overrides
// is retried: at most how often, how far apart and on what. It is "" when no
// retry is made, that is when attempts is 0, or an http request's method is
// not idempotent and retry.non_idempotent is unset, and for a type without
// request.retry.
func RetriesOf(c *model.Collector, overrides RequestOverrides) string {
	rt := RequestTypeOf(c)
	if rt == nil || !rt.Takes("retry") {
		return ""
	}
	r := RetryOf(c, overrides)
	// Only a type that takes request.method, http, sends a method that may
	// not be idempotent: graphite's method is its own, a GET or a form that
	// only reads, and is retried as a GET (fetch).
	if r.Attempts <= 0 || rt.Takes("method") && !r.NonIdempotent && !IdempotentMethod(requestMethod(c, overrides)) {
		return ""
	}
	retries := fmt.Sprintf("up to %d, %s", r.Attempts, retryWaits(r))
	if r.AttemptTimeout > 0 {
		retries += fmt.Sprintf(", each attempt within %s (retry.attempt_timeout)", time.Duration(r.AttemptTimeout))
	}
	switch {
	case rt.retriesOnly() != "":
		return retries + ", on " + rt.retriesOnly()
	case rt.StatusCodes:
		codes := r.Codes
		if codes == nil {
			codes = []string{"UNAVAILABLE"}
		}
		retries += ", on a status of " + strings.Join(codes, ", ")
		if r.AttemptTimeout > 0 {
			retries += " and on an attempt that ran out of its attempt_timeout"
		}
		return retries
	}
	statuses := RetryStatuses(c, overrides)
	if len(statuses) == 0 {
		return retries + ", on a failed connection alone: retry.statuses is empty"
	}
	retries += ", on a failed connection and on an answer of " + strings.Join(statuses, ", ") + " that is not accepted"
	if r.RetryAfter {
		retries += ", such an answer's Retry-After replacing the backoff (retry.retry_after)"
	}
	return retries
}

// retryWaits says how long the waits between r's retries are.
func retryWaits(r model.RetryConfig) string {
	if r.Backoff <= 0 {
		return "with no wait between them"
	}
	waits := fmt.Sprintf("the first after half to all of %s, each next one up to twice as long", time.Duration(r.Backoff))
	if r.MaxBackoff > 0 {
		waits += fmt.Sprintf(", at most %s", time.Duration(r.MaxBackoff))
	}
	return waits
}

// retriedStatus says whether an answer with status is retried, when it is
// not accepted and an attempt is left.
func retriedStatus(c *model.Collector, overrides RequestOverrides, status int) bool {
	return statusListed(RetryStatuses(c, overrides), status)
}

// WaitRetry waits backoff before a request is sent again, or until ctx
// ends, whose error it returns.
func WaitRetry(ctx context.Context, backoff time.Duration) error {
	if backoff <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(backoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// validateAcceptStatus checks request.accept_status at load.
func validateAcceptStatus(c *model.Collector) error {
	if err := normalizeAcceptedStatuses(c.Request.AcceptStatus); err != nil {
		return fmt.Errorf("request.accept_status %w", err)
	}
	return nil
}

// normalizeAcceptStatus rewrites each entry in place as AcceptedStatus
// compares it (canonicalStatus). It refuses an entry that is neither a
// status from 100 to 599 written with its three digits nor a class such as
// 2xx. This is exactly what the schemas' pattern takes,
// ^[1-5][xX][xX]$|^[1-5][0-9][0-9]$. A status written as a number in YAML
// arrives as its three digits (wholeNumberText in internal/config), however
// YAML wrote the number. Text with a sign, leading zeros or blanks ("+503",
// "0503" or " 503 ") is refused, as the schemas refuse it. So a file the
// exporter takes is also one an editor's schema check takes.
func normalizeAcceptStatus(entries []string) error {
	for i, raw := range entries {
		entry := canonicalStatus(raw)
		entries[i] = entry
		if len(entry) == 3 && entry[0] >= '1' && entry[0] <= '5' && (entry[1:] == "xx" || isDigit(entry[1]) && isDigit(entry[2])) {
			continue
		}
		return fmt.Errorf("entry %q is not an HTTP status from 100 to 599 written with its three digits, such as 503, or a class such as 2xx", raw)
	}
	return nil
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// AcceptAnyStatus is the request.accept_status entry that accepts every
// status from 100 to 599. It is for a collector that reports whatever the
// target answered, such as an uptime check, without listing the five
// classes. Since it covers everything, it is written alone. retry.statuses,
// which lists what is not accepted, does not take it.
const AcceptAnyStatus = "any"

// normalizeAcceptedStatuses is normalizeAcceptStatus for
// request.accept_status, which also takes AcceptAnyStatus, in lower case as
// the schemas take it, as its only entry. Another entry beside it would say
// nothing, or would wrongly read as narrowing it.
func normalizeAcceptedStatuses(entries []string) error {
	if i := slices.Index(entries, AcceptAnyStatus); i >= 0 {
		if len(entries) > 1 {
			return fmt.Errorf("entry %q accepts every status from 100 to 599 and is written alone, without %q; take the other entries out", AcceptAnyStatus, entries[(i+1)%len(entries)])
		}
		return nil
	}
	return normalizeAcceptStatus(entries)
}

// canonicalStatus is an entry of request.accept_status in the form
// AcceptedStatus compares with a status. A class is written in lower case,
// 5xx for 5XX, since the schemas take either case. Any other entry is also
// written in lower case, for the load to take or refuse. The exception is
// AcceptAnyStatus in another case, such as "ANY". The schemas take any only
// in lower case, and a static target's entries are written so before they
// are checked, so it is kept as written for the load to refuse.
func canonicalStatus(raw string) string {
	if strings.EqualFold(raw, AcceptAnyStatus) {
		return raw
	}
	return strings.ToLower(raw)
}

// AcceptedStatus says whether a response with status is decoded: one of
// request.accept_status, a static target's replacing the collector's, or any
// 2xx when there is none.
func AcceptedStatus(c *model.Collector, overrides RequestOverrides, status int) bool {
	accepted := c.Request.AcceptStatus
	if overrides.AcceptStatus != nil {
		accepted = overrides.AcceptStatus
	}
	return acceptsStatus(accepted, status)
}

// acceptsStatus says whether accepted, a normalized request.accept_status,
// accepts status: every 2xx when it is empty, every status from 100 to 599
// when it is AcceptAnyStatus, and its entries otherwise. A status past 599,
// which no HTTP status class holds, is never accepted.
func acceptsStatus(accepted []string, status int) bool {
	switch {
	case len(accepted) == 0:
		return status >= 200 && status < 300
	case len(accepted) == 1 && accepted[0] == AcceptAnyStatus:
		return status >= 100 && status <= 599
	}
	return statusListed(accepted, status)
}

// statusListed says whether status is one of entries, each a status or a
// class such as 5xx as canonicalStatus writes it.
func statusListed(entries []string, status int) bool {
	code := strconv.Itoa(status)
	for _, entry := range entries {
		if entry == code || (len(code) == 3 && entry[0] == code[0] && entry[1:] == "xx") {
			return true
		}
	}
	return false
}

// validateRetryStatuses checks request.retry.statuses at load, as
// request.accept_status is checked, after accept_status is normalized.
func validateRetryStatuses(c *model.Collector) error {
	if err := normalizeAcceptStatus(c.Request.Retry.Statuses); err != nil {
		return fmt.Errorf("request.retry.statuses %w", err)
	}
	if err := checkRetryStatuses(c.Request.Retry.Statuses, c.Request.AcceptStatus); err != nil {
		return err
	}
	return nil
}

// checkRetryStatuses refuses a normalized retry.statuses entry whose every
// status is accepted by accepted, also normalized. An accepted status is the
// answer and is never retried, so the entry could never take effect. A class
// with only some of its statuses accepted is kept, since the others are
// retried.
func checkRetryStatuses(retried, accepted []string) error {
	accepts := func(status int) bool { return acceptsStatus(accepted, status) }
	for _, entry := range retried {
		var least, most int
		if code, err := strconv.Atoi(entry); err == nil {
			least, most = code, code
		} else {
			least = int(entry[0]-'0') * 100
			most = least + 99
		}
		whole := true
		for status := least; status <= most && whole; status++ {
			whole = accepts(status)
		}
		if !whole {
			continue
		}
		if len(accepted) == 0 {
			return fmt.Errorf("request.retry.statuses entry %q is never retried: it is a 2xx, which a collector without request.accept_status accepts, and an accepted status is the answer, not a failure to retry; take it out of retry.statuses, or set accept_status without it", entry)
		}
		return fmt.Errorf("request.retry.statuses entry %q is never retried: request.accept_status accepts it, and an accepted status is the answer, not a failure to retry; take it out of one of the two lists", entry)
	}
	return nil
}
