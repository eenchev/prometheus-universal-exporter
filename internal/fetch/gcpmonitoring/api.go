package gcpmonitoring

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// number is a value as JSON carries it: Cloud Monitoring writes NaN and
// the infinities, which JSON has no number for, as proto3's JSON does,
// "NaN", "Infinity" and "-Infinity", and a PromQL answer as Prometheus
// does, "NaN", "+Inf" and "-Inf"; strconv reads them all. The answer
// writes them as Prometheus does.
type number float64

// MarshalJSON writes a finite value as a number, any other as text.
func (v number) MarshalJSON() ([]byte, error) {
	f := float64(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return json.Marshal(fetch.PromValue(f))
	}
	return json.Marshal(f)
}

// UnmarshalJSON reads a number, or one written as text; null leaves v as
// it is, as it leaves a float64.
func (v *number) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var text string
	if json.Unmarshal(data, &text) == nil {
		f, err := strconv.ParseFloat(text, 64)
		*v = number(f)
		return err
	}
	var f float64
	err := json.Unmarshal(data, &f)
	*v = number(f)
	return err
}

// caller makes the calls of one scrape: each an HTTP request made as http
// makes one, carrying the token and the user project.
type caller struct {
	c         *model.Collector
	overrides fetch.RequestOverrides
	endpoint  string
	tokens    *fetch.GCPTokens
	user      string
	// charged is the project a call is billed to: user, or the project
	// the calls name.
	charged string
	account *account
	calls   atomic.Int64
}

// apiError is an answer of the API that was not 200: its status and what
// Google said.
type apiError struct {
	status int
	said   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Cloud Monitoring answered %d: %s", e.status, e.said)
}

// Is says that a 401 or a 403 refused the credential, so that no stale
// result answers for it.
func (e *apiError) Is(target error) bool {
	return target == fetch.ErrCredentialRefused && (e.status == http.StatusUnauthorized || e.status == http.StatusForbidden)
}

// tokenError is a token that could not be had, which fails the whole
// scrape: no call after it could be made either.
type tokenError struct{ err error }

func (e *tokenError) Error() string { return e.err.Error() }
func (e *tokenError) Unwrap() error { return e.err }

// get makes a GET to path (after the endpoint, its version first, as
// v3/projects/x/timeSeries) with query, and reads its answer into into. A
// token Google refused with 401 is dropped and asked again once.
func (k *caller) get(ctx context.Context, path string, query url.Values, into any) error {
	u, err := url.Parse(k.endpoint + "/" + path)
	if err != nil {
		return err
	}
	u.RawQuery = query.Encode()
	// Calls are made at once, and nothing of an answer is used once it is read
	// into into.
	ctx, hold := fetch.HoldAnswerPart(ctx, 0)
	defer hold.Release()
	for attempt := 0; ; attempt++ {
		token, kept, err := k.tokens.Token(ctx)
		if err != nil {
			return &tokenError{err}
		}
		overrides := k.overrides.AtURL(u)
		overrides.Authorization = "Bearer " + token
		if k.user != "" {
			overrides.TypeHeaders = map[string]string{"X-Goog-User-Project": k.user}
		}
		// The self-metrics and the status page count a call where it is
		// made, so they agree, and a refusal where it is answered.
		k.calls.Add(1)
		k.account.call(k.charged)
		resp, err := fetch.FetchOverHTTP(ctx, k.endpoint, k.c, overrides)
		if err != nil {
			return err
		}
		k.account.answered(k.charged, resp.StatusCode)
		if resp.StatusCode == http.StatusUnauthorized && kept && attempt == 0 {
			k.tokens.Forget(token)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return &apiError{status: resp.StatusCode, said: said(resp.Body)}
		}
		if err := hold.Work(ctx, len(resp.Body)); err != nil {
			return err
		}
		if err := json.Unmarshal(resp.Body, into); err != nil {
			return fmt.Errorf("the answer to %s is not Cloud Monitoring's JSON: %w", path, err)
		}
		return nil
	}
}

// said is what Google said in an answer that was not 200: its error's
// status and message, or, of a PromQL query, the Prometheus API's
// errorType and error, cut and with control characters replaced.
func said(body []byte) string {
	var prom struct {
		Status    string `json:"status"`
		ErrorType string `json:"errorType"`
		Error     string `json:"error"`
	}
	if json.Unmarshal(body, &prom) == nil && prom.Status == "error" && prom.Error != "" {
		return fetch.BrokerSaid(strings.TrimSpace(prom.ErrorType + " " + prom.Error))
	}
	return fetch.GoogleSaid(body)
}

// descriptor is what a scrape keeps of a metric type's descriptor.
type descriptor struct {
	Type        string `json:"type"`
	MetricKind  string `json:"metricKind"`
	ValueType   string `json:"valueType"`
	Unit        string `json:"unit"`
	Description string `json:"description"`
	Metadata    struct {
		SamplePeriod string `json:"samplePeriod"`
		IngestDelay  string `json:"ingestDelay"`
	} `json:"metadata"`
}

// googleDuration is a protobuf Duration as JSON writes it, such as "240s"
// or "0.5s", in a descriptor's metadata; 0 for one it gives none of, or
// none that can be read.
func googleDuration(s string) time.Duration {
	seconds, found := strings.CutSuffix(s, "s")
	f, err := strconv.ParseFloat(seconds, 64)
	if !found || err != nil || f < 0 {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// listing is the types a prefix listed, as kept.
type listing struct {
	types []descriptor
	// projects are the projects a metrics scope monitors, of a listing of
	// those (caller.monitored), which has no types.
	projects []string
	listed   time.Time
	expires  time.Time
	// failed and err are the last refresh that failed, which left the
	// types listed before in force.
	failed time.Time
	err    string
}

// only is the listing with metricType alone of its types.
func (l *listing) only(metricType string) *listing {
	out := *l
	out.types = nil
	for _, d := range l.types {
		if d.Type == metricType {
			out.types = append(out.types, d)
		}
	}
	return &out
}

// listingKey is what a listing is kept by: the key file the token comes
// from, the endpoint, the project listed, the prefix and active_only. Two
// collectors, or two targets, with the same key share one listing.
type listingKey struct {
	credentials, endpoint, name, prefix string
	activeOnly                          bool
	// projects says the listing is of the projects name monitors.
	projects bool
}

// what names what a listing lists.
func (key listingKey) what() string {
	if key.projects {
		return "the projects " + key.name + " monitors"
	}
	return "the types under " + key.prefix
}

// listings are the kept listings, with a lock for each key, so the
// targets of one prefix wait for one listing rather than each make it.
var listings = struct {
	mu    sync.Mutex
	kept  map[listingKey]*listing
	locks map[listingKey]chan struct{}
}{kept: map[listingKey]*listing{}, locks: map[listingKey]chan struct{}{}}

// maxListings bounds the listings kept; a test sets it.
var maxListings = hook.New(10_000)

// listingRetry is how long a listing whose refresh failed stays in force
// before it is tried again, and listingUnused how long one that expired is
// kept for a refresh that may fail.
const (
	listingRetry  = time.Minute
	listingUnused = 24 * time.Hour
)

// listingsNow is the clock of the listings; a test sets it.
var listingsNow = hook.New(time.Now)

// listPrefix is the types under prefix that name lists, from the kept
// listing while it lasts.
func (k *caller) listPrefix(ctx context.Context, name, prefix string, activeOnly bool, ttl time.Duration) (*listing, error) {
	key := listingKey{credentials: gcpRequest(k.c).CredentialsFile, endpoint: k.endpoint, name: name, prefix: prefix, activeOnly: activeOnly}
	return keptListing(ctx, key, ttl, func() (*listing, error) {
		types, err := k.listTypes(ctx, name, prefix, activeOnly)
		return &listing{types: types}, err
	})
}

// keptListing is the listing kept by key while it lasts, or the one list
// makes. A listing is made again when it expires; one that fails on any
// page is dropped whole, and the one before kept in force, with its
// failure, so a partial listing is never kept. The callers of one key
// wait for one listing rather than each make it, each no longer than its
// own deadline. Of callers with different ttls the shortest holds, so one
// that asks for new types sooner is not kept waiting by another's listing.
func keptListing(ctx context.Context, key listingKey, ttl time.Duration, list func() (*listing, error)) (*listing, error) {
	listings.mu.Lock()
	lock := listings.locks[key]
	if lock == nil {
		lock = make(chan struct{}, 1)
		listings.locks[key] = lock
	}
	listings.mu.Unlock()
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for the listing of %s another scrape makes: %w", key.what(), ctx.Err())
	}
	now := listingsNow.Get()()
	listings.mu.Lock()
	kept := listings.kept[key]
	// One whose refresh failed expires when it is to be tried again.
	if kept != nil && kept.err == "" && kept.listed.Add(ttl).Before(kept.expires) {
		sooner := *kept
		sooner.expires = kept.listed.Add(ttl)
		kept = &sooner
		listings.kept[key] = kept
	}
	listings.mu.Unlock()
	if kept != nil && now.Before(kept.expires) {
		return kept, nil
	}
	fresh, err := list()
	listings.mu.Lock()
	defer listings.mu.Unlock()
	if err != nil {
		if kept == nil {
			// Nothing is kept for the key, so its lock goes too: the keys
			// of prefixes a probe's parameters fill, which may never list,
			// do not pile up.
			delete(listings.locks, key)
			return nil, err
		}
		// The listing before stays in force, and is tried again after
		// listingRetry: the targets that share it meanwhile take it as it
		// is, rather than each wait for a listing that fails in turn.
		failed := *kept
		failed.failed, failed.err = now, err.Error()
		failed.expires = now.Add(min(listingRetry, ttl))
		listings.kept[key] = &failed
		return &failed, nil
	}
	fresh.listed, fresh.expires = now, now.Add(ttl)
	listings.kept[key] = fresh
	dropListings(now)
	return fresh, nil
}

// dropListings drops the listings no scrape has asked for since
// listingUnused after they expired, whose prefix no collector or target
// reads any more, and, past maxListings, those that expire first. Under
// listings.mu.
func dropListings(now time.Time) {
	drop := func(key listingKey) {
		delete(listings.kept, key)
		delete(listings.locks, key)
	}
	for key, l := range listings.kept {
		if l.expires.Add(listingUnused).Before(now) {
			drop(key)
		}
	}
	over := len(listings.kept) - maxListings.Get()
	if over <= 0 {
		return
	}
	keys := slices.SortedFunc(maps.Keys(listings.kept), func(a, b listingKey) int {
		return listings.kept[a].expires.Compare(listings.kept[b].expires)
	})
	for _, key := range keys[:over] {
		drop(key)
	}
}

// listingPage is the types a page of a listing holds at most. The API's own
// most, 10,000, can pass the response limit: a project's custom types alone
// can be as many.
const listingPage = 1000

// listTypes lists the types under prefix, every page of them.
func (k *caller) listTypes(ctx context.Context, name, prefix string, activeOnly bool) ([]descriptor, error) {
	var types []descriptor
	token := ""
	for {
		query := url.Values{"filter": {fmt.Sprintf("metric.type = starts_with(%q)", prefix)}, "pageSize": {strconv.Itoa(listingPage)}, "prettyPrint": {"false"}}
		if activeOnly {
			query.Set("activeOnly", "true")
		}
		if token != "" {
			query.Set("pageToken", token)
		}
		var page struct {
			MetricDescriptors []descriptor `json:"metricDescriptors"`
			NextPageToken     string       `json:"nextPageToken"`
		}
		if err := k.get(ctx, "v3/"+name+"/metricDescriptors", query, &page); err != nil {
			return nil, fmt.Errorf("listing the types under %s: %w", prefix, err)
		}
		types = append(types, page.MetricDescriptors...)
		if page.NextPageToken == "" {
			return types, nil
		}
		token = page.NextPageToken
	}
}

// timeSeries is a series of timeSeries.list's answer with view FULL.
type timeSeries struct {
	Metric struct {
		Type   string            `json:"type"`
		Labels map[string]string `json:"labels"`
	} `json:"metric"`
	Resource struct {
		Type   string            `json:"type"`
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
	Metadata struct {
		SystemLabels map[string]any    `json:"systemLabels"`
		UserLabels   map[string]string `json:"userLabels"`
	} `json:"metadata"`
	MetricKind string `json:"metricKind"`
	ValueType  string `json:"valueType"`
	Unit       string `json:"unit"`
	// Newest is the newest of the points.
	Newest newestPoint `json:"points"`
}

// newestPoint is the first of a series' points, the newest, as the API
// gives them newest first; nil of a series without any. The others are
// passed over rather than read: a lookback of minutes holds several of each
// series, and a distribution's are large.
type newestPoint struct{ *point }

func (p *newestPoint) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if start, err := dec.Token(); err != nil || start != json.Delim('[') || !dec.More() {
		return err // null, or no point
	}
	p.point = &point{}
	return dec.Decode(p.point)
}

type point struct {
	Interval struct {
		StartTime string `json:"startTime"`
		EndTime   string `json:"endTime"`
	} `json:"interval"`
	Value struct {
		BoolValue         *bool         `json:"boolValue"`
		Int64Value        *string       `json:"int64Value"`
		DoubleValue       *number       `json:"doubleValue"`
		StringValue       *string       `json:"stringValue"`
		DistributionValue *distribution `json:"distributionValue"`
	} `json:"value"`
}

type distribution struct {
	Count         string `json:"count"`
	Mean          number `json:"mean"`
	BucketOptions struct {
		LinearBuckets *struct {
			NumFiniteBuckets int     `json:"numFiniteBuckets"`
			Width            float64 `json:"width"`
			Offset           float64 `json:"offset"`
		} `json:"linearBuckets"`
		ExponentialBuckets *struct {
			NumFiniteBuckets int     `json:"numFiniteBuckets"`
			GrowthFactor     float64 `json:"growthFactor"`
			Scale            float64 `json:"scale"`
		} `json:"exponentialBuckets"`
		ExplicitBuckets *struct {
			Bounds []float64 `json:"bounds"`
		} `json:"explicitBuckets"`
	} `json:"bucketOptions"`
	BucketCounts []string `json:"bucketCounts"`
}

// readRequest is one type's read: the name the call names, its filter, its
// window and its aggregation.
type readRequest struct {
	name, filter string
	metricType   string
	start, end   time.Time
	aggregation  *Aggregation
	pageSize     int
}

// userLabel is what begins the group_by field of a resource's own label.
const userLabel = "metadata.user_labels."

// plainKey is a label's name the API takes bare.
var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// apiField is a group_by field as the API takes it: a user label of any
// character but a letter, a digit and _, such as the - of k8s-app, has its
// name in quotes.
func apiField(field string) string {
	if name, ok := strings.CutPrefix(field, userLabel); ok && !plainKey.MatchString(name) {
		return userLabel + strconv.Quote(name)
	}
	return field
}

// read reads every page of one type's series, handing each page's to keep
// as its page comes, so a page is let go before the next is asked for. It
// returns how many series came back, and, when Cloud Monitoring says that
// others are missing, what it says of them: those that came are kept.
func (k *caller) read(ctx context.Context, r readRequest, keep func([]timeSeries)) (returned int, incomplete string, err error) {
	token := ""
	var missing []string
	page := pageKey{r.metricType, r.pageSize, fetch.ResponseLimit(k.c)}
	size := k.account.pageSize(page)
	for {
		query := url.Values{
			"filter":             {r.filter},
			"interval.startTime": {r.start.UTC().Format(time.RFC3339)},
			"interval.endTime":   {r.end.UTC().Format(time.RFC3339)},
			"view":               {"FULL"},
			"pageSize":           {strconv.Itoa(size)},
			// Google indents its JSON unless told not to, which about
			// doubles what a page holds.
			"prettyPrint": {"false"},
		}
		if a := r.aggregation; a != nil {
			if a.AlignmentPeriod > 0 {
				query.Set("aggregation.alignmentPeriod", strconv.FormatInt(int64(time.Duration(a.AlignmentPeriod)/time.Second), 10)+"s")
			}
			if a.Aligner != "" {
				query.Set("aggregation.perSeriesAligner", a.Aligner)
			}
			if a.Reducer != "" {
				query.Set("aggregation.crossSeriesReducer", a.Reducer)
			}
			for _, field := range a.GroupBy {
				query.Add("aggregation.groupByFields", apiField(field))
			}
		}
		if token != "" {
			query.Set("pageToken", token)
		}
		var answer struct {
			TimeSeries      []timeSeries `json:"timeSeries"`
			NextPageToken   string       `json:"nextPageToken"`
			ExecutionErrors []struct {
				Message string `json:"message"`
			} `json:"executionErrors"`
			// Unreachable are the regions that did not answer.
			Unreachable []string `json:"unreachable"`
		}
		if err := k.get(ctx, "v3/"+r.name+"/timeSeries", query, &answer); err != nil {
			// A page over the response limit is asked for again half as
			// long, and the type's pages from then on.
			if errors.Is(err, model.ErrLimitExceeded) && size > 1 {
				size /= 2
				k.account.cutPage(page, size)
				continue
			}
			return returned, "", err
		}
		returned += len(answer.TimeSeries)
		k.account.returned(k.charged, int64(len(answer.TimeSeries)))
		keep(answer.TimeSeries)
		for _, e := range answer.ExecutionErrors {
			missing = append(missing, e.Message)
		}
		for _, region := range answer.Unreachable {
			missing = append(missing, "unreachable: "+region)
		}
		if answer.NextPageToken == "" {
			if len(missing) == 0 {
				return returned, "", nil
			}
			slices.Sort(missing) // each page may say the same
			return returned, "the read is incomplete, as Cloud Monitoring says: " + fetch.BrokerSaid(strings.Join(slices.Compact(missing), "; ")), nil
		}
		token = answer.NextPageToken
	}
}

// tooManyRequests says the API answered a call 429, which fails the whole
// scrape rather than one type's read: the calls after it would be too.
func tooManyRequests(err error) bool {
	var refused *apiError
	return errors.As(err, &refused) && refused.status == http.StatusTooManyRequests
}

// withoutToken says no token could be had, which fails the whole scrape.
func withoutToken(err error) bool {
	var none *tokenError
	return errors.As(err, &none)
}

// unauthenticated says Google refused the token, which fails the whole
// scrape.
func unauthenticated(err error) bool {
	var refused *apiError
	return errors.As(err, &refused) && refused.status == http.StatusUnauthorized
}
