//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// chainServer answers each path of answers with its text, and any other
// with 404. asked are the requests it was sent, each with its body.
type chainServer struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newChainServer(t *testing.T, answers map[string]string) *chainServer {
	t.Helper()
	s := &chainServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.asked = append(s.asked, strings.TrimSpace(r.URL.RequestURI()+" "+string(body)))
		s.mu.Unlock()
		answer, ok := answers[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *chainServer) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked[len(s.asked)-1]
}

// What a step sends of a value: a number jq computed as one read from the
// answer, a list as its JSON text, unescaped for HTML, an empty list for the
// values of a fan-out over none, and a link's query as it is written.
func TestAStepSendsEachKindOfValue(t *testing.T) {
	for name, test := range map[string]struct {
		first string
		value string
		then  []model.ChainStep
		want  string
	}{
		"a computed number":        {`{"id": 41}`, ".id + 1", []model.ChainStep{{Name: "a", Path: "/a/{{chain.v}}"}}, "/a/42"},
		"a computed fraction":      {`{"id": 3}`, ".id / 2", []model.ChainStep{{Name: "a", Path: "/a", Body: "{{chain.v}}"}}, "/a 1.5"},
		"a list":                   {`{"id": ["a&b", "<c>"]}`, ".id", []model.ChainStep{{Name: "a", Path: "/a", Body: "{{chain.v}}"}}, `/a ["a&b","<c>"]`},
		"an answer with a BOM":     {"\ufeff" + `{"id": 7}`, ".id", []model.ChainStep{{Name: "a", Path: "/a", Body: "{{chain.v}}"}}, "/a 7"},
		"a link's query":           {`{"id": "/a?x=1;2&bare&q=old&p=%zz"}`, ".id", []model.ChainStep{{Name: "a", URL: "{{chain.v}}", Query: map[string]string{"q": "new"}}}, "/a?x=1;2&bare&p=%zz&q=new"},
		"a link with a space":      {`{"id": "/a?x=a b"}`, ".id", []model.ChainStep{{Name: "a", URL: "{{chain.v}}"}}, "/a?x=a%20b"},
		"a fan-out over no entry":  {`{"id": []}`, ".id", []model.ChainStep{{Name: "each", ForEach: "v", Path: "/e/{{each}}", Extract: map[string]model.ChainExtract{"n": jsonValue(".n")}}, {Name: "a", Path: "/a", Body: `{"n": {{chain.n}}}`}}, `/a {"n": []}`},
		"a value like a parameter": {`{"id": "{{param_x}}"}`, ".id", []model.ChainStep{{Name: "a", Path: "/a", Body: "{{chain.v}}"}}, "/a {{param_x}}"},
	} {
		t.Run(name, func(t *testing.T) {
			server := newChainServer(t, map[string]string{"/list": test.first, "/a": `{}`, "/a/42": `{}`})
			c := chainCollector(t, "/list", map[string]model.ChainExtract{"v": jsonValue(test.value)}, test.then, nil)
			if _, err := fetchChained(c, server.URL, RequestOverrides{}); err != nil {
				t.Fatal(err)
			}
			if got := server.last(); got != test.want {
				t.Fatalf("the step sent %q, want %q", got, test.want)
			}
		})
	}
}

// An entry without a value a step sends fails its item, and no request is
// made for it: without its id, the path would be the list's.
func TestAFanOutAsksForNoEntryWithoutItsValue(t *testing.T) {
	server := newChainServer(t, map[string]string{"/list": `{"jobs": [{"id": "a"}, {"name": "b"}, {"id": null}, {"id": ""}, "text"]}`, "/jobs/a": `{}`, "/jobs/": `{}`})
	c := chainCollector(t, "/list", map[string]model.ChainExtract{"jobs": jsonValue(".jobs")}, []model.ChainStep{{Name: "job", ForEach: "jobs", Path: "/jobs/{{each.id}}", OnItemError: "skip"}}, func(c *model.Collector) { c.Answer = model.ChainAnswerAll })
	response, err := fetchChained(c, server.URL, RequestOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	step := response.Chain.Steps[1]
	if step.ItemsFailed != 4 || step.Requests != 1 || server.last() != "/jobs/a" {
		t.Fatalf("%d items failed of %d requests, the last %q: %s", step.ItemsFailed, step.Requests, server.last(), step.Error)
	}
	if want := "path sends {{each.id}}, which the entry has no value for"; step.Items[1].Error != want {
		t.Fatalf("the item failed with %q, want %q", step.Items[1].Error, want)
	}
}

// A secret value is shown nowhere: not a field of a secret list's entry, nor
// the rest of one that another begins, nor in the answer of a step that
// failed on another value or whose shown start ends within it.
func TestAChainMasksASecretWhereverItStands(t *testing.T) {
	secret := func(expression string) model.ChainExtract {
		return model.ChainExtract{JSON: expression, Secret: true}
	}
	send := []model.ChainStep{{Name: "a", Path: "/a", Query: map[string]string{"s": "{{chain.s}}", "t": "{{chain.t}}"}}}
	for name, test := range map[string]struct {
		first   string
		extract map[string]model.ChainExtract
		then    []model.ChainStep
	}{
		"a field of an entry": {`{"list": [{"token": "hush-entry", "n": 1}]}`, map[string]model.ChainExtract{"s": secret(".list")},
			[]model.ChainStep{{Name: "a", ForEach: "s", Path: "/a/{{each.token}}", Query: map[string]string{"q": "{{each.token}}"}}}},
		"one that begins another":   {`{"s": "ab", "t": "ab-hush"}`, map[string]model.ChainExtract{"s": secret(".s"), "t": secret(".t")}, send},
		"beside a value not found":  {`{"t": "hush"}`, map[string]model.ChainExtract{"s": jsonValue(".s"), "t": secret(".t")}, send},
		"at the end of the excerpt": {`{"s": 1, "pad": "` + strings.Repeat("x", 480) + `", "t": "hush-hush-hush-hush-hush"}`, map[string]model.ChainExtract{"s": jsonValue(".s"), "t": secret(".t")}, send},
		"escaped in the answer":     {`{"s": 1, "t": "hu\"sh"}`, map[string]model.ChainExtract{"s": jsonValue(".s"), "t": secret(".t")}, send},
	} {
		t.Run(name, func(t *testing.T) {
			server := newChainServer(t, map[string]string{"/list": test.first, "/a": `{}`, "/a/hush-entry": `{}`})
			c := chainCollector(t, "/list", test.extract, test.then, func(c *model.Collector) {
				if test.then[0].ForEach != "" {
					c.Answer = model.ChainAnswerAll
				}
			})
			ctx, trace := WithRequestTrace(context.Background())
			response, err := FetchCollector(ctx, server.URL, c, RequestOverrides{}, nil)
			var report *ChainReport
			if chainErr, ok := errors.AsType[*ChainError](err); ok {
				report = chainErr.Report
			} else if err != nil {
				t.Fatal(err)
			} else {
				report = response.Chain
			}
			parts := []any{err, trace.Requests()}
			for _, step := range report.Steps {
				parts = append(parts, step.URL, step.Error, step.Excerpt, step.Values)
				for _, item := range step.Items {
					parts = append(parts, item.URL, item.Each, item.Error)
				}
			}
			shown := fmt.Sprint(parts...)
			if strings.Contains(shown, "hu") {
				t.Fatalf("a part of the secret is shown:\n%s", shown)
			}
			if !strings.Contains(shown, "127.0.0.1") {
				t.Fatalf("the target's address is masked:\n%s", shown)
			}
		})
	}
}

// Items sent at once with a token that has just been revoked are all refused
// it. One login serves them all, and each is sent again with its token.
func TestAFanOutsItemsShareTheOneRelogin(t *testing.T) {
	freshLogins(t)
	const items = 4
	var logins atomic.Int64
	refused := make(chan struct{})
	var waiting atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login":
			_, _ = fmt.Fprintf(w, `{"token": "t%d"}`, logins.Add(1))
		case r.URL.Path == "/list":
			_, _ = io.WriteString(w, `{"ids": [1, 2, 3, 4]}`)
		case r.Header.Get("Authorization") == "Bearer t1":
			// Every item is refused only once all have been sent.
			if waiting.Add(1) == items {
				close(refused)
			}
			<-refused
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(server.Close)
	files := secretFiles(t, map[string]string{"password": "p"})
	c := chainCollector(t, "/list", map[string]model.ChainExtract{"ids": jsonValue(".ids")}, []model.ChainStep{{Name: "each", ForEach: "ids", Path: "/i/{{each}}", Concurrency: items}}, func(c *model.Collector) {
		c.Answer = model.ChainAnswerAll
		c.Request.Login = &model.LoginConfig{Type: "json", URL: "/login", Token: ".token", FieldFiles: files}
	})
	response, err := fetchChained(c, server.URL, RequestOverrides{})
	if err != nil || response.Chain.Failed != "" {
		t.Fatalf("the trip failed: %v, %+v", err, response)
	}
	if n := logins.Load(); n != 2 {
		t.Fatalf("%d logins, want 2: the first and one for every item", n)
	}
}

// The answers a fan-out keeps for answer: all are held to the response limit
// as they come: the trip fails, under skip too, before every entry is asked.
func TestAFanOutHoldsItsAnswersToTheResponseLimit(t *testing.T) {
	ids := strings.TrimSuffix(strings.Repeat(`"a",`, 100), ",")
	server := newChainServer(t, map[string]string{"/list": `{"ids": [` + ids + `]}`, "/i/a": `"` + strings.Repeat("x", 1000) + `"`})
	c := chainCollector(t, "/list", map[string]model.ChainExtract{"ids": jsonValue(".ids")}, []model.ChainStep{{Name: "each", ForEach: "ids", Path: "/i/{{each}}", OnItemError: "skip", Concurrency: 2}}, func(c *model.Collector) {
		c.Answer = model.ChainAnswerAll
		c.Limits.MaxResponseBytes = 5000
	})
	_, err := fetchChained(c, server.URL, RequestOverrides{})
	chainErr, ok := errors.AsType[*ChainError](err)
	if !ok || !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "exceeds the response limit 5000") {
		t.Fatalf("the trip ended with %v", err)
	}
	if n := chainErr.Report.Steps[1].Requests; n > 10 {
		t.Fatalf("%d entries were asked for past the limit", n)
	}
}

// A trip that its caller gave up says so, and not that its deadline came.
func TestACancelledFanOutSaysSo(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list" {
			_, _ = io.WriteString(w, `{"ids": [1, 2]}`)
			return
		}
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(server.Close)
	c := testutil.Collector("chained", "json")
	c.Request.Path, c.Answer, c.Limits.MaxResponseBytes = "/list", model.ChainAnswerAll, 1<<20
	testutil.EditCollectorOwn(&c, func(r *HTTPConfig) {
		r.Extract = map[string]model.ChainExtract{"ids": jsonValue(".ids")}
		r.Then = []model.ChainStep{{Name: "each", ForEach: "ids", Path: "/i/{{each}}"}}
	})
	if err := ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	_, err := FetchCollector(ctx, server.URL, &c, RequestOverrides{}, nil)
	if err == nil || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "the trip was cancelled after 0 of 2 items") {
		t.Fatalf("the trip ended with %v", err)
	}
}
