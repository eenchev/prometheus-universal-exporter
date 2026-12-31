package gcpmonitoring

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A scrape that waits for a listing another one makes waits no longer than
// its own deadline.
func TestAWaitForAListingEndsAtTheScrapesDeadline(t *testing.T) {
	freshState(t)
	key := listingKey{name: "projects/prod-a", prefix: "compute.googleapis.com/"}
	asked, answer, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := keptListing(context.Background(), key, time.Hour, func() (*listing, error) {
			close(asked)
			<-answer
			return &listing{types: []descriptor{{Type: "compute.googleapis.com/a"}}}, nil
		})
		done <- err
	}()
	<-asked
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := keptListing(ctx, key, time.Hour, func() (*listing, error) {
		t.Error("the second scrape listed as well")
		return nil, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || !fatal(err) || !strings.Contains(err.Error(), "waiting for the listing") {
		t.Errorf("the wait ended with %v", err)
	}
	close(answer)
	if err := <-done; err != nil {
		t.Error(err)
	}
	if l, err := keptListing(context.Background(), key, time.Hour, nil); err != nil || len(l.types) != 1 {
		t.Errorf("the listing kept: %+v, %v", l, err)
	}
}

// A listing nobody has read for a day after it expired is dropped, and the
// listings kept never pass their bound, those that expire first going.
func TestListingsNobodyReadsAreDropped(t *testing.T) {
	freshState(t)
	before := maxListings.Get()
	maxListings.Set(2)
	t.Cleanup(func() { maxListings.Set(before) })
	list := func(prefix string, at time.Time, ttl time.Duration) {
		t.Helper()
		listingsNow.Set(func() time.Time { return at })
		if _, err := keptListing(context.Background(), listingKey{prefix: prefix}, ttl, func() (*listing, error) { return &listing{}, nil }); err != nil {
			t.Fatal(err)
		}
	}
	kept := func() string {
		listings.mu.Lock()
		defer listings.mu.Unlock()
		if len(listings.locks) != len(listings.kept) {
			t.Errorf("%d locks of %d listings", len(listings.locks), len(listings.kept))
		}
		var out []string
		for _, p := range []string{"a", "b", "c", "d"} {
			if listings.kept[listingKey{prefix: p}] != nil {
				out = append(out, p)
			}
		}
		return strings.Join(out, "")
	}
	list("a", now, time.Hour)
	list("b", now, 48*time.Hour)
	list("c", now, 72*time.Hour)
	if got := kept(); got != "bc" {
		t.Errorf("past the bound: %s, want bc", got)
	}
	list("b", now.Add(48*time.Hour), time.Hour)
	list("d", now.Add(48*time.Hour+25*time.Hour+time.Minute), time.Hour)
	if got := kept(); got != "cd" {
		t.Errorf("a day after b expired: %s, want cd", got)
	}
}

// A user label whose name holds a - or a / is grouped by in quotes, as Cloud
// Monitoring needs, and written plain in the configuration and the answer.
func TestAUserLabelOfSpecialCharactersIsGroupedByInQuotes(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Series[0].JSON["metadata"] = map[string]any{"userLabels": map[string]any{"k8s-app": "web", "app.kubernetes.io/name": "shop", "team": "core"}}
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Type: "compute.googleapis.com/instance/cpu/utilization", Aggregation: &Aggregation{
			Aligner: "ALIGN_MEAN", Reducer: "REDUCE_MEAN",
			GroupBy: []string{"metadata.user_labels.k8s-app", "metadata.user_labels.app.kubernetes.io/name", "metadata.user_labels.team"},
		}}}
		r.MetadataLabels = []string{"user.k8s-app", "user.app.kubernetes.io/name", "user.team"}
	})
	doc := scrapeDoc(t, c, "projects/prod-a", nil)
	if len(doc.Series) != 1 {
		t.Fatalf("%+v", doc)
	}
	if got := doc.Series[0].MetadataLabels; got["user_k8s-app"] != "web" || got["user_app.kubernetes.io/name"] != "shop" || got["user_team"] != "core" {
		t.Errorf("metadata labels %v", got)
	}
	calls := api.Calls()
	if got := strings.Join(calls[len(calls)-1].Query["aggregation.groupByFields"], " "); got != `metadata.user_labels."k8s-app" metadata.user_labels."app.kubernetes.io/name" metadata.user_labels.team` {
		t.Errorf("groupByFields %s", got)
	}
	if text, _ := exposition(doc.Series, false); !strings.Contains(string(text), `metadata_user_app_kubernetes_io_name="shop"`) || !strings.Contains(string(text), `metadata_user_k8s_app="web"`) {
		t.Errorf("the text:\n%s", text)
	}
}
