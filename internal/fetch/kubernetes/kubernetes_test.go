package kubernetes

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/kubetest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// kubeAPI is a stand-in API server the exporter's pod reaches as its own
// cluster's, with the service account directory the server wrote.
func kubeAPI(t *testing.T) *kubetest.Server {
	t.Helper()
	s := kubetest.New(t)
	s.InCluster(t)
	old := kubernetesServiceAccountDir.Get()
	kubernetesServiceAccountDir.Set(s.Dir)
	t.Cleanup(func() { kubernetesServiceAccountDir.Set(old) })
	return s
}

// deployments are n Deployments of namespace, each with managed fields.
func deployments(namespace string, n int) []map[string]any {
	out := make([]map[string]any, n)
	for i := range out {
		out[i] = map[string]any{
			"metadata": map[string]any{
				"name": fmt.Sprintf("app-%03d", i), "namespace": namespace, "labels": map[string]string{"app": "shop"},
				"managedFields": []map[string]any{{"manager": "kubectl", "operation": "Update", "fieldsV1": map[string]any{"f:spec": map[string]any{}}}},
			},
			"spec":   map[string]any{"replicas": 3},
			"status": map[string]any{"replicas": 3, "availableReplicas": i % 4},
		}
	}
	return out
}

// kubernetesCollector is a validated kubernetes collector of resource in
// group.
func kubernetesCollector(t *testing.T, group, resource string, edit ...func(*model.Collector)) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "kube", Request: model.RequestConfig{Type: fetch.RequestTypeKubernetes, Own: KubernetesConfig{Group: group, Resource: resource}}}
	for _, e := range edit {
		e(c)
	}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// listDoc is a scrape of c, and its document.
func listDoc(t *testing.T, c *model.Collector) (kubernetesDocument, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, "", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return kubernetesDocument{}, err
	}
	if resp.Headers.Get("Content-Type") != "application/json" || !resp.NoStatus {
		t.Errorf("response %+v", resp)
	}
	var doc kubernetesDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v\n%s", err, resp.Body)
	}
	return doc, nil
}

// itemNames are the namespace/name of each object of doc.
func itemNames(t *testing.T, doc kubernetesDocument) []string {
	t.Helper()
	var out []string
	for _, raw := range doc.Items {
		var item struct {
			Metadata struct{ Name, Namespace string } `json:"metadata"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		out = append(out, item.Metadata.Namespace+"/"+item.Metadata.Name)
	}
	return out
}

// A kubernetes collector lists its resource in the exporter's own
// namespace, from the service account's namespace file, a page of 100 at a
// time with the continue token of each, with the service account's token
// and its selectors, and answers every object as a JSON document: the
// objects' kind and apiVersion, their count and the objects, each without
// its managed fields and otherwise as the API server sent it.
func TestAKubernetesCollectorListsEveryPageAsADocument(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/apis/apps/v1/namespaces/monitoring/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("monitoring", 250)})
	c := kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.LabelSelector, r.FieldSelector = "app=shop", "metadata.name!=other" })
	})
	doc, err := listDoc(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Kind != "Deployment" || doc.APIVersion != "apps/v1" || doc.Count != 250 || len(doc.Items) != 250 {
		t.Fatalf("kind %q, api_version %q, count %d, %d items", doc.Kind, doc.APIVersion, doc.Count, len(doc.Items))
	}
	names := itemNames(t, doc)
	if names[0] != "monitoring/app-000" || names[249] != "monitoring/app-249" || !slices.IsSorted(names) {
		t.Errorf("listed %v ... %v", names[:2], names[248:])
	}
	for _, raw := range doc.Items {
		if strings.Contains(string(raw), "managedFields") || !strings.Contains(string(raw), `"availableReplicas"`) || !strings.Contains(string(raw), `"labels":{"app":"shop"}`) {
			t.Fatalf("an object is %s", raw)
		}
	}
	requests := s.Requests()
	if len(requests) != 3 {
		t.Fatalf("%d requests, want one per page of 100", len(requests))
	}
	for i, r := range requests {
		want := []string{"", "100", "200"}[i]
		if r.Query.Get("continue") != want || r.Query.Get("limit") != "100" || r.Query.Get("labelSelector") != "app=shop" || r.Query.Get("fieldSelector") != "metadata.name!=other" || r.Authorization != "Bearer token-1" {
			t.Errorf("request %d: %+v", i, r)
		}
	}
}

// Listed namespaces are listed each at its own path, in the order named;
// all_namespaces lists the resource across the cluster, which is how a
// cluster-scoped resource is listed; the core group's paths are under
// /api, and an empty listing is a document of no objects.
func TestAKubernetesCollectorListsTheNamespacesItNames(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/apis/apps/v1/namespaces/shop/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("shop", 2)})
	s.Serve("/apis/apps/v1/namespaces/billing/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("billing", 1)})
	s.Serve("/apis/apps/v1/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: append(deployments("billing", 1), deployments("shop", 1)...)})
	s.Serve("/api/v1/nodes", kubetest.List{Kind: "NodeList", APIVersion: "v1", Items: []map[string]any{{"metadata": map[string]any{"name": "node-1"}}}})
	s.Serve("/api/v1/namespaces/monitoring/pods", kubetest.List{Kind: "PodList", APIVersion: "v1"})

	doc, err := listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.Namespaces = []string{"shop", "billing"} })
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := itemNames(t, doc); !slices.Equal(got, []string{"shop/app-000", "shop/app-001", "billing/app-000"}) || doc.Count != 3 {
		t.Errorf("listed %v", got)
	}
	doc, err = listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.AllNamespaces = true })
	}))
	if err != nil || doc.Count != 2 {
		t.Errorf("every namespace: %+v, %v", doc, err)
	}
	doc, err = listDoc(t, kubernetesCollector(t, "", "nodes", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.AllNamespaces = true })
	}))
	if err != nil || doc.Kind != "Node" || doc.APIVersion != "v1" || !slices.Equal(itemNames(t, doc), []string{"/node-1"}) {
		t.Errorf("nodes: %+v, %v", doc, err)
	}
	doc, err = listDoc(t, kubernetesCollector(t, "", "pods"))
	if err != nil || doc.Kind != "Pod" || doc.Count != 0 || doc.Items == nil {
		t.Errorf("no pods: %+v, %v", doc, err)
	}
	var paths []string
	for _, r := range s.Requests() {
		paths = append(paths, r.Path)
	}
	// The two namespaces are listed at once, in either order.
	slices.Sort(paths[:2])
	want := []string{"/apis/apps/v1/namespaces/billing/deployments", "/apis/apps/v1/namespaces/shop/deployments", "/apis/apps/v1/deployments", "/api/v1/nodes", "/api/v1/namespaces/monitoring/pods"}
	if !slices.Equal(paths, want) {
		t.Errorf("asked %v, want %v", paths, want)
	}
}

// The token is read again at every scrape, so a rotated one is sent.
func TestAKubernetesCollectorReadsTheTokenAgain(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/api/v1/namespaces/monitoring/pods", kubetest.List{Kind: "PodList", APIVersion: "v1"})
	c := kubernetesCollector(t, "", "pods")
	if _, err := listDoc(t, c); err != nil {
		t.Fatal(err)
	}
	s.Write(t, "token", "token-2\n")
	if _, err := listDoc(t, c); err != nil {
		t.Fatal(err)
	}
	requests := s.Requests()
	if requests[0].Authorization != "Bearer token-1" || requests[1].Authorization != "Bearer token-2" {
		t.Errorf("sent %q, then %q", requests[0].Authorization, requests[1].Authorization)
	}
}

// A listing of more objects than max_objects, 10000 when left out, fails
// the scrape as a limit; so does an object larger than the response limit
// alone and objects that come to more than it, managed fields not counted.
func TestAKubernetesListingIsBounded(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/apis/apps/v1/namespaces/monitoring/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("monitoring", 30)})
	if got := kubernetesMaxObjects(kubernetesCollector(t, "apps", "deployments")); got != 10000 {
		t.Errorf("max_objects left out is %d", got)
	}
	_, err := listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.MaxObjects = 29 })
	}))
	if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "more than the 29 objects request.max_objects allows") {
		t.Errorf("30 objects over a bound of 29: %v", err)
	}
	if _, err := listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.MaxObjects = 30 })
	})); err != nil {
		t.Errorf("30 objects at a bound of 30: %v", err)
	}
	// A page of one object over the limit cannot be made smaller.
	huge := deployments("big", 1)
	huge[0]["spec"] = map[string]any{"replicas": 3, "note": strings.Repeat("x", 5000)}
	s.Serve("/apis/apps/v1/namespaces/big/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: huge})
	_, err = listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		c.Limits.MaxResponseBytes = 5000
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.Namespaces = []string{"big"} })
	}))
	if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "a page of a single one of the deployments, the least a listing can ask for, is larger than 5000 bytes, the response limit") {
		t.Errorf("an object over the limit: %v", err)
	}
	// A page of 20 is about 4.5 kB, and the objects of two such pages come
	// to about 5.6 kB without their managed fields and 9 kB with them.
	s.Serve("/apis/apps/v1/namespaces/a/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("a", 20)})
	s.Serve("/apis/apps/v1/namespaces/b/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("b", 20)})
	_, err = listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		c.Limits.MaxResponseBytes = 5000
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.Namespaces = []string{"a", "b"} })
	}))
	if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "come to more than the response limit, 5000 bytes") {
		t.Errorf("two pages under the limit whose objects come to more: %v", err)
	}
	if _, err := listDoc(t, kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		c.Limits.MaxResponseBytes = 6000
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.Namespaces = []string{"a", "b"} })
	})); err != nil {
		t.Errorf("two pages whose objects come to less than the limit without their managed fields: %v", err)
	}
}

// A page over the response limit is asked for again with half the limit,
// and the rest of the listing keeps it: 30 Deployments, about 7 kB with
// their managed fields and 4.5 kB without, are listed under a limit of
// 5000 bytes in pages of 12 after pages of 100, 50 and 25 were refused,
// each object counted once, and a debug probe's trace shows every request
// with its limit and why a refused page was asked for again.
func TestAKubernetesPageOverTheLimitIsAskedForAgainSmaller(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/apis/apps/v1/namespaces/monitoring/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("monitoring", 30)})
	c := kubernetesCollector(t, "apps", "deployments", func(c *model.Collector) {
		c.Limits.MaxResponseBytes = 5000
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.MaxObjects = 30 })
	})
	ctx, trace := fetch.WithRequestTrace(context.Background())
	resp, err := fetch.FetchCollector(ctx, "", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc kubernetesDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc.Count != 30 || len(doc.Items) != 30 {
		t.Fatalf("listed %d objects, %v", doc.Count, err)
	}
	var asked, outcomes []string
	for _, r := range trace.Requests() {
		u, err := url.Parse(r.URL)
		if err != nil {
			t.Fatal(err)
		}
		asked = append(asked, u.Query().Get("limit")+"@"+u.Query().Get("continue"))
		outcomes = append(outcomes, r.Outcome)
	}
	if want := []string{"100@", "50@", "25@", "12@", "12@12", "12@24"}; !slices.Equal(asked, want) {
		t.Errorf("traced the pages %v, want %v", asked, want)
	}
	if want := []string{"200 OK, a page of 100 larger than 5000 bytes", "200 OK, a page of 50 larger than 5000 bytes", "200 OK, a page of 25 larger than 5000 bytes", "200 OK", "200 OK", "200 OK"}; !slices.Equal(outcomes, want) {
		t.Errorf("traced the outcomes %q, want %q", outcomes, want)
	}
}

// The API server's refusals say what to do: a token it does not take, a
// permission the service account lacks, with the chart's value that grants
// it, and a resource it does not have, with the ways to name one. Outside
// a pod, without api_server, the scrape fails saying so.
func TestAKubernetesListingsFailuresSayWhatToDo(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/api/v1/namespaces/monitoring/pods", kubetest.List{Kind: "PodList", APIVersion: "v1"})
	s.Forbid("/apis/apps/v1/namespaces/monitoring/deployments")
	_, err := listDoc(t, kubernetesCollector(t, "apps", "deployments"))
	if err == nil || !strings.Contains(err.Error(), "listing deployments (apps/v1) in the namespace monitoring answered 403 Forbidden: deployments is forbidden: User") || !strings.Contains(err.Error(), "kubernetesAccess.rules") || !errors.Is(err, fetch.ErrCredentialRefused) {
		t.Errorf("forbidden: %v", err)
	}
	_, err = listDoc(t, kubernetesCollector(t, "example.com", "widgets", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.AllNamespaces = true })
	}))
	if err == nil || !strings.Contains(err.Error(), "across the cluster answered 404 Not Found") || !strings.Contains(err.Error(), "kubectl api-resources") {
		t.Errorf("not found: %v", err)
	}
	s.Write(t, "token", "stale\n")
	s.RequireToken("token-2")
	_, err = listDoc(t, kubernetesCollector(t, "", "pods"))
	if err == nil {
		t.Fatal("a token the stand-in does not take")
	}
	if !strings.Contains(err.Error(), "answered 401 Unauthorized: Unauthorized; the API server does not take the token") {
		t.Errorf("unauthorized: %v", err)
	}
	if strings.Contains(err.Error(), "stale") {
		t.Errorf("the token is in the error: %v", err)
	}
	s.Write(t, "namespace", "")
	if _, err := listDoc(t, kubernetesCollector(t, "", "pods")); err == nil || !strings.Contains(err.Error(), "own namespace cannot be read") {
		t.Errorf("no namespace: %v", err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, err := listDoc(t, kubernetesCollector(t, "", "pods")); err == nil || !strings.Contains(err.Error(), "does not run in a Kubernetes pod") {
		t.Errorf("outside a pod: %v", err)
	}
}

// Outside the cluster, api_server names the API server, tls.ca_file its
// CA and bearer_token_file the token, each file read at every scrape; the
// listing is traced for a debug probe, its token never shown by it, and
// --dry-run reads the files.
func TestAKubernetesCollectorReachesTheAPIServerItNames(t *testing.T) {
	s := kubetest.New(t)
	s.Serve("/apis/cert-manager.io/v1/namespaces/shop/certificates", kubetest.List{Kind: "CertificateList", APIVersion: "cert-manager.io/v1", Items: []map[string]any{{"apiVersion": "cert-manager.io/v1", "kind": "Certificate", "metadata": map[string]any{"name": "web", "namespace": "shop"}}}})
	c := kubernetesCollector(t, "cert-manager.io", "certificates", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.APIServer = s.URL + "/" })
		c.Request.TLS.CAFile = filepath.Join(s.Dir, "ca.crt")
		c.Request.BearerTokenFile = filepath.Join(s.Dir, "token")
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.Namespaces = []string{"shop"} })
	})
	ctx, trace := fetch.WithRequestTrace(context.Background())
	resp, err := fetch.FetchCollector(ctx, "", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"kind":"Certificate","api_version":"cert-manager.io/v1","count":1,"items":[{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"name":"web","namespace":"shop"}}]}`; string(resp.Body) != want {
		t.Errorf("answered %s, want %s", resp.Body, want)
	}
	requests := trace.Requests()
	if len(requests) != 1 || requests[0].Method != http.MethodGet || !strings.HasPrefix(requests[0].URL, s.URL+"/apis/cert-manager.io/v1/namespaces/shop/certificates?limit=100") || requests[0].Header.Get("Authorization") != "Bearer token-1" || requests[0].Outcome != "200 OK" {
		t.Errorf("traced %+v", requests)
	}
	if got := redact.HeaderValue("Authorization", requests[0].Header.Get("Authorization")); strings.Contains(got, "token-1") {
		t.Errorf("a debug report shows the token: %q", got)
	}
	if label, err := fetch.RequestLabelFor("", c, fetch.RequestOverrides{}); err != nil || label != s.URL+"/apis/cert-manager.io/v1/certificates" {
		t.Errorf("label %q, %v", label, err)
	}
	if method, stage := fetch.RequestMethodFor(c, fetch.RequestOverrides{}), fetch.FetchStage(c); method != "LIST" || stage != "kubernetes" {
		t.Errorf("method %q, stage %q", method, stage)
	}
	if warnings := fetch.FileWarnings(c, nil); len(warnings) != 0 {
		t.Errorf("warnings %v", warnings)
	}
	missing := kubernetesCollector(t, "", "pods", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.APIServer = s.URL })
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.Namespaces = []string{"shop"} })
		c.Request.TLS.CAFile = filepath.Join(t.TempDir(), "ca.crt")
		c.Request.BearerTokenFile = filepath.Join(t.TempDir(), "token")
	})
	if warnings := fetch.FileWarnings(missing, nil); len(warnings) != 2 || !strings.Contains(warnings[0], "request.bearer_token_file") || !strings.Contains(warnings[1], "request.tls") {
		t.Errorf("warnings %v", warnings)
	}
	if _, err := listDoc(t, missing); err == nil || !strings.Contains(err.Error(), "the token to list pods with") {
		t.Errorf("a missing token file: %v", err)
	}
	if label, _ := fetch.RequestLabelFor("", kubernetesCollector(t, "", "pods"), fetch.RequestOverrides{}); label != "kubernetes:/api/v1/pods" {
		t.Errorf("the in-cluster label is %q", label)
	}
}

// A kubernetes collector takes no target, from a probe or a static
// target: it lists what its configuration names.
func TestAKubernetesCollectorTakesNoTarget(t *testing.T) {
	c := kubernetesCollector(t, "", "pods")
	if err := fetch.CheckTarget(c, "", false); err != nil {
		t.Errorf("no target: %v", err)
	}
	if err := fetch.CheckTarget(c, " ", true); err != nil {
		t.Errorf("a static target of blanks: %v", err)
	}
	for _, static := range []bool{false, true} {
		if err := fetch.CheckTarget(c, "kube-system", static); err == nil || !strings.Contains(err.Error(), "leave") {
			t.Errorf("static %v: a target taken: %v", static, err)
		}
	}
	if _, err := fetch.FetchCollector(context.Background(), "kube-system", c, fetch.RequestOverrides{}, nil); err == nil {
		t.Error("a scrape with a target listed")
	}
}

// The keys of a kubernetes collector are checked at load: the resource is
// required and a plural name, the group a group's and never "core", the
// version a version's; the core group's secrets are refused; namespaces
// and all_namespaces exclude each other; the selectors are not blanks
// alone; tls and bearer_token_file go with api_server alone, an https URL
// with a credential and without insecure_skip_verify; and the keys of
// other types are refused.
func TestAKubernetesCollectorsKeysAreCheckedAtLoad(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*model.RequestConfig)
		want string
	}{
		"no resource": {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource = "" }) }, "has no request.resource"},
		"a subresource": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource = "pods/status" })
		}, "subresource"},
		"a kind":        {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource = "Pod" }) }, "plural name"},
		"group core":    {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.Group = "core" }) }, "leave group out"},
		"a bad group":   {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.Group = "Apps" }) }, "not an API group"},
		"a bad version": {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.Version = "V1" }) }, "not an API version"},
		"secrets": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource = "secrets" })
		}, "lists secrets whole"},
		"another kubelet path": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource, o.AllNamespaces, o.Kubelet = "nodes", true, "metrics/cadvisor" })
		}, "is asked for stats/summary, its Summary API, alone"},
		"kubelet of pods": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.AllNamespaces, o.Kubelet = true, "stats/summary" })
		}, "so list nodes"},
		"kubelet of nodes of a group": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) {
				o.Group, o.Resource, o.AllNamespaces, o.Kubelet = "example.com", "nodes", true, "stats/summary"
			})
		}, "so list nodes"},
		"kubelet without all_namespaces": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource, o.Kubelet = "nodes", "stats/summary" })
		}, "set all_namespaces: true"},
		"kubelet of metadata alone": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) {
				o.Resource, o.AllNamespaces, o.Kubelet, o.MetadataOnly = "nodes", true, "stats/summary", true
			})
		}, "both request.kubelet and request.metadata_only"},
		"kubelet both ways": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) {
				o.Resource, o.AllNamespaces, o.Kubelet, o.KubeletViaAPIServer, o.KubeletCAFile = "nodes", true, "stats/summary", true, "/ca"
			})
		}, "both request.kubelet_via_api_server and request.kubelet_ca_file"},
		"kubelet_via_api_server alone": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.KubeletViaAPIServer = true })
		}, "kubelet_via_api_server without request.kubelet"},
		"kubelet_ca_file alone": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.KubeletCAFile = "/ca" })
		}, "kubelet_ca_file without request.kubelet"},
		"both namespace keys": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Namespaces, o.AllNamespaces = []string{"a"}, true })
		}, "not both"},
		"a bad namespace": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Namespaces = []string{"a_b"} })
		}, "not a namespace's name"},
		"a namespace twice": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Namespaces = []string{"a", "a"} })
		}, "twice"},
		"a blank selector":            {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.LabelSelector = " " }) }, "label_selector is written with blanks alone"},
		"negative max_objects":        {func(r *model.RequestConfig) { testutil.EditOwn(r, func(o *KubernetesConfig) { o.MaxObjects = -1 }) }, "must not be negative"},
		"tls in the cluster":          {func(r *model.RequestConfig) { r.TLS.CAFile = "/ca" }, "without request.api_server"},
		"a token file in the cluster": {func(r *model.RequestConfig) { r.BearerTokenFile = "/t" }, "without request.api_server"},
		"an http api_server": {func(r *model.RequestConfig) {
			r.BearerTokenFile = "/t"
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "http://k8s.example:6443" })
		}, "not an https URL"},
		"a user in api_server": {func(r *model.RequestConfig) {
			r.BearerTokenFile = "/t"
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "https://u:p@k8s.example" })
		}, "has a user"},
		"a query in api_server": {func(r *model.RequestConfig) {
			r.BearerTokenFile = "/t"
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "https://k8s.example/?a=b" })
		}, "query or fragment"},
		"no credential": {func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "https://k8s.example" })
		}, "no credential"},
		"insecure_skip_verify": {func(r *model.RequestConfig) {
			r.BearerTokenFile, r.TLS.InsecureSkipVerify = "/t", true
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "https://k8s.example" })
		}, "always verified"},
		"a lone cert_file": {func(r *model.RequestConfig) {
			r.TLS.CertFile = "/c"
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "https://k8s.example" })
		}, "only one of cert_file and key_file"},
		"a path":          {func(r *model.RequestConfig) { r.Path = "/x" }, "request.path, which does not apply"},
		"allowed_targets": {func(r *model.RequestConfig) { r.AllowedTargets = []string{"10.0.0.0/8"} }, "request.allowed_targets, which does not apply"},
	} {
		collector := &model.Collector{Name: "kube", Request: model.RequestConfig{Type: fetch.RequestTypeKubernetes, Own: KubernetesConfig{Resource: "pods"}}}
		c.edit(&collector.Request)
		if err := fetch.ValidateRequest(collector); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want it to say %q", name, err, c.want)
		}
	}
	for name, edit := range map[string]func(*model.RequestConfig){
		"secrets of another group": func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Group, o.Resource = "example.com", "secrets" })
		},
		"a client certificate": func(r *model.RequestConfig) {
			r.TLS.CertFile, r.TLS.KeyFile = "/c", "/k"
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.APIServer = "https://k8s.example:6443/proxy/" })
		},
		"a version": func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Group, o.Version = "example.com", "v1beta2" })
		},
		"the metadata of secrets": func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) { o.Resource, o.MetadataOnly = "secrets", true })
		},
		"kubelet statistics": func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) {
				o.Resource, o.AllNamespaces, o.Kubelet, o.KubeletCAFile = "nodes", true, "stats/summary", "/ca"
			})
		},
		"kubelet statistics through the API server": func(r *model.RequestConfig) {
			testutil.EditOwn(r, func(o *KubernetesConfig) {
				o.Resource, o.AllNamespaces, o.Kubelet, o.KubeletViaAPIServer = "nodes", true, "stats/summary", true
			})
		},
	} {
		collector := &model.Collector{Name: "kube", Request: model.RequestConfig{Type: fetch.RequestTypeKubernetes, Own: KubernetesConfig{Resource: "pods"}}}
		edit(&collector.Request)
		if err := fetch.ValidateRequest(collector); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if server, err := parseKubernetesAPIServer("https://k8s.example:6443/proxy/"); err != nil || server != "https://k8s.example:6443/proxy" {
		t.Errorf("api_server with a path is %q, %v", server, err)
	}
}

// A debug report shows a listing's limit, the exporter's own, and the
// selectors the collector writes, and masks the API server's continue
// token (ConfiguredQuery).
func TestADebugReportShowsAKubernetesListingsOwnQuery(t *testing.T) {
	c := kubernetesCollector(t, "", "pods", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(k *KubernetesConfig) { k.LabelSelector, k.FieldSelector = "app=shop", "status.phase=Running" })
	})
	raw := "https://10.0.0.1/api/v1/pods?continue=eyJ0b2tlbiI6MX0&fieldSelector=status.phase%3DRunning&labelSelector=app%3Dshop&limit=50"
	want := "https://10.0.0.1/api/v1/pods?continue=<redacted>&fieldSelector=status.phase%3DRunning&labelSelector=app%3Dshop&limit=50"
	if got := redact.RequestURL(raw, fetch.ConfiguredQuery(c)); got != want {
		t.Errorf("shown\n%s\nwant\n%s", got, want)
	}
	if got := redact.RequestURL(strings.Replace(raw, "app%3Dshop", "app%3Dother", 1), fetch.ConfiguredQuery(c)); !strings.Contains(got, "labelSelector=<redacted>") {
		t.Errorf("a selector the collector does not write is shown: %s", got)
	}
}

// With otlp.traces.propagate, each page's request to the API server
// carries the trip's traceparent, under the span id recorded with the
// request, and its tracestate, as an HTTP target's request does; the
// caller's context, with the trace export off, arrives as it came; and
// without propagation nothing is sent.
func TestAKubernetesListingCarriesItsTraceparent(t *testing.T) {
	s := kubeAPI(t)
	s.Serve("/apis/apps/v1/namespaces/monitoring/deployments", kubetest.List{Kind: "DeploymentList", APIVersion: "apps/v1", Items: deployments("monitoring", 150)})
	c := kubernetesCollector(t, "apps", "deployments")
	trip := [16]byte{0x0a, 0xf7, 0x65, 0x19, 0x16, 0xcd, 0x43, 0xdd, 0x84, 0x48, 0xeb, 0x21, 0x1c, 0x80, 0x31, 0x9c}
	ctx, trace := fetch.WithSpanTrace(fetch.WithTracePropagation(context.Background(), fetch.TracePropagation{TraceID: trip, Sampled: true, State: "ot=th:0"}))
	if _, err := fetch.FetchCollector(ctx, "", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	sent, recorded := s.Requests(), trace.Requests()
	if len(sent) != 2 || len(recorded) != 2 {
		t.Fatalf("%d requests sent and %d recorded, want the two pages", len(sent), len(recorded))
	}
	for i := range sent {
		span := recorded[i].SpanID
		want := "00-0af7651916cd43dd8448eb211c80319c-" + hex.EncodeToString(span[:]) + "-01"
		if span == [8]byte{} || sent[i].Traceparent != want || sent[i].Tracestate != "ot=th:0" {
			t.Errorf("page %d carries %q and %q, want %s and ot=th:0", i+1, sent[i].Traceparent, sent[i].Tracestate, want)
		}
	}
	if recorded[0].SpanID == recorded[1].SpanID {
		t.Error("the two pages were sent under one span id")
	}

	caller := "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00"
	passed := fetch.WithTracePropagation(context.Background(), fetch.TracePropagation{Parent: caller, ParentState: "vendor=x"})
	if _, err := fetch.FetchCollector(passed, "", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.Requests()[2]; got.Traceparent != caller || got.Tracestate != "vendor=x" {
		t.Errorf("the caller's context arrives as %q and %q", got.Traceparent, got.Tracestate)
	}
	if _, err := fetch.FetchCollector(context.Background(), "", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.Requests()[4]; got.Traceparent != "" || got.Tracestate != "" {
		t.Errorf("without propagation the request carries %q and %q", got.Traceparent, got.Tracestate)
	}
}

// The token may be in a secret store: request.bearer_token_file takes a
// reference as every credential file does, the listing is sent with the
// secret, and --dry-run reads it from the store.
func TestAKubernetesCollectorReadsItsTokenFromASecretStore(t *testing.T) {
	s := kubetest.New(t)
	s.Serve("/api/v1/namespaces/shop/pods", kubetest.List{Kind: "PodList", APIVersion: "v1"})
	fetchtest.MemorySecrets(t, "m", map[string]string{"kube": " token-1\n", "none": "\n"})
	c := kubernetesCollector(t, "", "pods", func(c *model.Collector) {
		testutil.EditCollectorOwn(c, func(r *KubernetesConfig) { r.APIServer, r.Namespaces = s.URL, []string{"shop"} })
		c.Request.TLS.CAFile = filepath.Join(s.Dir, "ca.crt")
		c.Request.BearerTokenFile = "secret://m/kube"
	})
	ctx, trace := fetch.WithRequestTrace(context.Background())
	if _, err := fetch.FetchCollector(ctx, "", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if requests := trace.Requests(); len(requests) != 1 || requests[0].Header.Get("Authorization") != "Bearer token-1" {
		t.Errorf("traced %+v", requests)
	}
	if warnings := fetch.FileWarnings(c, nil); len(warnings) != 0 {
		t.Errorf("warnings %v", warnings)
	}
	c.Request.BearerTokenFile = "secret://m/none"
	if _, err := fetch.FetchCollector(context.Background(), "", c, fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "secret://m/none is empty") {
		t.Errorf("an empty secret: %v", err)
	}
}
