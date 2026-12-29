//go:build !select_request_types || request_type_http

package fetch

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// sleeper is a target whose first answer says state, and that records the
// paths it is asked for.
func sleeper(t *testing.T, state string) (url string, asked func() []string) {
	t.Helper()
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/vehicles":
			_, _ = fmt.Fprintf(w, `{"state": %q, "id": 7, "doors": [1, 2]}`, state)
		case "/7/wake":
			_, _ = fmt.Fprint(w, `{"job": "w1", "parts": ["a", "b"]}`)
		default:
			_, _ = fmt.Fprint(w, `{"battery": 80}`)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL, func() []string { return paths }
}

// A step whose when gives false makes no request, and the chain goes on; one
// whose when gives true is made.
func TestAStepIsMadeWhenItsConditionIsTrue(t *testing.T) {
	c := chainCollector(t, "/vehicles", map[string]model.ChainExtract{"state": jsonValue(".state"), "id": jsonValue(".id")}, []model.ChainStep{
		{Name: "wake", When: `$chain.state == "asleep" # only then`, Method: "POST", Path: "/{{chain.id}}/wake"},
		{Name: "data", Path: "/{{chain.id}}/data"},
	}, nil)
	for state, want := range map[string][]string{
		"asleep": {"GET /vehicles", "POST /7/wake", "GET /7/data"},
		"online": {"GET /vehicles", "GET /7/data"},
	} {
		url, asked := sleeper(t, state)
		response, err := fetchChained(c, url, RequestOverrides{})
		if err != nil {
			t.Fatal(err)
		}
		if got := asked(); !slices.Equal(got, want) || string(response.Body) != `{"battery": 80}` {
			t.Errorf("%s: asked %v, want %v; the answer %s", state, got, want, response.Body)
		}
		wake := response.Chain.Steps[1]
		if made := state == "asleep"; wake.Reached() != made || (wake.State == ChainStepSkipped) == made || (wake.Requests == 1) != made {
			t.Errorf("%s: the step's report %+v", state, wake)
		}
		if _, there := response.Chain.JQSteps().(map[string]any)["wake"]; there != (state == "asleep") {
			t.Errorf("%s: $steps has the step: %v", state, there)
		}
	}
}

// In the document of answer: all a skipped step is null and a skipped fan-out
// an empty list, and every other step keeps its own name.
func TestASkippedStepIsNullInTheDocument(t *testing.T) {
	c := chainCollector(t, "/vehicles", map[string]model.ChainExtract{"state": jsonValue(".state"), "doors": jsonValue(".doors")}, []model.ChainStep{
		{Name: "wake", When: `$chain.state == "asleep"`, Path: "/7/wake"},
		{Name: "each_door", When: `$chain.state == "asleep"`, ForEach: "doors", Path: "/door/{{each}}"},
		{Name: "data", When: `$params.deep == "yes"`, Path: "/data"},
	}, func(c *model.Collector) { c.Answer = model.ChainAnswerAll })
	url, _ := sleeper(t, "online")
	response, err := fetchChained(c, url, RequestOverrides{Params: map[string]string{"param_deep": "yes"}})
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(response.Body, &document); err != nil {
		t.Fatal(err)
	}
	if len(document) != 4 || string(document["wake"]) != "null" || string(document["each_door"]) != "[]" || !strings.Contains(string(document["data"]), "battery") {
		t.Errorf("the document %s", response.Body)
	}
}

// What a skipped step would have read is null to a condition, no entries to a
// fan-out, and the empty text when it is optional; a step that sends any
// other fails, naming the step skipped.
func TestTheValuesOfASkippedStepAreNotRead(t *testing.T) {
	first := map[string]model.ChainExtract{"state": jsonValue(".state")}
	wake := model.ChainStep{Name: "wake", When: `$chain.state == "asleep"`, Path: "/7/wake", Extract: map[string]model.ChainExtract{"job": jsonValue(".job"), "parts": jsonValue(".parts")}}
	last := model.ChainStep{Name: "data", Path: "/data"}
	url, asked := sleeper(t, "online")
	c := chainCollector(t, "/vehicles", first, []model.ChainStep{wake,
		{Name: "job", When: `$chain.job != null`, Path: "/jobs/{{chain.job}}"},
		{Name: "part", ForEach: "parts", Path: "/parts/{{each}}"}, last}, nil)
	response, err := fetchChained(c, url, RequestOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /vehicles", "GET /data"}; !slices.Equal(asked(), want) {
		t.Errorf("asked %v, want %v", asked(), want)
	}
	if part := response.Chain.Steps[3]; part.State != ChainStepOK || part.ItemsTotal != 0 {
		t.Errorf("the fan-out over a value not read: %+v", part)
	}

	wake.Extract = map[string]model.ChainExtract{"job": jsonValue(".job")}
	c = chainCollector(t, "/vehicles", first, []model.ChainStep{wake, {Name: "data", Path: "/data", Query: map[string]string{"job": "{{chain.job}}"}}}, nil)
	_, err = fetchChained(c, url, RequestOverrides{})
	if want := `step "data": query.job sends {{chain.job}}, which step "wake" reads and was skipped`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("sending it: %v, want %s", err, want)
	}
	wake.Extract = map[string]model.ChainExtract{"job": {JSON: ".job", Optional: true}}
	c = chainCollector(t, "/vehicles", first, []model.ChainStep{wake, {Name: "data", Path: "/data", Query: map[string]string{"job": "{{chain.job}}"}}}, nil)
	if _, err := fetchChained(c, url, RequestOverrides{}); err != nil {
		t.Errorf("sending an optional one: %v", err)
	}
}

// A condition that gives anything but true or false, or fails, fails the step
// before its request, and quotes no secret value.
func TestAConditionThatIsNoneFailsItsStep(t *testing.T) {
	for when, want := range map[string]string{
		`$chain.state`:                      "gave text; it must give true or false",
		`$chain.id > 5, true`:               "gave more than one value",
		`empty`:                             "gave no value",
		`$chain.id | test("7")`:             "failed: ",
		`$chain.key | tonumber > 1`:         "failed on the values read",
		`$chain.id as $n | [$n] | .[0] > 9`: "",
	} {
		c := chainCollector(t, "/vehicles", map[string]model.ChainExtract{"id": jsonValue(".id"), "state": jsonValue(".state"), "key": {JSON: ".state", Secret: true}}, []model.ChainStep{
			{Name: "wake", When: when, Path: "/7/wake"},
			{Name: "data", Path: "/data", Query: map[string]string{"q": "{{chain.id}}{{chain.state}}{{chain.key}}"}},
		}, nil)
		url, asked := sleeper(t, "online")
		_, err := fetchChained(c, url, RequestOverrides{})
		if want == "" {
			if err != nil {
				t.Errorf("%s: %v", when, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), `step "wake": when `) || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "online") || len(asked()) != 1 {
			t.Errorf("%s: %v after %d requests, want %q", when, err, len(asked()), want)
		}
	}
}

// The load refuses a condition that cannot work.
func TestAConditionIsCheckedWhenItLoads(t *testing.T) {
	for when, want := range map[string]string{
		" ":                        "when is blank",
		`$chain.other == 1`:        "reads $chain.other, which no step before it reads",
		`$chain.own == 1`:          "reads $chain.own, which no step before it reads",
		`$chain["state"] == "x"`:   "reads $chain without a value's name",
		`$status == 200`:           "reads $status, which a condition does not have",
		`$chain.state == `:         "does not compile",
		`$chain.state == "x") | (`: "does not compile",
	} {
		c := chainedConfig(model.ChainStep{Name: "wake", When: when, Path: "/{{chain.state}}", Extract: map[string]model.ChainExtract{"own": jsonValue(".x")}}, model.ChainStep{Name: "data", Path: "/{{chain.own}}"})
		if err := ValidateRequest(c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", when, err, want)
		}
	}
	last := model.ChainStep{Name: "wake", When: `$chain.state == "asleep"`}
	c := chainedConfig(last)
	if err := ValidateRequest(c); err == nil || !strings.Contains(err.Error(), `ends with the step "wake", which has a when, under answer: last`) {
		t.Errorf("a condition on the last step: %v", err)
	}
	c = chainedConfig(last)
	c.Answer = model.ChainAnswerAll
	if err := ValidateRequest(c); err != nil {
		t.Errorf("a condition alone uses the value, under answer: all: %v", err)
	}
}

// chainedConfig is a collector that reads state and has steps, not checked.
func chainedConfig(steps ...model.ChainStep) *model.Collector {
	c := testutil.Collector("chained", "json")
	testutil.EditCollectorOwn(&c, func(r *HTTPConfig) {
		r.Extract, r.Then = map[string]model.ChainExtract{"state": jsonValue(".state")}, steps
	})
	return &c
}

// A value read may be true or false, which a condition takes as it is, and a
// step after it sends as text.
func TestAValueMayBeTrueOrFalse(t *testing.T) {
	for _, online := range []bool{true, false} {
		server := newChainServer(t, map[string]string{"/car": fmt.Sprintf("\ufeff{\"online\": %v}", online), "/data": `{}`})
		c := chainCollector(t, "/car", map[string]model.ChainExtract{"online": jsonValue(".online")}, []model.ChainStep{
			{Name: "data", When: "$chain.online", Path: "/data", Query: map[string]string{"was": "{{chain.online}}"}},
		}, func(c *model.Collector) { c.Answer = model.ChainAnswerAll })
		response, err := fetchChained(c, server.URL, RequestOverrides{})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"first":{"status":200,"body":{"online":false}},"data":null}`
		if online {
			want = `{"first":{"status":200,"body":{"online":true}},"data":{"status":200,"body":{}}}`
		}
		if string(response.Body) != want {
			t.Errorf("online %v: %s", online, response.Body)
		}
		if online && !strings.Contains(server.last(), "was=true") {
			t.Errorf("the step asked %s", server.last())
		}
	}
}

// What a probe's caller is told of a step that fails is the caller's part of
// the error, also where the chain rewrites it to mask a secret.
func TestAStepsErrorTellsItsCallerNoMoreWithASecret(t *testing.T) {
	r := &chainRun{ctx: withChainTrip(t.Context(), &url.URL{Scheme: "http", Host: "a"})}
	chainTripOf(r.ctx).keepSecret("s3cret")
	shown := r.shownError(model.WithOperatorDetail(errors.New("answered: s3cret of jdoe"), "answered for s3cret"))
	if shown.Error() != "answered: *** of jdoe" || model.CallerText(shown) != "answered for ***" {
		t.Errorf("shown %q, told %q", shown, model.CallerText(shown))
	}
}

// A step's own header may not be the one the login's token is sent in, which
// would take its place: Cookie for a login by a cookie.
func TestAStepsHeaderIsNotTheLogins(t *testing.T) {
	c := chainedConfig(model.ChainStep{Name: "data", Path: "/{{chain.state}}", Headers: map[string]string{"cookie": "lang=en"}})
	c.Request.Login = &model.LoginConfig{Type: "json", URL: "/login", TokenCookie: "SID", FieldFiles: map[string]string{"p": "/p"}}
	if err := ValidateRequest(c); err == nil || !strings.Contains(err.Error(), "sets Cookie, which carries the collector's credentials") {
		t.Errorf("a Cookie header beside a login by a cookie: %v", err)
	}
}
