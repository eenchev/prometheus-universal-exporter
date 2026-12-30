//go:build !select_request_types || request_type_sql

package exporter

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// debugPgValues is a sql collector of a postgres server whose statement takes
// a probe parameter with a default.
func debugPgValues(t *testing.T) string {
	return `  - name: pg_values
    request:
      type: sql
      driver: postgres
      username: postgres
      password_file: ` + testutil.WriteFile(t, "password", "pw\n") + `
      statement: SELECT state, jobs FROM jobs WHERE jobs >= $1::int
      args: ["{{param_min:0}}"]
    transform:
      type: jq
    metrics:
      - name: demo_jobs
        items: .[]
        expression: .jobs
        labels:
          - name: state
            expression: .state
`
}

// The Collectors page asks a run of a sql collector for the database server, with
// the driver's port, and its own probe parameter; of a pasted response, the
// rows as JSON alone, with no Content-Type, status or headers, which an
// answer of rows has none of.
func TestTheDebugPageAsksASQLCollectorForItsServerAndItsRows(t *testing.T) {
	server := debugFormServer(t, debugPgValues(t))
	page, form := debugFormPage(t, server, "pg_values")
	want := collectorForm{
		RequestType: "sql", Kind: "sql · jq", TargetRequired: true, Answer: "Paste the rows as JSON, a list of objects of each row's columns by name, or, of several statements, an object of each one's list by its name, as the Response of a run shows them",
		TargetLabel: "Database server", TargetHint: "host or host:5432", Params: []formParam{{Name: "param_min", Default: "0"}},
	}
	if !reflect.DeepEqual(form, want) {
		t.Errorf("the form is %+v, want %+v", form, want)
	}
	requireDebugForm(t, page, form)
}

// A response pasted for a sql collector is its rows, as JSON, which its
// transform reads as it reads the rows a driver read; anything else is
// refused, saying what to paste.
func TestTheDebugPageReadsAPastedSQLResponseAsTheRows(t *testing.T) {
	server := debugFormServer(t, debugPgValues(t))
	post := func(body string) *httptest.ResponseRecorder {
		run, _ := json.Marshal(map[string]any{"configured": "pg_values", "body": body})
		request := httptest.NewRequest(http.MethodPost, "/debug/run", bytes.NewReader(run))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Debug-Run", "run")
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	recorder := post(`[{"state": "open", "jobs": 3}, {"state": "done", "jobs": 40, "note": null}, {"state": "late", "jobs": true}]`)
	var answer debugAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || !answer.OK {
		t.Fatalf("%d %v: %s", recorder.Code, err, recorder.Body)
	}
	if want := "# TYPE demo_jobs gauge\ndemo_jobs{state=\"open\"} 3\ndemo_jobs{state=\"done\"} 40\ndemo_jobs{state=\"late\"} 1\n"; answer.Series != want {
		t.Errorf("the series are %q, want %q", answer.Series, want)
	}
	for body, refusal := range map[string]string{
		`{"state": "open"}`:           "cannot unmarshal object",
		`[{"state": {"a": 1}}]`:       `row 1's state is a list or an object`,
		`[{"jobs": 1}] [{"jobs": 2}]`: "more follows the list",
		`[null]`:                      "row 1 is not an object",
		`null`:                        "it is null",
	} {
		recorder := post(body)
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "paste them as JSON, a list of objects") || !strings.Contains(recorder.Body.String(), refusal) {
			t.Errorf("%s: %d %s, want 400 with %q", body, recorder.Code, recorder.Body, refusal)
		}
	}
}

// The rows of several statements are pasted as a run shows them, an object of
// each one's list by its name, which the rules read as they read a run's.
func TestTheDebugPageReadsAPastedResponseOfSeveralSQLStatements(t *testing.T) {
	server := debugFormServer(t, `  - name: pg_queue
    request:
      type: sql
      driver: postgres
      username: postgres
      password_file: `+testutil.WriteFile(t, "password", "pw\n")+`
      statements:
        - {name: jobs, statement: "SELECT state, n FROM jobs"}
        - {name: oldest, statement: "SELECT age FROM oldest"}
    transform:
      type: jq
    metrics:
      - name: demo_jobs
        items: .jobs[]
        expression: .n
        labels:
          - name: state
            expression: .state
      - name: demo_oldest_seconds
        items: .oldest[]
        expression: .age
        required: false
`)
	post := func(body string) *httptest.ResponseRecorder {
		run, _ := json.Marshal(map[string]any{"configured": "pg_queue", "body": body})
		request := httptest.NewRequest(http.MethodPost, "/debug/run", bytes.NewReader(run))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Debug-Run", "run")
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	for body, want := range map[string]string{
		`{"jobs": [{"state": "open", "n": 3}, {"state": "late", "n": true}], "oldest": [{"age": 341.5}]}`: "# TYPE demo_jobs gauge\ndemo_jobs{state=\"open\"} 3\ndemo_jobs{state=\"late\"} 1\n# TYPE demo_oldest_seconds gauge\ndemo_oldest_seconds 341.5\n",
		`{"jobs": [{"state": "open", "n": 3}], "oldest": []}`:                                             "# TYPE demo_jobs gauge\ndemo_jobs{state=\"open\"} 3\n",
	} {
		recorder := post(body)
		var answer debugAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusOK || !answer.OK || answer.Series != want {
			t.Errorf("%s: %d %v, the series are %q, want %q: %s", body, recorder.Code, err, answer.Series, want, recorder.Body)
		}
	}
	for body, refusal := range map[string]string{
		`[{"state": "open", "n": 3}]`:                    "cannot unmarshal array",
		`{"jobs": [], "oldest": [], "olddest": []}`:      `it has \"olddest\", which is no statement of the collector`,
		`{"jobs": []}`:                                   "it has no list for oldest; a statement that returned no rows is []",
		`{"jobs": [], "oldest": null}`:                   "it has no list for oldest",
		`{"jobs": [{"n": 1}, {"n": [1]}], "oldest": []}`: "of jobs, row 2's n is a list or an object",
		`{"jobs": [], "oldest": []} {}`:                  "more follows the object",
	} {
		recorder := post(body)
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "runs several statements (jobs, oldest)") || !strings.Contains(recorder.Body.String(), refusal) {
			t.Errorf("%s: %d %s, want 400 with %q", body, recorder.Code, recorder.Body, refusal)
		}
	}
}
