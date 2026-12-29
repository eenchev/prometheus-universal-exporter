package fetch

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The check of a static target file against the configuration read the
// yaml keys of a target's request block from the struct tags for every
// target (setKeys), and found the placeholders of a collector's request for
// every target that names it, twice (CheckRequestParams). The keys are now
// read once for a type, and the placeholders once for a check of the
// parameters, or once for a collector in the check of a whole file
// (RequestParamsCheck). The two as they were are kept here, and the tests
// below hold the present ones to them.

// A RequestParamsCheck finds the placeholders of each collector once,
// however many checks it makes against it and whatever parts of the request
// each replaces; CheckRequestParams finds them once for each check, where it
// found them twice. And the yaml keys of a static target's request block are
// read from its type at most once, however many targets' blocks are
// checked, where they were read for each.
func TestThePlaceholdersOfACollectorAndTheKeysOfARequestBlockAreFoundOnceForManyTargets(t *testing.T) {
	collectors := []model.Collector{labelCollector(nil), labelCollector(nil), labelCollector(nil)}
	collectors[0].Request.Path = "/tenants/{{param_tenant}}/status"
	// A body is an http collector's own key.
	collectors[1].Request.Type = RequestTypeHTTP
	setOwnKey(&collectors[1], "body", `{"t": {{param_tenant|json}}}`)
	collectors[2].Request.Headers = map[string]string{"X-Tenant": "{{param_tenant:acme}}"}
	body := "{}"
	var parsed, read atomic.Int64
	countParsed, countRead := func() { parsed.Add(1) }, func() { read.Add(1) }
	placeholdersParsedHook.Set(countParsed)
	yamlKeysReadHook.Set(countRead)
	t.Cleanup(func() {
		placeholdersParsedHook.Set(func() {})
		yamlKeysReadHook.Set(func() {})
	})
	var check RequestParamsCheck
	const targets = 1000
	for i := range targets {
		overrides := RequestOverrides{Params: map[string]string{"param_tenant": fmt.Sprint("tenant-", i)}}
		if i%2 == 0 {
			overrides.PathSet, overrides.Path, overrides.Body = true, "/own", &body
		}
		c := &collectors[i%len(collectors)]
		if _, err := check.CheckRequestParams(c, overrides); err != nil && !errors.As(err, new(*MissingParamError)) {
			t.Fatal(err)
		}
	}
	if got := parsed.Load(); got != int64(len(collectors)) {
		t.Errorf("the placeholders were found %d times for %d checks of %d collectors, want once for each collector", got, targets, len(collectors))
	}
	parsed.Store(0)
	for i := range targets {
		_, _ = CheckRequestParams(&collectors[0], RequestOverrides{Params: map[string]string{"param_tenant": "acme"}})
		if got := parsed.Load(); got != int64(i+1) {
			t.Fatalf("the placeholders were found %d times for %d checks, want once for each", got, i+1)
		}
	}

	// A collector of a request type the build carries, whichever, since
	// the keys are read only for one of those.
	typed := labelCollector(nil)
	typed.Request.Type = slices.Sorted(maps.Keys(RequestTypes))[0]
	target := model.StaticTarget{Name: "t", Collector: typed.Name}
	target.Request.Timeout = model.Duration(time.Second)
	for range targets {
		if err := CheckTargetRequest(&target, &typed); err != nil {
			t.Fatal(err)
		}
	}
	if got := read.Load(); got > 1 {
		t.Errorf("the keys of a target's request block were read %d times for %d targets, want once at most", got, targets)
	}
}
