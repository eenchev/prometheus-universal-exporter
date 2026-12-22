package grpc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/grpctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoregistry"
)

const getStats = grpctest.Service + "/GetStats"

// grpcCollector calls GetStats with descriptors from the server's
// reflection service.
func grpcCollector() model.Collector {
	return model.Collector{
		Name:      "queue",
		Request:   model.RequestConfig{Type: fetch.RequestTypeGRPC, Own: GRPCConfig{RPC: getStats, Descriptors: "reflection"}},
		Transform: model.TransformConfig{Type: "jq"},
	}
}

func validGRPC(t *testing.T, c model.Collector) *model.Collector {
	t.Helper()
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	return &c
}

func wantRefused(t *testing.T, c model.Collector, fragment string) {
	t.Helper()
	err := fetch.ValidateRequest(&c)
	if err == nil || !strings.Contains(err.Error(), fragment) {
		t.Fatalf("got %v, want an error containing %q", err, fragment)
	}
}

// The health service's types are built in: it needs no descriptors, and
// its streaming Watch is refused at load.
func TestGRPCHealthNeedsNoDescriptors(t *testing.T) {
	c := model.Collector{Name: "health", Request: model.RequestConfig{Type: fetch.RequestTypeGRPC, Own: GRPCConfig{RPC: "grpc.health.v1.Health/Check"}}, Transform: model.TransformConfig{Type: "jq"}}
	checked := validGRPC(t, c)
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.RPC = "grpc.health.v1.Health/Watch" })
	wantRefused(t, c, "server streaming method")
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.RPC = "grpc.health.v1.Health/Check" })
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message = `{"servce": "x"}` })
	wantRefused(t, c, `unknown field "servce"`)

	server := grpctest.Start(t, grpctest.Options{})
	resp, err := fetch.FetchCollector(context.Background(), server.Addr, checked, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != `{"status":"SERVING"}` {
		t.Fatalf("body %s", resp.Body)
	}
}

// protoset reads a descriptor set, and the method is checked at load: it
// must exist, be unary, and take the message.
func TestGRPCProtoset(t *testing.T) {
	dir := t.TempDir()
	set := grpctest.WriteProtoset(t, filepath.Join(dir, "queue.pb"), false)
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Descriptors, r.ProtosetFile = "protoset", set })
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message = `{"queue": "orders", "include_shards": true}` })
	validGRPC(t, c)

	for _, tc := range []struct{ rpc, message, fragment string }{
		{"acme.queue.v1.Missing/Get", "", "the service acme.queue.v1.Missing is not in protoset_file"},
		{grpctest.Service + "/Get", "", "has no method Get; it has GetStats, Watch, Push, Sync, Explain"},
		{grpctest.Service + "/Watch", "", "is a server streaming method"},
		{grpctest.Service + "/Push", "", "is a client streaming method"},
		{grpctest.Service + "/Sync", "", "is a bidirectional streaming method"},
		{getStats, `{"queues": "x"}`, `does not fit acme.queue.v1.GetStatsRequest: (line 1:2): unknown field "queues"`},
		{getStats, `{"limit": "many"}`, "does not fit"},
	} {
		c := c
		testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.RPC, r.Message = tc.rpc, tc.message })
		wantRefused(t, c, tc.fragment)
	}
	// A placeholder with no default stands in with a value no probe need
	// send, so the message is checked only for being JSON.
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message = `{"limit": {{param_limit|json}}}` })
	validGRPC(t, c)

	// A set without an import it needs names it.
	full := grpctest.WriteProtoset(t, filepath.Join(dir, "full.pb"), true)
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message, r.ProtosetFile = "", full })
	validGRPC(t, c)
	missing := filepath.Join(dir, "missing.pb")
	if err := os.WriteFile(missing, []byte("not a descriptor set"), 0o600); err != nil {
		t.Fatal(err)
	}
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.ProtosetFile = missing })
	wantRefused(t, c, "is not a FileDescriptorSet")
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.ProtosetFile = filepath.Join(dir, "absent.pb") })
	wantRefused(t, c, "reading protoset_file")
}

// A descriptor set is read again when it changes on disk.
func TestGRPCProtosetIsReadAgainWhenItChanges(t *testing.T) {
	dir := t.TempDir()
	set := grpctest.WriteProtoset(t, filepath.Join(dir, "queue.pb"), false)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(set, old, old); err != nil {
		t.Fatal(err)
	}
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Descriptors, r.ProtosetFile = "protoset", set })
	checked := validGRPC(t, c)
	if _, err := staticMethod(checked); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(set, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := staticMethod(checked); err == nil || !strings.Contains(err.Error(), "is not in protoset_file") {
		t.Fatalf("an emptied protoset still answered: %v", err)
	}
}

// proto compiles .proto sources, resolving imports in proto_import_paths,
// the well-known types built in; a compile error names the file and line.
func TestGRPCProtoSources(t *testing.T) {
	dir := t.TempDir()
	queue := grpctest.WriteSources(t, dir)
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) {
		r.Descriptors, r.ProtoFiles, r.ProtoImportPaths = "proto", []string{queue}, []string{dir}
	})
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message = `{"queue": "orders"}` })
	checked := validGRPC(t, c)
	method, err := staticMethod(checked)
	if err != nil || method.path() != "/"+getStats {
		t.Fatalf("%v %v", method.path(), err)
	}

	// Without import paths, each file's directory is one, and queue.proto's
	// import by its path from the root is not found there.
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.ProtoImportPaths = nil })
	wantRefused(t, c, "acme/queue/v1/shard.proto")
	// A file outside every import path.
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.ProtoImportPaths = []string{filepath.Join(dir, "elsewhere")} })
	wantRefused(t, c, "is not under any of proto_import_paths")

	broken := filepath.Join(t.TempDir(), "broken.proto")
	if err := os.WriteFile(broken, []byte("syntax = \"proto3\";\npackage x;\nmessage M {\n  strin a = 1;\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.RPC, r.ProtoFiles, r.ProtoImportPaths = "x.S/M", []string{broken}, nil })
	wantRefused(t, c, "broken.proto:4:")
}

// Targets: host:port, dns:///, grpc:// and grpcs://, with a port, and
// nothing else. A port is written as a number is: queue.internal:+9090 was
// taken, and shown as a target, where its dial could only fail.
func TestGRPCTargets(t *testing.T) {
	c := validGRPC(t, grpcCollector())
	for target, want := range map[string]string{
		"queue.internal:9090":         "grpc://queue.internal:9090/" + getStats,
		"dns:///queue.internal:9090":  "grpc://queue.internal:9090/" + getStats,
		"grpc://10.0.0.5:9090":        "grpc://10.0.0.5:9090/" + getStats,
		"grpcs://queue.internal:9090": "grpcs://queue.internal:9090/" + getStats,
		"grpcs://[::1]:9090/":         "grpcs://[::1]:9090/" + getStats,
		"GRPCS://queue.internal:9090": "grpcs://queue.internal:9090/" + getStats,
		// Names of grpc-go's resolvers are host names like any other.
		"unix-abstract:9090": "grpc://unix-abstract:9090/" + getStats,
		"passthrough:9090":   "grpc://passthrough:9090/" + getStats,
	} {
		if err := fetch.CheckTarget(c, target, true); err != nil {
			t.Errorf("%s: %v", target, err)
		}
		if label, err := fetch.RequestLabelFor(target, c, fetch.RequestOverrides{}); err != nil || label != want {
			t.Errorf("%s: label %q, %v; want %q", target, label, err, want)
		}
		if fetch.DisplayTarget(c, target) != target {
			t.Errorf("%s: displayed as %q", target, fetch.DisplayTarget(c, target))
		}
	}
	if fetch.RequestMethodFor(c, fetch.RequestOverrides{}) != http.MethodPost || fetch.FetchStage(c) != "grpc" {
		t.Fatal("method or stage")
	}
	for target, fragment := range map[string]string{
		"queue.internal":                "is not host:port",
		"http://queue.internal:9090":    "has the scheme http://",
		"queue.internal:9090/x":         "has a path",
		"grpc://user@queue.internal:90": "has a path, query or user",
		"queue.internal:0":              "want a number from 1 to 65535",
		"queue.internal:09090":          "want a number from 1 to 65535",
		"queue.internal:+9090":          "want a number from 1 to 65535",
		"unix:8443":                     "names the host unix, which grpc-go would dial as a unix socket",
		"UNIX:8443":                     "names the host unix",
		"dns:///unix:8443":              "names the host unix",
		"grpcs://unix:8443":             "names the host unix",
	} {
		if err := fetch.CheckTarget(c, target, false); err == nil || !strings.Contains(err.Error(), fragment) {
			t.Errorf("%s: %v, want %q", target, err, fragment)
		}
		if fetch.DisplayTarget(c, target) != "<invalid target>" {
			t.Errorf("%s displayed as %q", target, fetch.DisplayTarget(c, target))
		}
	}
	// A tls block makes a bare target TLS, and contradicts grpc://.
	tlsCollector := grpcCollector()
	tlsCollector.Request.TLS = model.TLSConfig{ServerName: "queue.test"}
	withTLS := validGRPC(t, tlsCollector)
	if label, _ := fetch.RequestLabelFor("queue.internal:9090", withTLS, fetch.RequestOverrides{}); !strings.HasPrefix(label, "grpcs://") {
		t.Fatalf("label %q", label)
	}
	if err := fetch.CheckTarget(withTLS, "grpc://queue.internal:9090", true); err == nil || !strings.Contains(err.Error(), "asks for plaintext") {
		t.Fatalf("grpc:// with tls: %v", err)
	}
}

// A static target may set its own message, metadata and retry codes.
func TestGRPCStaticTargetRequest(t *testing.T) {
	dir := t.TempDir()
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) {
		r.Descriptors, r.ProtosetFile = "protoset", grpctest.WriteProtoset(t, filepath.Join(dir, "q.pb"), false)
	})
	checked := validGRPC(t, c)
	attempts := 2
	good := &model.StaticTarget{Name: "t", Target: "q:1", Request: model.TargetRequestConfig{
		Message: `{"queue": "b"}`, Metadata: map[string]string{"x-tenant": "b"},
		Retry: &model.TargetRetryConfig{Attempts: &attempts, Codes: []string{"aborted"}},
	}}
	// The check only reads the target, which may be in force; its codes are
	// written in upper case when its file is loaded.
	if err := fetch.CheckTargetRequest(good, checked); err != nil {
		t.Fatal(err)
	}
	if good.Request.Retry.Codes[0] != "aborted" {
		t.Fatalf("the check rewrote the codes: %v", good.Request.Retry.Codes)
	}
	fetch.NormalizeTargetRequest(good)
	if good.Request.Retry.Codes[0] != "ABORTED" {
		t.Fatalf("codes %v", good.Request.Retry.Codes)
	}
	overrides := fetch.TargetOverrides(good)
	if *overrides.Message != `{"queue": "b"}` || overrides.Metadata["x-tenant"] != "b" || overrides.Retry.Codes[0] != "ABORTED" {
		t.Fatalf("%+v", overrides)
	}
	for fragment, request := range map[string]model.TargetRequestConfig{
		"request.message is not JSON":             {Message: "{"},
		`unknown field "queues"`:                  {Message: `{"queues": "b"}`},
		"request.metadata X-A":                    {Metadata: map[string]string{"X-A": "b"}},
		"is not a gRPC status code":               {Retry: &model.TargetRetryConfig{Codes: []string{"NOPE"}}},
		"retry.non_idempotent, which does not":    {Retry: &model.TargetRetryConfig{NonIdempotent: new(bool)}},
		"retry.retry_after, which does not":       {Retry: &model.TargetRetryConfig{RetryAfter: new(bool)}},
		"request.method, which does not apply to": {Method: "GET"},
	} {
		target := &model.StaticTarget{Name: "t", Target: "q:1", Request: request}
		if err := fetch.CheckTargetRequest(target, checked); err == nil || !strings.Contains(err.Error(), fragment) {
			t.Errorf("%+v: %v, want %q", request, err, fragment)
		}
	}
}

// statsAnswer answers GetStats with a queue whose second shard is empty.
func statsAnswer(_ context.Context, _, request string) (string, error) {
	var in struct {
		Queue string `json:"queue"`
	}
	_ = json.Unmarshal([]byte(request), &in)
	return `{"shards": [{"id": "` + in.Queue + `-1", "depth": 12}, {"id": "` + in.Queue + `-2"}], "total": "12345678901234", "state": "STATE_OK", "updated": "2026-09-24T10:00:00Z"}`, nil
}

// A call end to end: the message with its placeholders, the metadata and
// credentials, the deadline, and the answer as JSON with zero values,
// the .proto's field names, 64-bit integers as strings and enums as names.
func TestGRPCCall(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer})
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message = `{"queue": {{param_queue|json}}, "include_shards": true}` })
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) {
		r.Metadata = map[string]string{"x-tenant": "{{param_tenant:default}}", "x-static": "one"}
	})
	c.Request.BearerTokenFile = token
	checked := validGRPC(t, c)
	// The probe's timeout is the deadline the server is to see, and no
	// measure of the call: a minute, which a busy machine does not use up.
	overrides := fetch.RequestOverrides{Params: map[string]string{"param_queue": "orders"}, Timeout: time.Minute}
	forwarded := http.Header{"X-Request-Id": {"r1"}, "Grpc-Timeout": {"1S"}, "Host": {"elsewhere"}}
	resp, err := fetch.FetchCollector(context.Background(), server.Addr, checked, overrides, forwarded)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"shards":[{"id":"orders-1","depth":"12"},{"id":"orders-2","depth":"0"}],"total":"12345678901234","state":"STATE_OK","updated":"2026-09-24T10:00:00Z","empty_count":0}`
	if string(resp.Body) != want {
		t.Fatalf("body\n%s\nwant\n%s", resp.Body, want)
	}
	if resp.StatusCode != http.StatusOK || resp.Headers.Get("Content-Type") != "application/json" || resp.Target != server.Addr {
		t.Fatalf("%d %v", resp.StatusCode, resp.Headers)
	}
	calls := server.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	call := calls[0]
	if call.Request != `{"queue":"orders","include_shards":true}` {
		t.Fatalf("request %s", call.Request)
	}
	md := call.Metadata
	if md.Get("x-tenant")[0] != "default" || md.Get("x-static")[0] != "one" || md.Get("authorization")[0] != "Bearer s3cret" || md.Get("x-request-id")[0] != "r1" {
		t.Fatalf("metadata %v", md)
	}
	if call.Deadline <= 0 || call.Deadline > time.Minute {
		t.Fatalf("deadline %s did not reach the server", call.Deadline)
	}

	// The probe's message replaces the collector's, as it is.
	message := `{"queue": "direct"}`
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, checked, fetch.RequestOverrides{Message: &message}, nil); err != nil {
		t.Fatal(err)
	}
	if got := server.Calls()[1].Request; got != `{"queue":"direct"}` {
		t.Fatalf("request %s", got)
	}
}

// An answer holding google.protobuf.Any values of the service's own types is
// rendered with each as the message it carries, whether the method's types
// came from reflection, a protoset or .proto files: the exporter's built-in
// types know nothing of acme.queue.v1.Detail. A built-in type the service's
// descriptors do not describe, google.protobuf.Duration, is rendered too.
func TestGRPCAnAnswerWithAnyOfTheServicesOwnTypes(t *testing.T) {
	answer := func(context.Context, string, string) (string, error) {
		return `{"details": [{"@type": "type.googleapis.com/acme.queue.v1.Detail", "reason": "slow consumer", "waiting": 7}, {"@type": "type.googleapis.com/google.protobuf.Duration", "value": "1.500s"}]}`, nil
	}
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: answer})
	dir := t.TempDir()
	queue := grpctest.WriteSources(t, dir)
	set := grpctest.WriteProtoset(t, filepath.Join(dir, "queue.pb"), false)
	want := `{"details":[{"@type":"type.googleapis.com/acme.queue.v1.Detail","reason":"slow consumer","waiting":"7"},{"@type":"type.googleapis.com/google.protobuf.Duration","value":"1.500s"}]}`
	for name, configure := range map[string]func(*model.Collector){
		"reflection": func(*model.Collector) {},
		"protoset": func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Descriptors, r.ProtosetFile = "protoset", set })
		},
		"proto": func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) {
				r.Descriptors, r.ProtoFiles, r.ProtoImportPaths = "proto", []string{queue}, []string{dir}
			})
		},
	} {
		c := grpcCollector()
		testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.RPC = grpctest.Service + "/Explain" })
		configure(&c)
		checked := validGRPC(t, c)
		resp, err := fetch.FetchCollector(context.Background(), server.Addr, checked, fetch.RequestOverrides{}, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(resp.Body) != want {
			t.Fatalf("%s: body\n%s\nwant\n%s", name, resp.Body, want)
		}
	}
}

// A server that comes back is answered at the next probe. While the server
// is down, probes leave the cached connection backing off before it tries
// again, and grpc-go fails every call at once while it waits: without a
// probe ending the wait, the first probe after the server returned would
// fail too.
//
// The connection would wait an hour by itself, so the probe after the server
// returned is answered because it ended that wait, and it has a minute to
// connect in: a busy machine makes the test slower, and no time is measured.
func TestGRPCAServerThatComesBackIsReachedAtTheNextProbe(t *testing.T) {
	tier.Slow(t)
	connectionsWaitAnHour(t)
	server := grpctest.Start(t, grpctest.Options{Answer: statsAnswer})
	addr := server.Addr
	dir := t.TempDir()
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) {
		r.Descriptors, r.ProtosetFile = "protoset", grpctest.WriteProtoset(t, filepath.Join(dir, "queue.pb"), false)
	})
	checked := validGRPC(t, c)
	probe := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, err := fetch.FetchCollector(ctx, addr, checked, fetch.RequestOverrides{}, nil)
		return err
	}
	if err := probe(); err != nil {
		t.Fatal(err)
	}
	server.Stop()
	// Down, and probed until the connection is seen refused and waiting to
	// try again: the first probes may still find the connection the server
	// has closed, which fails them before another is tried.
	failed := func() bool {
		if err := probe(); err == nil {
			t.Fatal("a probe of a stopped server succeeded")
		}
		state, kept := keptConnectionState(addr, checked)
		return kept && state == connectivity.TransientFailure
	}
	testutil.WaitFor(t, "the probes of the stopped server to leave its connection failed and waiting", failed)
	// And once more, by a probe that finds it so, ends the wait, and is
	// refused again.
	if !failed() {
		t.Fatal("a connection that was refused again is no longer failed and waiting")
	}
	grpctest.Start(t, grpctest.Options{Answer: statsAnswer, Addr: addr})
	callsWaitForAConnection(t)
	if err := probe(); err != nil {
		t.Fatalf("the first probe after the server came back failed: %v", err)
	}
}

// A message that does not fit the method fails at the message stage,
// before the target is called, and made no call.
func TestGRPCMessageThatDoesNotFit(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1"})
	c := validGRPC(t, grpcCollector())
	message := `{"queue": 5}`
	_, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{Message: &message}, nil)
	var stage *fetch.StageError
	if !errors.As(err, &stage) || fetch.FetchErrorStage(c, err) != "message" || !strings.Contains(err.Error(), "does not fit acme.queue.v1.GetStatsRequest") {
		t.Fatalf("%v", err)
	}
	if code, ok := fetch.GRPCStatusCode(c, err); code != -1 || !ok {
		t.Fatalf("code %d", code)
	}
	if len(server.Calls()) != 0 {
		t.Fatal("the target was called")
	}
}

// A status other than OK fails the fetch with its code and message.
func TestGRPCStatusErrors(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(context.Context, string, string) (string, error) {
		return "", status.Error(codes.PermissionDenied, "tenant may not read queues")
	}})
	c := validGRPC(t, grpcCollector())
	_, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil)
	var callErr *fetch.CallStatusError
	if !errors.As(err, &callErr) || callErr.CodeName != "PERMISSION_DENIED" || err.Error() != "gRPC call failed: PERMISSION_DENIED: tenant may not read queues" {
		t.Fatalf("%v", err)
	}
	if code, ok := fetch.GRPCStatusCode(c, err); code != 7 || !ok || fetch.FetchErrorStage(c, err) != "grpc" {
		t.Fatalf("code %d stage %s", code, fetch.FetchErrorStage(c, err))
	}
	if code, ok := fetch.GRPCStatusCode(c, nil); code != 0 || !ok {
		t.Fatal("OK is 0")
	}

	// A server that is not there is UNAVAILABLE: the refusal ends the call,
	// long before the minute it has.
	server.Stop()
	_, err = fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{Timeout: time.Minute}, nil)
	if code, _ := fetch.GRPCStatusCode(c, err); code != int(codes.Unavailable) {
		t.Fatalf("%v", err)
	}
}

// UNAVAILABLE is retried by default, other codes only when retry.codes
// lists them, and a static target's codes replace the collector's.
func TestGRPCRetries(t *testing.T) {
	var failures atomic.Int32
	var code atomic.Int32
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(ctx context.Context, m, r string) (string, error) {
		if failures.Add(-1) >= 0 {
			return "", status.Error(codes.Code(code.Load()), "not now") //nolint:gosec // G115: a small test code
		}
		return statsAnswer(ctx, m, r)
	}})
	c := grpcCollector()
	c.Request.Retry.Attempts = 2
	checked := validGRPC(t, c)
	calls := func() int { return len(server.Calls()) }
	try := func(n int32, with codes.Code, overrides fetch.RequestOverrides) error {
		failures.Store(n)
		code.Store(int32(with)) //nolint:gosec // G115: a small test code
		_, err := fetch.FetchCollector(context.Background(), server.Addr, checked, overrides, nil)
		return err
	}
	if err := try(2, codes.Unavailable, fetch.RequestOverrides{}); err != nil || calls() != 3 {
		t.Fatalf("UNAVAILABLE twice: %v after %d calls", err, calls())
	}
	before := calls()
	if err := try(1, codes.Aborted, fetch.RequestOverrides{}); err == nil || calls()-before != 1 {
		t.Fatalf("ABORTED was retried: %v after %d calls", err, calls()-before)
	}
	before = calls()
	if err := try(1, codes.Aborted, fetch.RequestOverrides{Retry: &model.TargetRetryConfig{Codes: []string{"ABORTED"}}}); err != nil || calls()-before != 2 {
		t.Fatalf("ABORTED listed: %v after %d calls", err, calls()-before)
	}
	before = calls()
	attempts := 0
	if err := try(1, codes.Unavailable, fetch.RequestOverrides{Retry: &model.TargetRetryConfig{Attempts: &attempts}}); err == nil || calls()-before != 1 {
		t.Fatalf("no retries: %v after %d calls", err, calls()-before)
	}
}

// A call that hangs ends at retry.attempt_timeout and is retried, though
// retry.codes lists no DEADLINE_EXCEEDED; the last one's error says that its
// attempt_timeout ended it.
func TestGRPCRetriesACallThatRunsOutOfItsAttemptTimeout(t *testing.T) {
	var hangs atomic.Int32
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(ctx context.Context, m, r string) (string, error) {
		if hangs.Add(-1) >= 0 {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return statsAnswer(ctx, m, r)
	}})
	c := grpcCollector()
	c.Request.Retry = model.RetryConfig{Attempts: 1, AttemptTimeout: model.Duration(time.Second)}
	checked := validGRPC(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var counts fetch.RetryCounts
	hangs.Store(1)
	if _, err := fetch.FetchCollector(fetch.WithRetryCounts(ctx, &counts), server.Addr, checked, fetch.RequestOverrides{}, nil); err != nil || counts.Made[fetch.RetryTimeout].Load() != 1 {
		t.Fatalf("one hang: %v, %d timeouts counted", err, counts.Made[fetch.RetryTimeout].Load())
	}
	hangs.Store(2)
	_, err := fetch.FetchCollector(ctx, server.Addr, checked, fetch.RequestOverrides{}, nil)
	if code, _ := fetch.GRPCStatusCode(checked, err); code != int(codes.DeadlineExceeded) || err == nil || !strings.Contains(err.Error(), "the attempt ran out of its retry.attempt_timeout of 1s") {
		t.Fatalf("two hangs: %v", err)
	}
}

// An answer over max_response_bytes is refused as a limit.
func TestGRPCResponseLimit(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(context.Context, string, string) (string, error) {
		return `{"shards": [{"id": "` + strings.Repeat("x", 2048) + `"}]}`, nil
	}})
	c := grpcCollector()
	c.Request.MaxResponseBytes = 1024
	_, err := fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, c), fetch.RequestOverrides{}, nil)
	var callErr *fetch.CallStatusError
	if !errors.As(err, &callErr) || callErr.CodeName != "RESOURCE_EXHAUSTED" || !errors.Is(err, model.ErrLimitExceeded) {
		t.Fatalf("%v", err)
	}
}

// Reflection v1, the v1alpha fallback, and a server with neither; answers
// are kept, and asked again after the method was not found.
func TestGRPCReflection(t *testing.T) {
	c := validGRPC(t, grpcCollector())
	for _, version := range []string{"v1", "v1alpha", "both"} {
		server := grpctest.Start(t, grpctest.Options{Reflection: version, Answer: statsAnswer})
		if _, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil); err != nil {
			t.Fatalf("%s: %v", version, err)
		}
	}
	bare := grpctest.Start(t, grpctest.Options{})
	_, err := fetch.FetchCollector(context.Background(), bare.Addr, c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "has no reflection service") || !strings.Contains(err.Error(), "use descriptors: protoset or proto") {
		t.Fatalf("%v", err)
	}
	if code, _ := fetch.GRPCStatusCode(c, err); code != int(codes.Unimplemented) {
		t.Fatalf("code %d", code)
	}

	// The answer is kept: a second call does not ask again.
	var unimplemented atomic.Bool
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(ctx context.Context, m, r string) (string, error) {
		if unimplemented.CompareAndSwap(true, false) {
			return "", status.Error(codes.Unimplemented, "unknown method")
		}
		return statsAnswer(ctx, m, r)
	}})
	key := reflectedKey{conn: grpcConnKey{dial: server.Addr, policy: fetch.PolicyOf(c)}, service: grpctest.Service}
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	first := reflectionAnswers.fetchedAt(key)
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if first.IsZero() || !reflectionAnswers.fetchedAt(key).Equal(first) {
		t.Fatal("the reflection answer was not kept")
	}
	// UNIMPLEMENTED asks again and calls again, once, beside the retries.
	unimplemented.Store(true)
	before := len(server.Calls())
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if len(server.Calls())-before != 2 || reflectionAnswers.fetchedAt(key).Equal(first) {
		t.Fatalf("%d calls; asked again: %v", len(server.Calls())-before, !reflectionAnswers.fetchedAt(key).Equal(first))
	}
	// An answer older than the TTL is forgotten:
	// TestGRPCReflectionAnswersAreForgottenOnTheirOwnAndBounded.

	// A service the reflection service does not know.
	missing := grpcCollector()
	testutil.EditCollectorOwn(&missing, func(r *GRPCConfig) { r.RPC = "acme.queue.v1.Missing/Get" })
	_, err = fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, missing), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "does not know the service acme.queue.v1.Missing") {
		t.Fatalf("%v", err)
	}
}

// TLS: grpcs:// with the CA, server_name for a certificate of another name,
// and insecure_skip_verify, which a probe may override.
func TestGRPCTLS(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{TLS: true, Reflection: "v1", Answer: statsAnswer})
	c := grpcCollector()
	c.Request.TLS = model.TLSConfig{CAFile: server.CAFile}
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, c), fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	c.Request.TLS.ServerName = "queue.test"
	if _, err := fetch.FetchCollector(context.Background(), "grpcs://"+server.Addr, validGRPC(t, c), fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	c.Request.TLS.ServerName = "wrong.test"
	wrong := validGRPC(t, c)
	// The handshake that fails ends the call, long before the minute it has.
	_, err := fetch.FetchCollector(context.Background(), server.Addr, wrong, fetch.RequestOverrides{Timeout: time.Minute}, nil)
	if code, _ := fetch.GRPCStatusCode(wrong, err); code != int(codes.Unavailable) {
		t.Fatalf("a certificate for another name was accepted: %v", err)
	}
	skip := true
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, wrong, fetch.RequestOverrides{InsecureSkipVerify: &skip}, nil); err != nil {
		t.Fatal(err)
	}
	// Plaintext to a TLS server fails.
	_, err = fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, grpcCollector()), fetch.RequestOverrides{Timeout: 2 * time.Second}, nil)
	if err == nil {
		t.Fatal("plaintext reached a TLS server")
	}
}

// Connections are kept per target and TLS settings (closing them unused is
// TestGRPCAConnectionNoCallHoldsIsClosedOnItsOwn).
func TestGRPCConnectionsAreReused(t *testing.T) {
	cache := &grpcConnCache{entries: map[grpcConnKey]*grpcConnEntry{}}
	start := time.Now()
	// call is a call that has ended: it took the connection and let it go.
	call := func(key grpcConnKey, at time.Time) *grpcConnEntry {
		t.Helper()
		entry, err := cache.get(key, at)
		if err != nil {
			t.Fatal(err)
		}
		cache.release(entry)
		return entry
	}
	a := grpcConnKey{dial: "127.0.0.1:1"}
	first := call(a, start)
	if again := call(a, start.Add(time.Minute)); first != again {
		t.Fatal("a second call made a new connection")
	}
	call(grpcConnKey{dial: "127.0.0.1:2"}, start.Add(2*time.Minute))
	if cache.size() != 2 {
		t.Fatalf("%d connections", cache.size())
	}
	// A missing CA is an error, not a connection.
	if _, err := cache.get(grpcConnKey{dial: "127.0.0.1:3", tls: true, settings: model.TLSConfig{CAFile: "/nonexistent"}}, start); err == nil {
		t.Fatal("a missing CA file made a connection")
	}
}

// fetchedAt is when the answer under key was fetched, zero when there is
// none.
func (r *reflected) fetchedAt(key reflectedKey) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry := r.entries[key]; entry != nil {
		return entry.fetched
	}
	return time.Time{}
}

// The size limit bounds the JSON an answer becomes as well as the message:
// zero values written can make it much larger. The call itself was OK.
func TestGRPCTheJSONAnswerIsLimitedToo(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(context.Context, string, string) (string, error) {
		return `{"shards": [` + strings.TrimSuffix(strings.Repeat(`{},`, 200), ",") + `]}`, nil
	}})
	c := grpcCollector()
	c.Request.MaxResponseBytes = 1024
	checked := validGRPC(t, c)
	_, err := fetch.FetchCollector(context.Background(), server.Addr, checked, fetch.RequestOverrides{}, nil)
	if err == nil || !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "bytes as JSON, over the response limit of 1024") {
		t.Fatalf("%v", err)
	}
	// The size the answer had is no part of what the failure is to the
	// log; the limit is.
	if same := model.SameFailureText(err); same == err.Error() || !strings.Contains(same, "bytes as JSON, over the response limit of 1024") {
		t.Fatalf("the failure %v is recognised by %q", err, same)
	}
	if code, _ := fetch.GRPCStatusCode(checked, err); code != 0 {
		t.Fatalf("code %d, want 0: the call was answered OK", code)
	}
}

// Probes of a new target that miss the reflection answer together share one
// question to the server.
func TestGRPCConcurrentMissesAskReflectionOnce(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer})
	c := validGRPC(t, grpcCollector())
	const probes = 8
	errs := make(chan error, probes)
	for range probes {
		go func() {
			_, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil)
			errs <- err
		}()
	}
	for range probes {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := server.ReflectionStreams.Load(); n != 1 {
		t.Fatalf("%d reflection streams for %d concurrent probes, want 1", n, probes)
	}
}

// A probe whose deadline ends while the shared reflection question is in
// flight fails alone: the question is not its own, and the probes still
// waiting get the answer. The probe drops the connection as it gives up, for
// all it knows the connection is dead, but the connection is not closed under
// the question and the probe still waiting.
func TestGRPCAShortProbeDoesNotFailTheSharedReflection(t *testing.T) {
	// The server holds the question until the short probe has given up: a
	// question answered after a fixed time was answered, on a busy machine,
	// before the patient probe had joined it.
	answer := make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(release)
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer, ReflectionHold: answer})
	c := validGRPC(t, grpcCollector())
	short, endDeadline := testutil.DeadlineEndedByHand()
	shortDone := make(chan error, 1)
	go func() {
		_, err := fetch.FetchCollector(short, server.Addr, c, fetch.RequestOverrides{}, nil)
		shortDone <- err
	}()
	// The short probe starts the question; the patient one joins it.
	waitFor(t, "the short probe's question to reach the server", func() bool { return server.ReflectionStreams.Load() > 0 })
	patientDone := make(chan error, 1)
	go func() {
		_, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil)
		patientDone <- err
	}()
	// Both probes and the question hold the connection.
	key := grpcConnKey{dial: server.Addr, policy: fetch.PolicyOf(c)}
	waitFor(t, "the patient probe to join the question", func() bool { return grpcConns.Get().holders(key) == 3 })
	endDeadline()
	if err := <-shortDone; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the short probe outlived its deadline: %v", err)
	}
	release()
	if err := <-patientDone; err != nil {
		t.Fatalf("the patient probe failed with the short one: %v", err)
	}
	if n := server.ReflectionStreams.Load(); n != 1 {
		t.Fatalf("%d reflection streams, want 1", n)
	}
	// The question outlives the probe that started it even when no other
	// probe waits: its answer serves the next probe, which asks nothing.
	// This server too holds the question, until the probe has given up, and
	// the probe gives up when its question is seen at the server: with a
	// deadline of 50ms and a question answered after 300ms, a probe the
	// machine was late with gave up before it had asked anything, and the
	// test passed without the question having been left by a probe.
	alone := validGRPC(t, grpcCollector())
	lonelyAnswer := make(chan struct{})
	releaseLonely := sync.OnceFunc(func() { close(lonelyAnswer) })
	t.Cleanup(releaseLonely)
	lonely := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer, ReflectionHold: lonelyAnswer})
	short, endDeadline = testutil.DeadlineEndedByHand()
	go func() {
		_, err := fetch.FetchCollector(short, lonely.Addr, alone, fetch.RequestOverrides{}, nil)
		shortDone <- err
	}()
	waitFor(t, "the lonely probe's question to reach the server", func() bool { return lonely.ReflectionStreams.Load() > 0 })
	endDeadline()
	if err := <-shortDone; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the short probe outlived its deadline: %v", err)
	}
	lonelyKey := reflectedKey{conn: grpcConnKey{dial: lonely.Addr, policy: fetch.PolicyOf(alone)}, service: grpctest.Service}
	if !reflectionAnswers.fetchedAt(lonelyKey).IsZero() {
		t.Fatal("the question was answered while the server held it")
	}
	releaseLonely()
	waitFor(t, "the question the short probe left behind to be answered", func() bool { return !reflectionAnswers.fetchedAt(lonelyKey).IsZero() })
	if _, err := probeGRPC(lonely.Addr, alone, time.Minute, fetch.RequestOverrides{}); err != nil {
		t.Fatal(err)
	}
	if n := lonely.ReflectionStreams.Load(); n != 1 {
		t.Fatalf("%d reflection streams, want the one the short probe started", n)
	}
}

// holders is how many calls and reflection questions hold the connection
// kept for key, zero when there is none.
func (c *grpcConnCache) holders(key grpcConnKey) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		return entry.calls
	}
	return 0
}

// A slow read of one descriptor set keeps no other set waiting.
func TestGRPCDescriptorSetsAreReadApart(t *testing.T) {
	sets := &fileSets{slots: map[string]*fileSetSlot{}}
	release := make(chan struct{})
	started := make(chan struct{})
	go func() {
		_, _ = sets.get("slow", func() (*protoregistry.Files, []string, error) {
			close(started)
			<-release
			return new(protoregistry.Files), nil, nil
		})
	}()
	<-started
	done := make(chan struct{})
	go func() {
		_, _ = sets.get("fast", func() (*protoregistry.Files, []string, error) { return new(protoregistry.Files), nil, nil })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("a second set waited for the first set's read")
	}
	close(release)
}

// A grpc collector's allowed_targets and denied_targets refuse a server
// before any call, and allow one on the list.
func TestGRPCTargetPolicy(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer})
	denied := grpcCollector()
	denied.Request.DeniedTargets = []string{"127.0.0.0/8"}
	c := validGRPC(t, denied)
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{}, nil); !errors.Is(err, fetch.ErrTargetRefused) {
		t.Fatalf("err=%v", err)
	}
	fetchtest.RequireRefusalTraced(t, c, server.Addr, http.MethodPost, "grpc://"+server.Addr+"/acme.queue.v1.QueueService/GetStats")
	if n := server.ReflectionStreams.Load(); n != 0 || len(server.Calls()) != 0 {
		t.Fatalf("a refused server was called: %d streams, %d calls", n, len(server.Calls()))
	}
	allowed := grpcCollector()
	allowed.Request.AllowedTargets = []string{"127.0.0.1"}
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, allowed), fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	// The connection itself is checked: a policy whose name rule let the
	// call through still refuses the address the connection was made to.
	dial := grpcPolicyDialer(mustPolicy(t, []string{"10.0.0.0/8"}, nil), server.Addr, &atomic.Pointer[fetch.TargetRefusedError]{})
	if _, err := dial(context.Background(), server.Addr); !errors.Is(err, fetch.ErrTargetRefused) {
		t.Fatalf("err=%v", err)
	}
}

func mustPolicy(t *testing.T, allowed, denied []string) *fetch.TargetPolicy {
	t.Helper()
	p, err := fetch.CompileTargetPolicy(allowed, denied)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// An OK call's status is 0.
func TestGRPCStatusOfAnAnswerIsZero(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer})
	response, err := fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, grpcCollector()), fetch.RequestOverrides{}, nil)
	if err != nil || response.Status() != 0 {
		t.Fatalf("%v %v", err, response.Status())
	}
}

// A connection the policy refuses after the check before the call passed —
// a name that resolved elsewhere by the time grpc-go dialed it — is reported
// as the refusal, not as UNAVAILABLE, and not retried.
func TestGRPCARefusedConnectionIsARefusal(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer})
	_, port, _ := net.SplitHostPort(server.Addr)
	t.Cleanup(fetch.HostLookup.Set(fetch.SystemResolveHost))
	fetch.HostLookup.Set(func(ctx context.Context, host string) ([]netip.Addr, error) {
		if host == "localhost" {
			return []netip.Addr{netip.MustParseAddr("203.0.113.1")}, nil
		}
		return fetch.SystemResolveHost(ctx, host)
	})
	c := grpcCollector()
	c.Request.DeniedTargets = []string{"127.0.0.0/8", "::1"}
	c.Request.Retry.Attempts = 2
	checked := validGRPC(t, c)
	_, err := fetch.FetchCollector(context.Background(), "localhost:"+port, checked, fetch.RequestOverrides{}, nil)
	if !errors.Is(err, fetch.ErrTargetRefused) {
		t.Fatalf("err=%v", err)
	}
	if n := server.ReflectionStreams.Load(); n != 0 {
		t.Fatalf("the refused server was called: %d streams", n)
	}
}

// The reflection question carries the call's metadata and credentials, so a
// server that authenticates every RPC answers it.
func TestGRPCReflectionCarriesTheCallsCredentials(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: statsAnswer})
	c := grpcCollector()
	c.Request.BearerToken = "s3cret"
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Metadata = map[string]string{"x-tenant": "a"} })
	checked := validGRPC(t, c)
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, checked, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	md := server.ReflectionMetadata()
	if got := md.Get("authorization"); len(got) != 1 || got[0] != "Bearer s3cret" {
		t.Fatalf("the reflection stream carried authorization %v", got)
	}
	if got := md.Get("x-tenant"); len(got) != 1 || got[0] != "a" {
		t.Fatalf("the reflection stream carried x-tenant %v", got)
	}
}

// The configuration's rules: rpc's shape, descriptors required but for the
// health service, each source's keys only with it, and the metadata, retry
// and message rules. retry.codes and accept_codes on an http
// collector are in TestTheKeysOfOtherTypesDoNotApplyToHTTP.
func TestGRPCValidation(t *testing.T) {
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.RPC = " /" + getStats + " " })
	if got := grpcRequest(validGRPC(t, c)).RPC; got != getStats {
		t.Fatalf("rpc normalized to %q", got)
	}
	for _, tc := range []struct {
		name     string
		change   func(*model.Collector)
		fragment string
	}{
		{"no rpc", func(c *model.Collector) { testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.RPC = "" }) }, "has no request.rpc"},
		{"no method", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.RPC = grpctest.Service })
		}, "is not a method"},
		{"placeholder rpc", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.RPC = "a.{{param_x}}/M" })
		}, "has a placeholder"},
		{"no descriptors", func(c *model.Collector) { testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Descriptors = "" }) }, "has no request.descriptors"},
		{"unknown source", func(c *model.Collector) { testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Descriptors = "buf" }) }, "want reflection, protoset or proto"},
		{"protoset file without protoset", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.ProtosetFile = "x.pb" })
		}, "applies only with descriptors: protoset"},
		{"proto files without proto", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.ProtoFiles = []string{"x.proto"} })
		}, "apply only with descriptors: proto"},
		{"protoset without file", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Descriptors = "protoset" })
		}, "no request.protoset_file"},
		{"proto without files", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Descriptors = "proto" })
		}, "no request.proto_files"},
		{"upper-case metadata", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Metadata = map[string]string{"X-Tenant": "a"} })
		}, "lower-case"},
		{"binary metadata", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Metadata = map[string]string{"trace-bin": "a"} })
		}, "binary metadata"},
		{"reserved metadata", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Metadata = map[string]string{"grpc-timeout": "1S"} })
		}, "reserved"},
		{"content-type metadata", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Metadata = map[string]string{"content-type": "x"} })
		}, "reserved"},
		{"control character", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Metadata = map[string]string{"x-a": "a\nb"} })
		}, "control character"},
		{"authorization twice", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Metadata = map[string]string{"authorization": "x"} })
			c.Request.BearerToken = "t"
		}, "credential keys already send it"},
		{"forwarded reserved header", func(c *model.Collector) { c.Request.ForwardHeaders = []string{"Grpc-Timeout"} }, "reserved"},
		{"unknown code", func(c *model.Collector) { c.Request.Retry.Codes = []string{"UNAVAILABLE", "BUSY"} }, `"BUSY", which is not a gRPC status code`},
		{"OK retried", func(c *model.Collector) { c.Request.Retry.Codes = []string{"OK"} }, "lists OK"},
		{"non_idempotent", func(c *model.Collector) { c.Request.Retry.NonIdempotent = true }, "retry.non_idempotent, which does not apply"},
		{"retry_after", func(c *model.Collector) { c.Request.Retry.RetryAfter = true }, `sets request.retry.retry_after, which does not apply to request.type "grpc"; a gRPC status carries no Retry-After header, and retry.backoff is the wait between its retries`},
		{"http statuses", func(c *model.Collector) { c.Request.Retry.Statuses = []string{"503"} }, `sets request.retry.statuses, which does not apply to request.type "grpc"; retry.codes says which gRPC status codes are retried`},
		{"no http status", func(c *model.Collector) { c.Request.Retry.Statuses = []string{} }, "sets request.retry.statuses, which does not apply"},
		{"negative attempts", func(c *model.Collector) { c.Request.Retry.Attempts = -1 }, "must be from 0 to 10"},
		{"not JSON", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Message = `{"queue": }` })
		}, "is not JSON"},
		{"unquoted string placeholder", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Message = `{"queue": {{param_q:orders}}}` })
		}, "is not JSON"},
		{"form filter", func(c *model.Collector) {
			testutil.EditCollectorOwn(c, func(r *GRPCConfig) { r.Message = `{"queue": "{{param_q|form}}"}` })
		}, "does not write JSON"},
		{"http key", func(c *model.Collector) { c.Request.Path = "/x" }, "request.path, which does not apply"},
		{"both credentials", func(c *model.Collector) {
			c.Request.BearerToken = "t"
			c.Request.BasicAuth = &model.BasicAuth{Username: "u", Password: "p"}
		}, "cannot configure basic and bearer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := grpcCollector()
			tc.change(&c)
			wantRefused(t, c, tc.fragment)
		})
	}

	// Codes are names, in any case.
	c = grpcCollector()
	c.Request.Retry.Codes = []string{" unavailable", "Aborted"}
	if got := validGRPC(t, c).Request.Retry.Codes; strings.Join(got, ",") != "UNAVAILABLE,ABORTED" {
		t.Fatalf("codes %v", got)
	}
	// Placeholders: a string with |json, a number with |number, each
	// JSON once it takes its default or a stand-in.
	c = grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) {
		r.Message = `{"queue": {{param_q|json}}, "limit": {{param_limit|number}}, "include_shards": {{param_shards:true|raw}}}`
	})
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Metadata = map[string]string{"x-tenant": "{{param_tenant:default}}"} })
	validGRPC(t, c)
}

// A status the collector accepts is an answer: an empty object, the code as
// the answer's status and its message in the headers, not retried; another
// status is still a failure.
func TestGRPCAcceptedCodes(t *testing.T) {
	var calls atomic.Int64
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(context.Context, string, string) (string, error) {
		calls.Add(1)
		return "", status.Error(codes.NotFound, "no such queue")
	}})
	c := grpcCollector()
	testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.AcceptCodes = []string{"not_found"} })
	c.Request.Retry.Attempts = 2
	checked := validGRPC(t, c)
	response, err := fetch.FetchCollector(context.Background(), server.Addr, checked, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.Status() != 5 || string(response.Body) != "{}" || response.Headers.Get("grpc-message") != "no such queue" || response.Headers.Get("grpc-status") != "5" {
		t.Fatalf("status %v body %s headers %v", response.Status(), response.Body, response.Headers)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("an accepted status was retried: %d calls", n)
	}
	if code, ok := fetch.GRPCStatusCode(checked, nil); !ok || code != 0 {
		t.Fatalf("%d %v", code, ok)
	}
	other := grpcCollector()
	testutil.EditCollectorOwn(&other, func(r *GRPCConfig) { r.AcceptCodes = []string{"UNAVAILABLE"} })
	if _, err := fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, other), fetch.RequestOverrides{}, nil); err == nil {
		t.Fatal("a status the collector does not accept was an answer")
	}
	// A static target's accept_codes replace the collector's.
	target := &model.StaticTarget{Name: "t", Request: model.TargetRequestConfig{AcceptCodes: []string{"not_found"}}}
	fetch.NormalizeTargetRequest(target)
	if err := fetch.CheckTargetRequest(target, validGRPC(t, other)); err != nil {
		t.Fatal(err)
	}
	if response, err := fetch.FetchCollector(context.Background(), server.Addr, validGRPC(t, other), fetch.TargetOverrides(target), nil); err != nil || response.Status() != 5 {
		t.Fatalf("a target's accept_codes: %v", err)
	}
	okTarget := &model.StaticTarget{Name: "ok", Request: model.TargetRequestConfig{AcceptCodes: []string{"OK"}}}
	if err := fetch.CheckTargetRequest(okTarget, validGRPC(t, other)); err == nil || !strings.Contains(err.Error(), "accept_codes") {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{"OK", "NOPE"} {
		refused := grpcCollector()
		testutil.EditCollectorOwn(&refused, func(r *GRPCConfig) { r.AcceptCodes = []string{bad} })
		wantRefused(t, refused, "request.accept_codes")
	}
}

// The probe parameters a grpc collector takes.
// TestGRPCProbeParametersOfOtherTypesAreRefused has those it refuses, which
// are parameters only where the build has the types they belong to.
func TestGRPCProbeParameters(t *testing.T) {
	c := validGRPC(t, grpcCollector())
	if err := fetch.CheckOverrideParams(c, url.Values{"message": {"{}"}, "timeout": {"1s"}, "retry_attempts": {"1"}, "param_q": {"x"}, "header_x": {"y"}}); err != nil {
		t.Fatal(err)
	}
	overrides, err := fetch.ParseRequestOverrides(url.Values{"message": {`{"queue": "a"}`}})
	if err != nil || overrides.Message == nil || *overrides.Message != `{"queue": "a"}` {
		t.Fatalf("%+v %v", overrides, err)
	}
}

// A call's span tells its status code as OpenTelemetry's conventions have
// it, rpc.grpc.status_code, a number: 0 for OK and 5 for NOT_FOUND; never
// the status message, which is the server's text. It tells the service and
// the method called, which it is named after.
func TestAGRPCCallsSpanTellsItsStatusCode(t *testing.T) {
	server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(_ context.Context, _, request string) (string, error) {
		if strings.Contains(request, "missing") {
			return "", status.Error(codes.NotFound, "no such queue secret-queue-name")
		}
		return statsAnswer(context.Background(), "", request)
	}})
	for queue, want := range map[string]string{"orders": "0", "missing": "5"} {
		c := grpcCollector()
		testutil.EditCollectorOwn(&c, func(r *GRPCConfig) { r.Message = `{"queue": "` + queue + `"}` })
		ctx, trace := fetch.WithSpanTrace(context.Background())
		_, _ = fetch.FetchCollector(ctx, server.Addr, validGRPC(t, c), fetch.RequestOverrides{}, nil)
		requests := trace.Requests()
		fetchtest.RequireFacts(t, queue, fetchtest.FactsOf(t, requests[len(requests)-1]), map[string]string{"rpc.grpc.status_code": want,
			"rpc.system": "grpc", "rpc.service": "acme.queue.v1.QueueService", "rpc.method": "GetStats"})
	}
}

// A call whose method the reflection service did not tell, as when no
// server answers, is a request not sent of the trace, each attempt's, with
// why: a debug run's timeline and an exported trace showed nothing.
func TestACallNotSentIsTraced(t *testing.T) {
	addr := testutil.FreeTCPAddress(t)
	c := grpcCollector()
	c.Request.Retry = model.RetryConfig{Attempts: 1, Backoff: model.Duration(time.Millisecond)}
	ctx, trace := fetch.WithRequestTrace(context.Background())
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, addr, validGRPC(t, c), fetch.RequestOverrides{}, nil); err == nil {
		t.Fatal("a call to no server was answered")
	}
	requests := trace.Requests()
	if len(requests) != 2 {
		t.Fatalf("traced %d requests, want each attempt's", len(requests))
	}
	for i, r := range requests {
		facts := fetchtest.FactsOf(t, r)
		if r.Method != http.MethodPost || r.URL != "grpc://"+addr+"/"+getStats || !r.Failed || r.Attempt != i || !strings.Contains(r.Outcome, "reflection") || facts["rpc.method"] != "GetStats" {
			t.Errorf("attempt %d traced as %s %s failed=%t attempt=%d %q %v", i, r.Method, r.URL, r.Failed, r.Attempt, r.Outcome, facts)
		}
	}
}
