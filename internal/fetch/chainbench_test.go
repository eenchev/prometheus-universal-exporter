//go:build !select_request_types || request_type_http

package fetch

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// BenchmarkAFanOutTrip is one trip of a chain that lists 200 entries and asks
// for each, logged in, two values read from each answer of about 4 KiB.
func BenchmarkAFanOutTrip(b *testing.B) {
	list := idsList(200)
	answer := fmt.Sprintf(`{"id": 7, "state": "running", "log": [%s1]}`, strings.Repeat(`{"line": "a < b", "n": 1.50}, `, 140))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			_, _ = io.WriteString(w, `{"token": "t"}`)
		case "/list":
			_, _ = io.WriteString(w, list)
		default:
			_, _ = io.WriteString(w, answer)
		}
	}))
	defer server.Close()
	password := filepath.Join(b.TempDir(), "password")
	if err := os.WriteFile(password, []byte("p"), 0o600); err != nil {
		b.Fatal(err)
	}
	c := model.Collector{Name: "bench", Answer: model.ChainAnswerAll, Request: model.RequestConfig{Type: RequestTypeHTTP, Path: "/list",
		Login: &model.LoginConfig{Type: "json", URL: "/login", Token: ".token", Fields: map[string]string{"user": "u", "scope": "read"}, FieldFiles: map[string]string{"password": password}},
		Own: HTTPConfig{Extract: map[string]model.ChainExtract{"ids": jsonValue(".ids")}, Then: []model.ChainStep{{
			Name: "each", ForEach: "ids", Path: "/i/{{each}}", Concurrency: 4, MaxItems: 1000, Query: map[string]string{"q": "{{each_index}}", "limit": "10"}, Headers: map[string]string{"X-Item": "{{each}}"},
			Extract: map[string]model.ChainExtract{"state": jsonValue(".state"), "id": jsonValue(".id")},
		}, {Name: "last", Method: http.MethodPost, Path: "/done", Form: map[string]string{"ids": "{{chain.id}}", "states": "{{chain.state}}"}}}}}}
	c.Limits.MaxResponseBytes = 10 << 20
	if err := ValidateRequest(&c); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fetchChained(&c, server.URL, RequestOverrides{}); err != nil {
			b.Fatal(err)
		}
	}
}
