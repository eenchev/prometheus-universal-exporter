//go:build !select_request_types || request_type_http

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocator"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// --healthcheck (internal/healthcheck), the exporter's, asks a running
// allocator: a container health check without curl.

// runHealthcheck runs the allocator's command line with args and returns its
// exit status and the JSON lines it wrote on stderr.
func runHealthcheck(t *testing.T, args ...string) (int, []map[string]any) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	if stdout.Len() != 0 {
		t.Errorf("%v wrote %q on stdout", args, stdout.String())
	}
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(stderr.String()), "\n") {
		if line == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("%v: a line on stderr is not JSON: %q", args, line)
		}
		lines = append(lines, fields)
	}
	return code, lines
}

// A running allocator passes both checks, the flag alone asking /ready, with
// a token on, since neither endpoint takes one, and without its files: the
// --config.file given does not exist.
func TestTheHealthcheckPassesOnARunningAllocator(t *testing.T) {
	token := testutil.WriteIn(t, t.TempDir(), "token", "s3cret\n")
	address := startRun(t, "--web.token-file="+token)
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--healthcheck"},
		{"--healthcheck=ready"},
		{"--healthcheck=health"},
		{"--healthcheck", "--config.file=/nonexistent/config.yaml"},
	} {
		for _, listen := range []string{address, ":" + port} {
			if code, lines := runHealthcheck(t, append(args, "--web.listen-address="+listen)...); code != 0 || len(lines) != 0 {
				t.Errorf("%v at %s: exit %d, stderr %v", args, listen, code, lines)
			}
		}
	}
}

// An allocator that is shutting down fails the readiness check, saying why,
// and still passes the liveness check.
func TestTheHealthcheckFailsAnAllocatorShuttingDown(t *testing.T) {
	conf := testutil.WriteIn(t, t.TempDir(), "config.yaml", `collectors:
  - name: demo
    request:
      type: http
    transform:
      type: regex
    metrics:
      - name: demo_value
        expression: 'value=(\d+)'
`)
	in, err := allocator.LoadInputs(allocator.Paths{Config: conf})
	if err != nil {
		t.Fatal(err)
	}
	alloc := allocator.New(in, allocator.Options{Logger: testutil.QuietLogger(t)})
	server := httptest.NewServer(alloc.Handler(""))
	t.Cleanup(server.Close)
	alloc.BeginShutdown()
	address := "--web.listen-address=" + server.Listener.Addr().String()
	code, lines := runHealthcheck(t, "--healthcheck", address)
	if code != 1 || len(lines) != 1 || lines[0]["msg"] != "healthcheck failed" || lines[0]["status"] != float64(503) ||
		lines[0]["answer"] != "the allocator is shutting down" || !strings.HasSuffix(lines[0]["url"].(string), "/ready") {
		t.Errorf("exit %d, stderr %v", code, lines)
	}
	if code, lines := runHealthcheck(t, "--healthcheck=health", address); code != 0 {
		t.Errorf("/health of a stopping allocator: exit %d, stderr %v", code, lines)
	}
}

// No allocator listening fails the check, and an endpoint the check does
// not have is a command-line error.
func TestTheHealthcheckFailsWithoutAnAllocator(t *testing.T) {
	code, lines := runHealthcheck(t, "--healthcheck", "--web.listen-address="+testutil.FreeTCPAddress(t))
	if code != 1 || len(lines) != 1 || !strings.Contains(lines[0]["error"].(string), "refused") {
		t.Errorf("exit %d, stderr %v", code, lines)
	}
	code, lines = runHealthcheck(t, "--healthcheck=healthz")
	if code != 2 || len(lines) != 1 || !strings.Contains(lines[0]["error"].(string), `--healthcheck "healthz" is not an endpoint`) {
		t.Errorf("exit %d, stderr %v", code, lines)
	}
}
