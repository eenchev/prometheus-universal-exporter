//go:build !select_request_types || request_type_http

package allocator

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The owners endpoint names, for one collector, each static target and the
// member that scrapes it, with the address the member advertises, as the
// members' bundles share them; it gives no target's address. It answers 503
// before the first member list and 400 without a collector, and needs the
// token, as the bundles do.
func TestTheOwnersEndpointNamesEachTargetsMember(t *testing.T) {
	var static strings.Builder
	static.WriteString("interval: 30s\ntargets:\n")
	for i := range 12 {
		fmt.Fprintf(&static, "  - name: t%02d\n    collector: demo\n    target: \"https://scraper:hunter2@t%02d.example/metrics\"\n", i, i)
	}
	p := writeInputs(t, testConfig, static.String(), "")
	clock := newFakeClock()
	a := New(mustLoad(t, p), Options{Settle: 15 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	h := a.Handler("tok")
	bearer := "Bearer tok"
	if rec := ask(h, allocapi.OwnersPath+"?collector=demo", bearer); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("before the first member list the owners answered %d: %s", rec.Code, rec.Body)
	}
	beat(t, a, "r1", "r2")
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2")
	if rec := ask(h, allocapi.OwnersPath+"?collector=demo", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("without the token the owners answered %d", rec.Code)
	}
	if rec := ask(h, allocapi.OwnersPath, bearer); rec.Code != http.StatusBadRequest {
		t.Errorf("without a collector the owners answered %d", rec.Code)
	}
	rec := ask(h, allocapi.OwnersPath+"?collector=demo", bearer)
	if rec.Code != http.StatusOK {
		t.Fatalf("the owners answered %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "example") {
		t.Errorf("the owners give a target's address: %s", rec.Body)
	}
	var owners allocapi.Owners
	if err := json.Unmarshal(rec.Body.Bytes(), &owners); err != nil {
		t.Fatal(err)
	}
	if owners.Collector != "demo" || len(owners.Targets) != 12 {
		t.Fatalf("the owners are %+v", owners)
	}
	held := map[string]string{}
	for _, member := range []string{"r1", "r2"} {
		for _, name := range bundleTargetNames(t, a, member) {
			held[name] = member
		}
	}
	seen := map[string]bool{}
	for i, o := range owners.Targets {
		if want := fmt.Sprintf("t%02d", i); o.Name != want {
			t.Errorf("target %d is %q, want %q, in name order", i, o.Name, want)
		}
		if o.Member != held[o.Name] || o.Address != advertiseOf(o.Member) {
			t.Errorf("%s is owned by %q at %q; its bundle is %q's", o.Name, o.Member, o.Address, held[o.Name])
		}
		seen[o.Member] = true
	}
	if !seen["r1"] || !seen["r2"] {
		t.Errorf("the targets are not shared between both members: %+v", owners.Targets)
	}
	if rec := ask(h, allocapi.OwnersPath+"?collector=other", bearer); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"targets":[]`) {
		t.Errorf("a collector without static targets answered %d: %s", rec.Code, rec.Body)
	}
}

// bundleTargetNames are the names of the static targets in member's bundle.
func bundleTargetNames(t *testing.T, a *Allocator, member string) []string {
	t.Helper()
	b := a.Bundle(member)
	if b == nil {
		t.Fatalf("no bundle for %s", member)
	}
	var names []string
	for line := range strings.SplitSeq(b.Files[allocapi.StaticTargetsFile], "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "- name: "); ok {
			names = append(names, strings.Trim(name, `"`))
		}
	}
	return names
}
