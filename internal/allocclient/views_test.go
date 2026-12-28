package allocclient

import (
	"context"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// The views are posted to an instance that asks for them, only the parts it
// does not have, compressed, and not at all when it has them all.
func TestTheViewsArePostedWhenAskedAndOnlyWhatChanged(t *testing.T) {
	a := newFakeAllocator(t)
	parts := map[string]any{"chains": map[string]int{"a": 1}, "gcp/types": map[string]int{"b": 1}}
	c := newTestClient(t, a, t.TempDir(), func(o *Options) {
		o.Generation = "g1"
		o.Views = func() map[string]any { return parts }
	})
	c.manager.inForce = "g1"
	beat := func(held map[string]string) *allocapi.Views {
		t.Helper()
		a.mu.Lock()
		a.held = held
		a.mu.Unlock()
		if !c.heartbeatOne(context.Background(), "127.0.0.1") {
			t.Fatal("no heartbeat was sent")
		}
		select {
		case v := <-a.views:
			return &v
		default:
			return nil
		}
	}
	if v := beat(nil); v != nil {
		t.Fatalf("an instance that did not ask was posted %+v", v)
	}
	all := beat(map[string]string{})
	if all == nil || all.Member != "pod-0" || all.Instance == "" || all.Sequence != 2 || len(all.Parts) != 2 {
		t.Fatalf("the first post is %+v", all)
	}
	var got map[string]int
	if err := allocapi.UnpackPart(all.Parts["chains"].Data, &got); err != nil || got["a"] != 1 {
		t.Fatalf("the part is %v, %v", got, err)
	}
	held := map[string]string{"chains": all.Parts["chains"].Digest, "gcp/types": all.Parts["gcp/types"].Digest}
	if v := beat(held); v != nil {
		t.Fatalf("nothing changed, and %+v was posted", v)
	}
	parts["chains"] = map[string]int{"a": 2}
	if v := beat(held); v == nil || v.Parts["chains"].Data == nil || v.Parts["gcp/types"].Data != nil || v.Parts["gcp/types"].Digest != held["gcp/types"] {
		t.Fatalf("one part changed, and %+v was posted", v)
	}
	// A part that is gone is told by a post without it.
	delete(parts, "gcp/types")
	held["chains"] = beat(held).Parts["chains"].Digest
	if v := beat(held); v == nil || len(v.Parts) != 1 || v.Parts["chains"].Data != nil {
		t.Fatalf("a part went, and %+v was posted", v)
	}
	if n := c.Status().SyncErrors[StageViews]; n != 0 {
		t.Errorf("%d posts failed", n)
	}
}
