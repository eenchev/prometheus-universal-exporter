//go:build !select_request_types || request_type_http

package allocator

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Members that push over OTLP under one identity are told of each other and
// shown on the page, while they are live; one of another identity, one that
// pushes nothing and one that says something else are not among them, and
// nothing of it is logged.
func TestExportersOfOneOTLPIdentityAreShown(t *testing.T) {
	clock := newFakeClock()
	logs := testutil.CaptureLogs(t)
	a := New(nil, Options{Settle: time.Second, Clock: clock, Logger: slog.Default()})
	send := func(member, identity string) *allocapi.OTLPShared {
		t.Helper()
		reply, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: member + ":9115", OTLPIdentity: identity}))
		if err != nil {
			t.Fatal(err)
		}
		return reply.OTLPShared
	}
	page := func() string {
		rec := httptest.NewRecorder()
		a.serveStatusPage(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		return rec.Body.String()
	}
	one, other := strings.Repeat("1", model.OTLPIdentityLength), strings.Repeat("a", model.OTLPIdentityLength)
	send("alone", other)
	send("off", "")
	send("off-too", "")
	send("odd", "<b>")
	send("odd-too", "<b>")
	if got := send("r1", one); got != nil || a.Status().Members.OTLPShared != nil || strings.Contains(page(), "members-otlp-shared") {
		t.Fatalf("an exporter alone under its identity is told of %+v", got)
	}
	for _, name := range []string{"r2", "r3", "r4", "r5", "r6", "r7"} {
		send(name, one)
	}
	if got := send("r1", one); got == nil || got.Others != 6 || !slices.Equal(got.Names, []string{"r2", "r3", "r4"}) {
		t.Errorf("r1 is told of %+v, want six others, the first three by name", got)
	}
	if got := a.Status().Members.OTLPShared; !reflect.DeepEqual(got, [][]string{{"r1", "r2", "r3", "r4", "r5", "r6", "r7"}}) {
		t.Errorf("the status has %v", got)
	}
	if body := page(); !strings.Contains(body, `<span class="sharer">r3</span> and 4 more. The backend`) || strings.Contains(body, `<span class="sharer">r4</span>`) {
		t.Errorf("the page does not name the first three and count the others")
	}
	// Those that stop heartbeating are not live after the member TTL.
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("r1", one)
	}
	if got := send("r1", one); got != nil || a.Status().Members.OTLPShared != nil {
		t.Errorf("r1 is still told of %+v", got)
	}
	if strings.Contains(strings.ToLower(logs.String()), "otlp") {
		t.Errorf("it is logged, not only shown:\n%s", logs)
	}
}

// Two allocator instances whose self-metrics file gives both one
// service.instance.id are shown on both pages; instances that take their own
// are not.
func TestAllocatorInstancesOfOneOTLPIdentityAreShown(t *testing.T) {
	instances := func(attributes map[string]string) (x, y *peerInstance) {
		p := peerInputs(t, newSDServer(t))
		var list []*peerInstance
		for range 2 {
			c := newPeerInstance(t, p, nil)
			c.a.otlpIdentity = OTLPResource(model.OTLPConfig{Enabled: true, Endpoint: "http://otel:4318", ServiceName: DefaultOTLPServiceName, ResourceAttributes: attributes}, c.a.id).Identity()
			list = append(list, c)
		}
		usePeers(list...)
		for _, c := range list {
			c.a.peers.round(context.Background())
		}
		return list[0], list[1]
	}
	x, y := instances(map[string]string{"service.instance.id": "allocator"})
	for _, c := range []*peerInstance{x, y} {
		want := []string{x.addr.String(), y.addr.String()}
		slices.Sort(want)
		if got := c.a.Status().Peers.OTLPShared; !reflect.DeepEqual(got, [][]string{want}) {
			t.Errorf("%s shows %v, want %v", c.addr, got, want)
		}
		rec := httptest.NewRecorder()
		c.a.serveStatusPage(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if !strings.Contains(rec.Body.String(), `id="peers-otlp-shared"`) {
			t.Errorf("the page of %s lacks the notice", c.addr)
		}
	}
	if x, _ := instances(nil); x.a.Status().Peers.OTLPShared != nil {
		t.Errorf("instances of their own service.instance.id are shown as one: %v", x.a.Status().Peers.OTLPShared)
	}
}

// New takes the identity from the self-metrics file's otlp block.
func TestTheAllocatorsOTLPIdentityIsThatOfItsSelfMetrics(t *testing.T) {
	var cfg SelfMetricsConfig
	if a := New(nil, Options{SelfMetrics: cfg}); a.otlpIdentity != "" {
		t.Errorf("an allocator that pushes nothing has the identity %q", a.otlpIdentity)
	}
	cfg.OTLP = model.OTLPConfig{Enabled: true, Endpoint: "http://otel:4318"}
	if a, b := New(nil, Options{SelfMetrics: cfg}), New(nil, Options{SelfMetrics: cfg}); a.otlpIdentity == "" || a.otlpIdentity == b.otlpIdentity {
		t.Errorf("two allocators have the identities %q and %q, want one each", a.otlpIdentity, b.otlpIdentity)
	}
}
