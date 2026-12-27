package rules

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/kubetest"
)

// listRole lists role from the stand-in server, in the server's own namespace.
func listRole(t *testing.T, s *kubetest.Server, role string, includeNotReady bool) ([]discovery.Endpoint, error) {
	t.Helper()
	return Engine{}.ListKubernetes(context.Background(), discovery.KubernetesQuery{
		Observer: "k8s", Role: role, IncludeNotReady: includeNotReady, Timeout: 10 * time.Second, Limit: 100,
		ServiceAccountDir: s.Dir, PageSize: 2, MaxPageBytes: 1 << 20,
	})
}

func keys(endpoints []discovery.Endpoint) []string {
	out := make([]string, len(endpoints))
	for i, e := range endpoints {
		out[i] = e.Type + " " + e.Key
	}
	return out
}

func ready(status string) []any { return []any{map[string]any{"type": "Ready", "status": status}} }

// The pod role gives each pod with an IP, and each port its containers
// declare, once, a sidecar's among them and not an init container's that
// ends; a pod that is not ready only with include_not_ready.
func TestThePodRole(t *testing.T) {
	s := kubetest.New(t)
	s.InCluster(t)
	s.Serve("/api/v1/namespaces/monitoring/pods", kubetest.List{Kind: "PodList", APIVersion: "v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "web-0", "namespace": "monitoring", "uid": "u1", "labels": map[string]any{"app": "web"}, "annotations": map[string]any{"a": "b"}},
			"spec": map[string]any{"nodeName": "n1", "containers": []any{
				map[string]any{"name": "app", "ports": []any{map[string]any{"name": "metrics", "containerPort": 9100}, map[string]any{"containerPort": 53, "protocol": "UDP"}}},
				map[string]any{"name": "side", "ports": []any{map[string]any{"name": "again", "containerPort": 9100}}},
			}, "initContainers": []any{
				map[string]any{"name": "mesh", "restartPolicy": "Always", "ports": []any{map[string]any{"name": "proxy", "containerPort": 15090}}},
				map[string]any{"name": "setup", "ports": []any{map[string]any{"name": "gone", "containerPort": 1234}}},
			}},
			"status": map[string]any{"phase": "Running", "podIP": "10.0.0.5", "conditions": ready("True")}},
		{"metadata": map[string]any{"name": "web-1", "namespace": "monitoring", "uid": "u2"},
			"status": map[string]any{"phase": "Running", "podIP": "fd00::5", "conditions": ready("False")}},
		{"metadata": map[string]any{"name": "pending", "namespace": "monitoring", "uid": "u3"}, "status": map[string]any{"phase": "Pending"}},
	}})
	got, err := listRole(t, s, RolePod, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"pod monitoring/web-0/u1", "port monitoring/web-0/u1:15090", "port monitoring/web-0/u1:53", "port monitoring/web-0/u1:9100"}; !reflect.DeepEqual(keys(got), want) {
		t.Fatalf("%v, want %v", keys(got), want)
	}
	p := got[3]
	want := map[string]string{"address": "10.0.0.5:9100", "host": "10.0.0.5", "port": "9100", "port_name": "metrics", "protocol": "TCP", "namespace": "monitoring",
		"pod.name": "web-0", "pod.uid": "u1", "pod.phase": "Running", "pod.ready": "true", "container": "app", "node": "n1"}
	if !reflect.DeepEqual(p.Fields, want) || p.Maps["pod.labels"]["app"] != "web" || p.Observer != "k8s" {
		t.Errorf("%+v", p)
	}
	if ports := got[0].Maps["pod.ports"]; ports["metrics"] != "9100" || ports["53"] != "53" || ports["again"] != "" || got[0].Fields["address"] != "10.0.0.5" {
		t.Errorf("%+v", got[0])
	}
	all, err := listRole(t, s, RolePod, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 5 || all[4].Fields["address"] != "[fd00::5]" || all[4].Fields["pod.ready"] != "false" {
		t.Errorf("%v %+v", keys(all), all[len(all)-1])
	}
}

// The endpointslice role gives each address at each port of a slice, the
// service's name in its key.
func TestTheEndpointSliceRole(t *testing.T) {
	s := kubetest.New(t)
	s.InCluster(t)
	no := false
	s.Serve("/apis/discovery.k8s.io/v1/namespaces/monitoring/endpointslices", kubetest.List{Kind: "EndpointSliceList", APIVersion: "discovery.k8s.io/v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "web-abc", "namespace": "monitoring", "labels": map[string]any{serviceNameLabel: "web"}}, "addressType": "IPv4",
			"endpoints": []any{
				map[string]any{"addresses": []any{"10.0.0.1"}, "nodeName": "n1", "targetRef": map[string]any{"kind": "Pod", "name": "web-0"}},
				map[string]any{"addresses": []any{"10.0.0.2"}, "conditions": map[string]any{"ready": no}},
			},
			"ports": []any{map[string]any{"name": "metrics", "port": 9100}, map[string]any{"name": "http", "port": 80}}},
		{"metadata": map[string]any{"name": "v6", "namespace": "monitoring"}, "addressType": "IPv6",
			"endpoints": []any{map[string]any{"addresses": []any{"fd00::1"}}}, "ports": []any{map[string]any{"port": 9100}}},
	}})
	got, err := listRole(t, s, RoleEndpointSlice, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"port monitoring/v6/[fd00::1]:9100", "port monitoring/web/10.0.0.1:80", "port monitoring/web/10.0.0.1:9100"}; !reflect.DeepEqual(keys(got), want) {
		t.Fatalf("%v, want %v", keys(got), want)
	}
	if f := got[2].Fields; f["service.name"] != "web" || f["pod.name"] != "web-0" || f["node"] != "n1" || f["ready"] != "true" || f["port_name"] != "metrics" {
		t.Errorf("%+v", got[2])
	}
}

// The service role gives each port of a Service at its cluster DNS name;
// the node role each node at its InternalIP and kubelet port.
func TestTheServiceAndNodeRoles(t *testing.T) {
	s := kubetest.New(t)
	s.InCluster(t)
	s.Serve("/api/v1/namespaces/monitoring/services", kubetest.List{Kind: "ServiceList", APIVersion: "v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "db", "namespace": "monitoring", "annotations": map[string]any{"x": "y"}},
			"spec": map[string]any{"type": "ClusterIP", "ports": []any{map[string]any{"name": "sql", "port": 5432}}}},
	}})
	s.Serve("/api/v1/nodes", kubetest.List{Kind: "NodeList", APIVersion: "v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "n1", "labels": map[string]any{"zone": "a"}},
			"status": map[string]any{"addresses": []any{map[string]any{"type": "Hostname", "address": "n1"}, map[string]any{"type": "InternalIP", "address": "10.1.0.1"}},
				"daemonEndpoints": map[string]any{"kubeletEndpoint": map[string]any{"Port": 10250}}, "conditions": ready("True")}},
		{"metadata": map[string]any{"name": "n2"}, "status": map[string]any{"addresses": []any{map[string]any{"type": "InternalIP", "address": "10.1.0.2"}}, "conditions": ready("Unknown")}},
		{"metadata": map[string]any{"name": "n3"}, "status": map[string]any{"conditions": ready("True")}},
	}})
	services, err := listRole(t, s, RoleService, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(services) != 1 || services[0].Key != "monitoring/db:5432" || services[0].Fields["address"] != "db.monitoring.svc:5432" || services[0].Fields["service.type"] != "ClusterIP" || services[0].Maps["service.annotations"]["x"] != "y" {
		t.Errorf("%+v", services)
	}
	nodes, err := listRole(t, s, RoleNode, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].Key != "n1:10250" || nodes[0].Fields["address"] != "10.1.0.1:10250" || nodes[0].Fields["node.name"] != "n1" || nodes[0].Maps["node.labels"]["zone"] != "a" {
		t.Errorf("%+v", nodes)
	}
	if all, _ := listRole(t, s, RoleNode, true); len(all) != 2 {
		t.Errorf("with include_not_ready: %v", keys(all))
	}
	var paths []string
	for _, r := range s.Requests() {
		paths = append(paths, r.Path)
	}
	if strings.Contains(strings.Join(paths, " "), "/namespaces/monitoring/nodes") {
		t.Errorf("nodes were listed by namespace: %v", paths)
	}
}

// A listing over max_endpoints fails, and so does one the API server
// refuses.
func TestAKubernetesListingFails(t *testing.T) {
	s := kubetest.New(t)
	s.InCluster(t)
	var items []map[string]any
	for _, name := range []string{"a", "b", "c"} {
		items = append(items, map[string]any{"metadata": map[string]any{"name": name, "namespace": "monitoring"}, "spec": map[string]any{"ports": []any{map[string]any{"port": 1}}}})
	}
	s.Serve("/api/v1/namespaces/monitoring/services", kubetest.List{Kind: "ServiceList", APIVersion: "v1", Items: items})
	_, err := Engine{}.ListKubernetes(context.Background(), discovery.KubernetesQuery{Role: RoleService, Timeout: 10 * time.Second, Limit: 2, ServiceAccountDir: s.Dir})
	if err == nil || !strings.Contains(err.Error(), "more than the 2 endpoints max_endpoints allows") {
		t.Errorf("%v", err)
	}
	s.Forbid("/api/v1/namespaces/monitoring/pods")
	if _, err := listRole(t, s, RolePod, false); err == nil {
		t.Error("a forbidden listing succeeded")
	}
}

// A port served over TCP and UDP under one number is two endpoints, in
// whichever order they are declared, so a rule matches either by its name or
// protocol; a rule that tells them not apart makes one target of the two.
func TestAPortOfTwoProtocolsIsTwoEndpoints(t *testing.T) {
	ports := func(key string) []any {
		return []any{map[string]any{"name": "dns", key: 53, "protocol": "UDP"}, map[string]any{"name": "dns-tcp", key: 53, "protocol": "TCP"}, map[string]any{"name": "syslog", key: 514, "protocol": "UDP"}}
	}
	s := kubetest.New(t)
	s.InCluster(t)
	s.Serve("/api/v1/namespaces/monitoring/pods", kubetest.List{Kind: "PodList", APIVersion: "v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "dns-0", "namespace": "monitoring", "uid": "u1"},
			"spec":   map[string]any{"containers": []any{map[string]any{"name": "app", "ports": ports("containerPort")}}},
			"status": map[string]any{"phase": "Running", "podIP": "10.0.0.5", "conditions": ready("True")}}}})
	s.Serve("/apis/discovery.k8s.io/v1/namespaces/monitoring/endpointslices", kubetest.List{Kind: "EndpointSliceList", APIVersion: "discovery.k8s.io/v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "dns-abc", "namespace": "monitoring", "labels": map[string]any{serviceNameLabel: "dns"}}, "addressType": "IPv4",
			"endpoints": []any{map[string]any{"addresses": []any{"10.0.0.5"}}}, "ports": ports("port")}}})
	s.Serve("/api/v1/namespaces/monitoring/services", kubetest.List{Kind: "ServiceList", APIVersion: "v1", Items: []map[string]any{
		{"metadata": map[string]any{"name": "dns", "namespace": "monitoring"}, "spec": map[string]any{"ports": ports("port")}}}})
	for _, tc := range []struct{ role, observer, key, address string }{
		{RolePod, "pods", "monitoring/dns-0/u1:", "10.0.0.5"},
		{RoleEndpointSlice, "slices", "monitoring/dns/10.0.0.5:", "10.0.0.5"},
		{RoleService, "services", "monitoring/dns:", "dns.monitoring.svc"},
	} {
		got, err := listRole(t, s, tc.role, false)
		if err != nil {
			t.Fatal(err)
		}
		if tc.role == RolePod {
			if p := got[0].Maps["pod.ports"]; p["dns"] != "53" || p["dns-tcp"] != "53" {
				t.Errorf("pod.ports %v", p)
			}
			got = got[1:]
		}
		named := map[string]string{}
		for _, e := range got {
			named[e.Fields["port_name"]] = e.Key
		}
		if want := map[string]string{"dns-tcp": tc.key + "53", "dns": tc.key + "53/udp", "syslog": tc.key + "514"}; !reflect.DeepEqual(named, want) {
			t.Errorf("%s: %v, want %v", tc.role, named, want)
		}
		if a, b := shardKeyOf(tc.key+"53/udp"), shardKeyOf(tc.key+"53"); a != b {
			t.Errorf("shard keys %q and %q", a, b)
		}
		set := mustRead(t, `
- {name: loose, observers: [`+tc.observer+`], match: {port: "53"}, max_targets: 1}
- {name: udp, observers: [`+tc.observer+`], match: {port_name: dns}}
- {name: apart, observers: [`+tc.observer+`], match: {port: "53"}, target_template: "{{endpoint.port_name}}.example"}
`, options(false))
		ev := set.Evaluate(map[string][]discovery.Endpoint{tc.observer: got}, host{}, map[string]bool{}, nil)
		for i, want := range [][]string{{tc.address + ":53"}, {tc.address + ":53"}, {"dns-tcp.example", "dns.example"}} {
			if made := targets(ev.Rules[i]); !reflect.DeepEqual(made, want) || ev.Rules[i].Matched != len(want) || len(ev.Rules[i].Skipped) != 0 {
				t.Errorf("%s: rule %d made %v of %d matched, skipped %v, want %v", tc.role, i, made, ev.Rules[i].Matched, ev.Rules[i].Skipped, want)
			}
		}
	}
}
