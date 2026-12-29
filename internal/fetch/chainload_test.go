//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// The tests of chains and fan-outs under load: many items at the most
// requests at once, of which some fail, are refused or are cancelled. What
// one request of a chain does is tested in chain_test.go and
// chainaudit_test.go.

// everyRetry is a retry budget that holds back no retry.
func everyRetry() *model.RetryBudget {
	ratio, least := 1.0, 10.0
	return &model.RetryBudget{Ratio: &ratio, MinPerSecond: &least}
}

// idsList is the answer {"ids": [0, 1, …]} of n numbers.
func idsList(n int) string {
	ids := make([]int, n)
	for i := range ids {
		ids[i] = i
	}
	list, _ := json.Marshal(map[string]any{"ids": ids})
	return string(list)
}

// loadServer answers /list with n ids, and every other request with answer.
// asked counts those.
func loadServer(t *testing.T, n int, answer http.HandlerFunc) (server *httptest.Server, asked *atomic.Int64) {
	t.Helper()
	asked = new(atomic.Int64)
	list := idsList(n)
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list" {
			_, _ = io.WriteString(w, list)
			return
		}
		asked.Add(1)
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	return server, asked
}

// loadCollector fans out over the ids of a loadServer, as many at once as
// a fan-out may, then makes the steps after.
func loadCollector(t *testing.T, step model.ChainStep, after []model.ChainStep, edit func(*model.Collector)) *model.Collector {
	t.Helper()
	step.Name, step.ForEach, step.Path = "each", "ids", "/i/{{each}}"
	step.MaxItems, step.Concurrency = model.MaxChainMaxItems, model.MaxChainConcurrency
	return chainCollector(t, "/list", map[string]model.ChainExtract{"ids": jsonValue(".ids")}, append([]model.ChainStep{step}, after...), func(c *model.Collector) {
		c.Answer = model.ChainAnswerAll
		if edit != nil {
			edit(c)
		}
	})
}

// failedChain is the report of a chain that failed with err.
func failedChain(t *testing.T, err error) *ChainReport {
	t.Helper()
	chainErr, ok := errors.AsType[*ChainError](err)
	if !ok {
		t.Fatalf("the trip ended with %v, not a chain's error", err)
	}
	return chainErr.Report
}

// heapHeld is what the heap holds, in bytes.
func heapHeld() uint64 {
	var stats runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// A fan-out holds what it read of its answers and no more: neither an answer
// of which a value is a small part, nor the white space around one kept for
// answer: all. Each of the 100 answers here is 1 MiB, of which it needs a few
// bytes.
func TestALargeFanOutHoldsOnlyWhatItReads(t *testing.T) {
	const items = 100
	pad := strings.Repeat("x", 1<<20-100)
	for name, test := range map[string]struct {
		body    string
		answer  string
		extract model.ChainExtract
	}{
		"a form's field":               {"v=1&pad=" + pad, model.ChainAnswerLast, model.ChainExtract{Form: "v"}},
		"a text's first match":         {"v=1&pad=" + pad, model.ChainAnswerLast, model.ChainExtract{Regex: `v=(\d)`}},
		"a part of a JSON text":        {`{"v": "1` + pad + `"}`, model.ChainAnswerLast, jsonValue(".v[0:1]")},
		"parts of a JSON text":         {`{"v": "1` + pad + `"}`, model.ChainAnswerLast, jsonValue("[.v[0:1], {a: .v[0:2]}]")},
		"white space around an answer": {"1" + strings.Repeat(" ", 1<<20-100), model.ChainAnswerAll, model.ChainExtract{}},
	} {
		t.Run(name, func(t *testing.T) {
			before := heapHeld()
			var held atomic.Uint64
			server, _ := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/end" {
					// The fan-out is done, and the trip holds what it read.
					held.Store(heapHeld())
					_, _ = io.WriteString(w, `{}`)
					return
				}
				_, _ = io.WriteString(w, test.body)
			})
			step, end := model.ChainStep{}, model.ChainStep{Name: "end", Path: "/end"}
			if test.answer == model.ChainAnswerLast {
				step.Extract = map[string]model.ChainExtract{"v": test.extract}
				end.Body = "{{chain.v}}"
			}
			c := loadCollector(t, step, []model.ChainStep{end}, func(c *model.Collector) { c.Answer = test.answer })
			if _, err := fetchChained(c, server.URL, RequestOverrides{}); err != nil {
				t.Fatal(err)
			}
			if grown := int64(held.Load()) - int64(before); grown > items<<20/4 {
				t.Fatalf("the fan-out held %d bytes of %d answers of 1 MiB, of which it read a few bytes each", grown, items)
			}
		})
	}
}

// What a trip holds of its answers is bounded whatever on_item_error says:
// the values read, under answer: last too, by the response limit together,
// and the headers of a fan-out's items. The trip fails without asking for
// the rest.
func TestWhatALargeFanOutHoldsIsBounded(t *testing.T) {
	const items = 400
	for name, test := range map[string]struct {
		body, header string
		want         string
	}{
		"values":  {`{"v": "` + strings.Repeat("x", 100<<10) + `"}`, "", "the values the chain reads, with this answer's, exceed the response limit 1048576 together"},
		"headers": {`{"v": "1"}`, strings.Repeat("h", 500<<10), "the headers of the step's answers, with this one's, exceed 16777216 bytes together"},
	} {
		t.Run(name, func(t *testing.T) {
			server, asked := loadServer(t, items, func(w http.ResponseWriter, _ *http.Request) {
				if test.header != "" {
					w.Header().Set("X-Large", test.header)
				}
				_, _ = io.WriteString(w, test.body)
			})
			c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip, Extract: map[string]model.ChainExtract{"v": jsonValue(".v")}}, []model.ChainStep{{Name: "end", Path: "/end", Body: "{{chain.v}}"}}, func(c *model.Collector) { c.Answer = model.ChainAnswerLast })
			_, err := fetchChained(c, server.URL, RequestOverrides{})
			if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("the trip ended with %v", err)
			}
			if n := asked.Load(); n > items/2 {
				t.Fatalf("%d of %d entries were asked for", n, items)
			}
		})
	}
}

// The values of steps that are no fan-out are held to the response limit
// together too: 16 values of an answer may each be the whole of it.
func TestAStepsValuesAreHeldToTheResponseLimitTogether(t *testing.T) {
	server := newChainServer(t, map[string]string{"/list": `{"v": "` + strings.Repeat("x", 600) + `"}`, "/a": `{}`})
	c := chainCollector(t, "/list", map[string]model.ChainExtract{"a": jsonValue(".v"), "b": jsonValue(".v")}, []model.ChainStep{{Name: "a", Path: "/a", Body: "{{chain.a}}{{chain.b}}"}}, func(c *model.Collector) { c.Limits.MaxResponseBytes = 1000 })
	_, err := fetchChained(c, server.URL, RequestOverrides{})
	if !errors.Is(err, model.ErrLimitExceeded) || server.last() != "/list" {
		t.Fatalf("the trip ended with %v, after asking for %s", err, server.last())
	}
}

// Each item is made with the values read so far, which are rendered once for
// all of them, and a secret is looked for in what is shown of each without
// being written in its forms again. Rendered for every item, the list of 1000
// entries here alone took 1 GB, and masking a secret one half a minute.
func TestWhatEachItemOfALargeFanOutCosts(t *testing.T) {
	tier.Slow(t)
	entries := make([]map[string]string, alloctest.UnlessRaced(1000, 400))
	for i := range entries {
		entries[i] = map[string]string{"id": "entry-" + strconv.Itoa(i), "pad": strings.Repeat("p", 1000)}
	}
	list, err := json.Marshal(map[string]any{"ids": entries})
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	for i := range 10 {
		header.Set("X-Header-"+strconv.Itoa(i), "a value of no secret")
	}
	for _, secret := range []bool{false, true} {
		c := chainCollector(t, "/list", map[string]model.ChainExtract{"ids": {JSON: ".ids", Secret: secret}}, []model.ChainStep{{Name: "each", ForEach: "ids", Path: "/i/{{each.id}}", MaxItems: model.MaxChainMaxItems}}, func(c *model.Collector) {
			c.Answer, c.Limits.MaxResponseBytes = model.ChainAnswerAll, 10<<20
		})
		allocations, bytes := alloctest.Once(1, func() {
			first := &HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{}, Body: list}
			items := map[string]*HTTPResponse{"each": {StatusCode: http.StatusOK, Headers: header, Body: []byte(`{}`)}}
			response, _, err := PastedChain(context.Background(), "", c, RequestOverrides{}, first, items)
			if err != nil || len(response.Chain.Steps[1].Items) != len(entries) {
				t.Fatalf("the pasted chain: %v", err)
			}
		})
		if most := uint64(300_000 * len(entries)); bytes > most {
			t.Errorf("secret %v: %d items took %d bytes, more than %d", secret, len(entries), bytes, most)
		}
		if most := float64(1000 * len(entries)); allocations > most {
			t.Errorf("secret %v: %d items took %.0f allocations, more than %.0f", secret, len(entries), allocations, most)
		}
	}
}

// A report keeps the start of a value and of an entry, so the last trip's,
// which the status page holds, is small whatever the chain read.
func TestAReportKeepsTheStartOfALargeValue(t *testing.T) {
	long := strings.Repeat("x", 100<<10)
	server := newChainServer(t, map[string]string{"/list": `{"ids": ["` + long + `"]}`, "/i": `{}`})
	c := chainCollector(t, "/list", map[string]model.ChainExtract{"ids": jsonValue(".ids")}, []model.ChainStep{{Name: "each", ForEach: "ids", Path: "/i", Body: "{{each}}"}}, func(c *model.Collector) { c.Answer = model.ChainAnswerAll })
	response, err := fetchChained(c, server.URL, RequestOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if server.last() != "/i "+long {
		t.Fatalf("the item was sent %d bytes, want the whole entry's %d", len(server.last()), len(long))
	}
	summary := response.Chain.Summary()
	if value, each := summary.Steps[0].Values[0].Text, summary.Steps[1].Items[0].Each; len(value) > 600 || len(each) > 600 {
		t.Fatalf("the report keeps %d bytes of the value and %d of the entry", len(value), len(each))
	}
}

// tokenServer logs in at /login, whose nth token is t<n>, and passes a
// request with the token in force. revoke takes the one in force back.
type tokenServer struct {
	logins atomic.Int64
	valid  atomic.Int64
}

func (s *tokenServer) login(w http.ResponseWriter) {
	n := s.logins.Add(1)
	s.valid.Store(n)
	_, _ = fmt.Fprintf(w, `{"token": "t%d"}`, n)
}

func (s *tokenServer) revoke() { s.valid.Store(0) }

func (s *tokenServer) passes(r *http.Request) bool {
	return r.Header.Get("Authorization") == fmt.Sprintf("Bearer t%d", s.valid.Load())
}

// withLogin gives a collector a login at /login.
func withLogin(t *testing.T) func(*model.Collector) {
	files := secretFiles(t, map[string]string{"password": "p"})
	return func(c *model.Collector) {
		c.Request.Login = &model.LoginConfig{Type: "json", URL: "/login", Token: ".token", FieldFiles: files}
	}
}

// A token revoked in the middle of the fan-outs of several trips is replaced
// by one login for them all: the items in flight are refused it and sent
// again, beside items that are retried after a 503 and items that fail.
func TestLargeFanOutsShareOneReloginBesideRetriesAndFailures(t *testing.T) {
	freshLogins(t)
	const items, trips = 150, 4
	var tokens tokenServer
	var passed atomic.Int64
	var busy sync.Map
	server, _ := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			tokens.login(w)
			return
		}
		if !tokens.passes(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if passed.Add(1) == items*trips/2 {
			tokens.revoke()
		}
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/i/"))
		switch _, again := busy.LoadOrStore(r.URL.Path+r.Header.Get("X-Trip"), true); {
		case id%10 == 3:
			w.WriteHeader(http.StatusNotFound)
		case id%10 == 5 && !again:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = fmt.Fprintf(w, `{"id": %d}`, id)
		}
	})
	login := withLogin(t)
	c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip}, nil, func(c *model.Collector) {
		login(c)
		c.Request.Retry = model.RetryConfig{Attempts: 1, Backoff: model.Duration(time.Millisecond), Budget: everyRetry()}
	})
	var wg sync.WaitGroup
	for trip := range trips {
		wg.Go(func() {
			response, err := FetchCollector(context.Background(), server.URL, c, RequestOverrides{}, http.Header{"X-Trip": {strconv.Itoa(trip)}})
			if err != nil {
				t.Errorf("trip %d: %v", trip, err)
				return
			}
			step := response.Chain.Steps[1]
			if len(step.Items) != items || step.ItemsFailed != items/10 {
				t.Errorf("trip %d: %d of %d items failed, want %d of %d: %s", trip, step.ItemsFailed, len(step.Items), items/10, items, step.Error)
			}
			var document struct {
				Each []struct {
					Body struct {
						ID *int `json:"id"`
					} `json:"body"`
					Error string `json:"error"`
				} `json:"each"`
			}
			if err := json.Unmarshal(response.Body, &document); err != nil || len(document.Each) != items {
				t.Errorf("trip %d: the document holds %d items: %v", trip, len(document.Each), err)
				return
			}
			for i, item := range document.Each {
				if failed := i%10 == 3; failed != (item.Error != "") || !failed && (item.Body.ID == nil || *item.Body.ID != i) {
					t.Errorf("trip %d: item %d is %+v", trip, i, item)
				}
			}
		})
	}
	wg.Wait()
	if n := tokens.logins.Load(); n != 2 {
		t.Fatalf("%d logins, want 2: the first, and one for every item refused its token", n)
	}
}

// A trip whose new login is refused makes no other: each of the items left
// under skip would log in with the same password again, for which a server
// may lock the account.
func TestALargeFanOutTriesARefusedReloginOnce(t *testing.T) {
	freshLogins(t)
	const items = 200
	var logins atomic.Int64
	server, asked := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" && logins.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"token": "t1"}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})
	c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip}, nil, withLogin(t))
	response, err := fetchChained(c, server.URL, RequestOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if step := response.Chain.Steps[1]; step.ItemsFailed != items || !strings.Contains(step.Items[items-1].Error, "/login failed: the login was answered with HTTP status 401") {
		t.Fatalf("%d of %d items failed, the last with %q", step.ItemsFailed, items, step.Items[items-1].Error)
	}
	if n := logins.Load(); n != 2 {
		t.Fatalf("%d logins, want 2: the first, and the one that was refused", n)
	}
	if n := asked.Load() - logins.Load(); n > model.MaxChainConcurrency {
		t.Fatalf("%d items were sent after the login was refused, want no more than were in flight", n)
	}
	// The next trip logs in again: a refused login is the trip's alone.
	if _, err := fetchChained(c, server.URL, RequestOverrides{}); err == nil || logins.Load() != 3 {
		t.Fatalf("the next trip ended with %v after %d logins", err, logins.Load())
	}
}

// Items that hang, past the time an attempt may take, fail alone under skip:
// every other is answered, in its place, and the lists a later step is sent
// have a null for each that failed.
func TestAnItemThatTimesOutFailsAlone(t *testing.T) {
	const items = 60
	hangs := func(id int) bool { return id%20 == 7 }
	server, _ := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/end" {
			body, _ := io.ReadAll(r.Body)
			_, _ = w.Write(body)
			return
		}
		id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/i/"))
		if hangs(id) {
			<-r.Context().Done()
			return
		}
		_, _ = fmt.Fprintf(w, `{"v": %d}`, id)
	})
	testutil.GrowDeadline(t, 50*time.Millisecond, func(attempt time.Duration) error {
		c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip, Extract: map[string]model.ChainExtract{"v": jsonValue(".v")}}, []model.ChainStep{{Name: "end", Path: "/end", Body: "{{chain.v}}"}}, func(c *model.Collector) {
			c.Answer = model.ChainAnswerLast
			c.Request.Retry.AttemptTimeout = model.Duration(attempt)
		})
		response, err := fetchChained(c, server.URL, RequestOverrides{})
		if err != nil {
			return err
		}
		var values []*int
		if err := json.Unmarshal(response.Body, &values); err != nil || len(values) != items {
			return fmt.Errorf("the last step was sent %s: %w", response.Body, err)
		}
		for i, value := range values {
			if failed := response.Chain.Steps[1].Items[i].Error != ""; hangs(i) != failed || hangs(i) != (value == nil) || value != nil && *value != i {
				return fmt.Errorf("item %d: %q, sent on as %v", i, response.Chain.Steps[1].Items[i].Error, value)
			}
		}
		return nil
	})
}

// Under fail, the first of many items to fail ends those in flight, which
// were cancelled and did not fail, and no other is asked for.
func TestAnItemThatFailsEndsALargeFanOut(t *testing.T) {
	const items = 500
	all := make(chan struct{})
	var in atomic.Int64
	server, asked := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
		if in.Add(1) == model.MaxChainConcurrency {
			close(all)
		}
		<-all
		if r.URL.Path == "/i/3" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		<-r.Context().Done()
	})
	response, err := fetchChained(loadCollector(t, model.ChainStep{}, nil, nil), server.URL, RequestOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	step := response.Chain.Steps[1]
	if response.StatusCode != http.StatusNotFound || response.Chain.FailedItem != 4 || step.ItemsFailed != 1 || step.ItemsCancelled() != model.MaxChainConcurrency-1 {
		t.Fatalf("status %d at item %d, %d failed, %d cancelled", response.StatusCode, response.Chain.FailedItem, step.ItemsFailed, step.ItemsCancelled())
	}
	if n := asked.Load(); n != model.MaxChainConcurrency {
		t.Fatalf("%d items were asked for, want the %d in flight alone", n, model.MaxChainConcurrency)
	}
}

// A trip given up ends its fan-out whatever its items wait for, the target,
// a retry's backoff or their turn under the rate limit, and sends nothing
// more. An hour is waited for each, so only the cancellation ends them.
func TestAGivenUpTripEndsItsItemsWhateverTheyWaitFor(t *testing.T) {
	const items = 200
	hour := model.Duration(time.Hour)
	for name, test := range map[string]struct {
		edit func(*model.Collector)
		hang bool
		// sent is how many items are sent before the trip is given up.
		sent int64
	}{
		"the target": {nil, true, model.MaxChainConcurrency},
		"a backoff": {func(c *model.Collector) {
			c.Request.Retry = model.RetryConfig{Attempts: 3, Backoff: hour, RetryAfter: true, Budget: everyRetry()}
		}, false, model.MaxChainConcurrency},
		"the rate limit": {func(c *model.Collector) {
			// The list and one item go through.
			burst := 2
			c.Request.RateLimit = &model.RateLimitConfig{RequestsPerSecond: 1.0 / 3600, Burst: &burst}
		}, true, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var released atomic.Int64
			server, asked := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
				if test.hang {
					<-r.Context().Done()
					released.Add(1)
					return
				}
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip}, nil, test.edit)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, err := FetchCollector(ctx, server.URL, c, RequestOverrides{}, nil)
				ended <- err
			}()
			testutil.WaitFor(t, "the items to be sent", func() bool { return asked.Load() == test.sent })
			cancel()
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "the trip was cancelled after 0 of 200 items") {
					t.Fatalf("the trip ended with %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the trip goes on after it was given up")
			}
			if test.hang {
				testutil.WaitFor(t, "the target to be let go", func() bool { return released.Load() == test.sent })
			}
			if n := asked.Load(); n != test.sent {
				t.Fatalf("%d items were sent, %d of them after the trip was given up", n, n-test.sent)
			}
		})
	}
}

// A step whose path sends a value that was not found makes no request, for
// itself or for any entry of its fan-out: the path would be another's. In a
// query the value is empty, as written.
func TestAPathWithoutItsValueIsNotAskedFor(t *testing.T) {
	const want = "path sends {{chain.id}}, an optional value that was not found; the path would be another's"
	for name, step := range map[string]model.ChainStep{
		"a step":             {Name: "a", Path: "/jobs/{{chain.id}}"},
		"a fan-out":          {Name: "a", ForEach: "ids", Path: "/jobs/{{chain.id}}/{{each}}"},
		"a fan-out, skipped": {Name: "a", ForEach: "ids", Path: "/jobs/{{chain.id}}/{{each}}", OnItemError: model.ChainItemSkip},
	} {
		t.Run(name, func(t *testing.T) {
			server := newChainServer(t, map[string]string{"/list": idsList(50)})
			extract := map[string]model.ChainExtract{"id": {JSON: ".id", Optional: true}}
			if step.ForEach != "" {
				extract["ids"] = jsonValue(".ids")
			}
			c := chainCollector(t, "/list", extract, []model.ChainStep{step}, func(c *model.Collector) { c.Answer = model.ChainAnswerAll })
			_, err := fetchChained(c, server.URL, RequestOverrides{})
			if err == nil || err.Error() != `step "a": `+want {
				t.Fatalf("the trip ended with %v", err)
			}
			if report := failedChain(t, err); server.last() != "/list" || report.Steps[1].Requests != 0 || report.Steps[1].State != ChainStepFailed {
				t.Fatalf("the step asked for %s: %+v", server.last(), report.Steps[1])
			}
		})
	}
}

// Several trips at once of a chain with steps before and after its fan-out
// each send and answer their own values alone, and the document of all their
// answers is held to one response limit, which a step after the fan-out
// passes.
func TestTripsAtOnceKeepTheirChainsApart(t *testing.T) {
	const items, trips = 100, 6
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trip := r.URL.Query().Get("trip")
		cookie, _ := r.Cookie("trip")
		switch {
		case r.URL.Path == "/start":
			http.SetCookie(w, &http.Cookie{Name: "trip", Value: r.Header.Get("X-Trip"), Path: "/"})
			_, _ = fmt.Fprintf(w, `{"trip": "%s"}`, r.Header.Get("X-Trip"))
		case trip != r.Header.Get("X-Trip") || cookie == nil || cookie.Value != trip:
			w.WriteHeader(http.StatusConflict)
		case r.URL.Path == "/list":
			_, _ = io.WriteString(w, idsList(items))
		case r.URL.Path == "/sum":
			var values []string
			_ = json.NewDecoder(r.Body).Decode(&values)
			for i, value := range values {
				if value != trip+"-"+strconv.Itoa(i) {
					w.WriteHeader(http.StatusConflict)
					return
				}
			}
			_, _ = fmt.Fprintf(w, `{"values": %d, "pad": "%s"}`, len(values), strings.Repeat("p", 4000))
		default:
			_, _ = fmt.Fprintf(w, `{"v": "%s-%s"}`, trip, strings.TrimPrefix(r.URL.Path, "/i/"))
		}
	}))
	t.Cleanup(server.Close)
	own := map[string]string{"trip": "{{chain.trip}}"}
	chained := func(limit model.ByteSize) *model.Collector {
		return chainCollector(t, "/start", map[string]model.ChainExtract{"trip": jsonValue(".trip")}, []model.ChainStep{
			{Name: "list", Path: "/list", Query: own, Extract: map[string]model.ChainExtract{"ids": jsonValue(".ids")}},
			{Name: "each", ForEach: "ids", Path: "/i/{{each}}", Query: own, Concurrency: model.MaxChainConcurrency, Extract: map[string]model.ChainExtract{"v": jsonValue(".v")}},
			{Name: "sum", Path: "/sum", Query: own, Body: "{{chain.v}}"},
		}, func(c *model.Collector) { c.Answer, c.Limits.MaxResponseBytes = model.ChainAnswerAll, limit })
	}
	c := chained(1 << 20)
	var wg sync.WaitGroup
	for trip := range trips {
		wg.Go(func() {
			response, err := FetchCollector(context.Background(), server.URL, c, RequestOverrides{}, http.Header{"X-Trip": {strconv.Itoa(trip)}})
			if err != nil || response.Chain.Failed != "" || !strings.Contains(string(response.Body), `"values":100`) {
				t.Errorf("trip %d: %v, %s", trip, err, response.Body)
			}
		})
	}
	wg.Wait()
	_, err := FetchCollector(context.Background(), server.URL, chained(5000), RequestOverrides{}, http.Header{"X-Trip": {"1"}})
	if !errors.Is(err, model.ErrLimitExceeded) || failedChain(t, err).FailedStep != "sum" {
		t.Fatalf("a last step that passes the limit ended the trip with %v", err)
	}
}

// The trip's deadline ends a fan-out between other steps, though each item
// is within the time an attempt may take and has retries left: the step after
// it is not made.
func TestTheDeadlineEndsAFanOutWithRetriesLeft(t *testing.T) {
	const items = 300
	var ended atomic.Bool
	server, asked := loadServer(t, items, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/end" {
			ended.Store(true)
		}
		if id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/i/")); id < 40 {
			_, _ = io.WriteString(w, `{"v": 1}`)
			return
		}
		<-r.Context().Done()
	})
	c := loadCollector(t, model.ChainStep{OnItemError: model.ChainItemSkip, Extract: map[string]model.ChainExtract{"v": jsonValue(".v")}}, []model.ChainStep{{Name: "end", Path: "/end", Body: "{{chain.v}}"}}, func(c *model.Collector) {
		c.Request.Retry = model.RetryConfig{Attempts: 5, Backoff: model.Duration(time.Millisecond), AttemptTimeout: model.Duration(time.Hour)}
	})
	ctx, end := testutil.DeadlineEndedByHand()
	defer end()
	go func() {
		// The 40 answered and as many in flight as there may be.
		for asked.Load() < 40+model.MaxChainConcurrency && !ended.Load() {
			time.Sleep(time.Millisecond)
		}
		end()
	}()
	_, err := FetchCollector(ctx, server.URL, c, RequestOverrides{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "the trip's deadline came after 40 of 300 items") {
		t.Fatalf("the trip ended with %v", err)
	}
	report := failedChain(t, err)
	if ended.Load() || report.Steps[2].State != ChainStepNotReached || report.Steps[1].State != ChainStepTimedOut || report.Steps[1].Requests != 40+model.MaxChainConcurrency {
		t.Fatalf("the fan-out sent %d requests, and the step after it is %s", report.Steps[1].Requests, report.Steps[2].State)
	}
}
