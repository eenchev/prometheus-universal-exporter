//go:build request_type_gcpmonitoring

package allocator

import (
	"context"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
)

// A gcp_projects source lists the active projects under its parents, every
// page, with a token, as targets projects/<ID> with their meta labels and
// the labels mapped from them; a source with more than max_targets fails.
func TestAGCPProjectsSourceListsTheProjectsUnderItsParents(t *testing.T) {
	api := gcpmonitoringtest.Start(t)
	t.Cleanup(func() { fetch.ForgetSharedGCPTokens(discovery.GCPReadOnlyScope, func(string) bool { return false }) })
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Projects = []map[string]any{
			{"name": "projects/101", "parent": "folders/10", "projectId": "prod-a", "state": "ACTIVE", "displayName": "Prod A", "labels": map[string]any{"env": "prod", "cost-center": "eu"}},
			{"name": "projects/102", "parent": "folders/10", "projectId": "prod-b", "state": "ACTIVE"},
			{"name": "projects/103", "parent": "folders/10", "projectId": "gone", "state": "DELETE_REQUESTED"},
			{"name": "projects/201", "parent": "folders/20", "projectId": "other", "state": "ACTIVE"},
		}
	})
	list := []DiscoveryConfig{{DiscoverySource: model.DiscoverySource{Name: "eu", GCPProjects: &GCPProjectsConfig{Parents: []string{"folders/10"}, APIURL: api.URL}, Labels: map[string]string{"env": "__meta_gcp_project_label_env"}}}}
	if err := checkDiscovery(list, "/", 0); err != nil {
		t.Fatal(err)
	}
	d := &list[0]
	if d.refresh() != DefaultGCPProjectsRefresh {
		t.Errorf("refresh %s, want %s", d.refresh(), DefaultGCPProjectsRefresh)
	}
	found, err := discovery.RefreshGCPProjects(context.Background(), d.GCPProjects, d.Labels, 10, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || found[0].Address != "projects/prod-a" || found[1].Address != "projects/prod-b" {
		t.Fatalf("found %+v", found)
	}
	for key, want := range map[string]string{
		"__meta_gcp_project_id": "prod-a", "__meta_gcp_project_number": "101", "__meta_gcp_project_parent": "folders/10",
		"__meta_gcp_project_display_name": "Prod A", "__meta_gcp_project_label_cost_center": "eu", "env": "prod",
	} {
		if got := found[0].Labels[key]; got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
	var searched string
	for _, call := range api.Calls() {
		if call.Path == "/v3/projects:search" {
			searched = call.Query.Get("query")
			if !strings.HasPrefix(call.Header.Get("Authorization"), "Bearer token-") {
				t.Errorf("searched with %q", call.Header.Get("Authorization"))
			}
		}
	}
	if searched != "(parent:folders/10) AND state:ACTIVE" {
		t.Errorf("query %q", searched)
	}
	if _, err := discovery.RefreshGCPProjects(context.Background(), d.GCPProjects, nil, 1, time.Second); err == nil || !strings.Contains(err.Error(), "more than the 1 projects max_targets allows") {
		t.Errorf("err=%v, want the limit", err)
	}
}

// A gcp_projects source's settings are checked when its file loads.
func TestAGCPProjectsSourceIsChecked(t *testing.T) {
	for _, tc := range []struct {
		g    GCPProjectsConfig
		want string
	}{
		{GCPProjectsConfig{Parents: []string{"projects/1"}}, "is no folder or organization"},
		{GCPProjectsConfig{Parents: []string{"folders/1", "folders/1"}}, "lists folders/1 twice"},
		{GCPProjectsConfig{Query: "a\nb"}, "control character"},
		{GCPProjectsConfig{APIURL: "ftp://x"}, "absolute http or https URL"},
		{GCPProjectsConfig{APIURL: "https://x/?alt=json"}, "without credentials, query or fragment"},
		{GCPProjectsConfig{APIURL: "https://u:p@x"}, "without credentials, query or fragment"},
	} {
		g := tc.g
		if err := checkDiscovery([]DiscoveryConfig{{DiscoverySource: model.DiscoverySource{GCPProjects: &g}}}, "/", 0); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.g, err, tc.want)
		}
	}
}

// Of two project labels one sanitized name stands for, the same one is the
// label at every refresh: the later in the labels' order.
func TestTwoProjectLabelsOfOneNameGiveTheSameLabelEachRefresh(t *testing.T) {
	api := gcpmonitoringtest.Start(t)
	t.Cleanup(func() { fetch.ForgetSharedGCPTokens(discovery.GCPReadOnlyScope, func(string) bool { return false }) })
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Projects = []map[string]any{{"name": "projects/101", "parent": "folders/10", "projectId": "prod-a", "state": "ACTIVE", "labels": map[string]any{"cost-center": "dash", "cost_center": "underscore", "cost.center": "dot"}}}
	})
	g := &GCPProjectsConfig{APIURL: api.URL}
	for range 20 {
		found, err := discovery.RefreshGCPProjects(context.Background(), g, nil, 10, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if got := found[0].Labels["__meta_gcp_project_label_cost_center"]; got != "underscore" {
			t.Fatalf("the label is %q, want underscore's, the last in order", got)
		}
	}
}

// A gcp_shards source's settings are checked when its file loads.
func TestAGCPShardsSourceIsChecked(t *testing.T) {
	for _, tc := range []struct {
		g    GCPShardsConfig
		want string
	}{
		{GCPShardsConfig{Shards: 2}, "targets must not be empty"},
		{GCPShardsConfig{Targets: []string{"projects/eu-monitoring"}}, "shards is 0; want 1 to 1000"},
		{GCPShardsConfig{Targets: []string{"projects/eu-monitoring"}, Shards: 1001}, "want 1 to 1000"},
		{GCPShardsConfig{Targets: []string{"eu-monitoring"}, Shards: 2}, "is no project, folder or organization"},
		{GCPShardsConfig{Targets: []string{"folders/1", "folders/1"}, Shards: 2}, "lists folders/1 twice"},
		{GCPShardsConfig{Targets: []string{"example.com:old-project", "projects/123"}, Shards: 2}, "is no project"},
		{GCPShardsConfig{Targets: []string{"projects/example.com:old-project", "projects/123", "organizations/4"}, Shards: 2}, ""},
	} {
		g := tc.g
		err := checkDiscovery([]DiscoveryConfig{{DiscoverySource: model.DiscoverySource{GCPShards: &g}}}, "/", 0)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v, want %q", tc.g, err, tc.want)
		}
	}
}
