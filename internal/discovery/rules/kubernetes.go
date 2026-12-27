package rules

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
)

// A kubernetes observer lists, and never watches, the objects of its role
// from the API server of the cluster the allocator or the exporter runs in,
// with the pod's service account, every refresh interval:
//   - pod: each pod with an IP, as a pod endpoint, and each port its
//     containers declare, as a port endpoint;
//   - endpointslice: each address of each EndpointSlice, at each of its
//     ports, as a port endpoint;
//   - service: each port of each Service, as a service endpoint at
//     <name>.<namespace>.svc;
//   - node: each node, as a node endpoint at its InternalIP and its
//     kubelet's port.
//
// A pod, an endpoint or a node that is not ready is left out unless
// include_not_ready is set. The listing's RBAC is list on the role's
// objects: pods, endpointslices (discovery.k8s.io), services, or nodes,
// which are not namespaced and need a ClusterRole.

// resource is where a role's objects are listed.
type resource struct {
	group, name string
	namespaced  bool
	what        string
}

var resources = map[string]resource{
	RolePod:           {"/api/v1", "pods", true, "pods"},
	RoleEndpointSlice: {"/apis/discovery.k8s.io/v1", "endpointslices", true, "EndpointSlices"},
	RoleService:       {"/api/v1", "services", true, "Services"},
	RoleNode:          {"/api/v1", "nodes", false, "nodes"},
}

// metadata is the part of an object's metadata an observer reads.
type metadata struct {
	Name        string            `json:"name"`
	Namespace   string            `json:"namespace"`
	UID         string            `json:"uid"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
}

type list[T any] struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []T `json:"items"`
}

type kubeCondition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

type container struct {
	Name          string `json:"name"`
	RestartPolicy string `json:"restartPolicy"`
	Ports         []struct {
		Name          string `json:"name"`
		ContainerPort int    `json:"containerPort"`
		Protocol      string `json:"protocol"`
	} `json:"ports"`
}

type pod struct {
	Metadata metadata `json:"metadata"`
	Spec     struct {
		NodeName       string      `json:"nodeName"`
		Containers     []container `json:"containers"`
		InitContainers []container `json:"initContainers"`
	} `json:"spec"`
	Status struct {
		Phase      string          `json:"phase"`
		PodIP      string          `json:"podIP"`
		Conditions []kubeCondition `json:"conditions"`
	} `json:"status"`
}

type endpointSlice struct {
	Metadata    metadata `json:"metadata"`
	AddressType string   `json:"addressType"`
	Endpoints   []struct {
		Addresses  []string `json:"addresses"`
		Conditions struct {
			Ready *bool `json:"ready"`
		} `json:"conditions"`
		NodeName  string `json:"nodeName"`
		TargetRef *struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"targetRef"`
	} `json:"endpoints"`
	Ports []struct {
		Name     string `json:"name"`
		Port     *int   `json:"port"`
		Protocol string `json:"protocol"`
	} `json:"ports"`
}

type service struct {
	Metadata metadata `json:"metadata"`
	Spec     struct {
		Type  string `json:"type"`
		Ports []struct {
			Name     string `json:"name"`
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
		} `json:"ports"`
	} `json:"spec"`
}

type node struct {
	Metadata metadata `json:"metadata"`
	Status   struct {
		Addresses []struct {
			Type    string `json:"type"`
			Address string `json:"address"`
		} `json:"addresses"`
		DaemonEndpoints struct {
			KubeletEndpoint struct {
				Port int `json:"Port"`
			} `json:"kubeletEndpoint"`
		} `json:"daemonEndpoints"`
		Conditions []kubeCondition `json:"conditions"`
	} `json:"status"`
}

// defaultMaxPageBytes bounds a page when the query does not, as the
// allocator bounds a discovery answer.
const defaultMaxPageBytes = 16 << 20

// serviceNameLabel is the label an EndpointSlice names its Service by.
const serviceNameLabel = "kubernetes.io/service-name"

// ListKubernetes lists what a kubernetes observer finds, within q.Timeout
// for the whole listing, every page of every namespace. The endpoints are
// sorted by key; more than q.Limit fail the listing.
func (Engine) ListKubernetes(ctx context.Context, q discovery.KubernetesQuery) ([]discovery.Endpoint, error) {
	res, ok := resources[q.Role]
	if !ok {
		return nil, fmt.Errorf("no kubernetes role %q", q.Role)
	}
	if q.MaxPageBytes <= 0 {
		q.MaxPageBytes = defaultMaxPageBytes
	}
	var out []discovery.Endpoint
	seen := map[string]bool{}
	add := func(e discovery.Endpoint) error {
		if seen[e.Key] {
			return nil
		}
		seen[e.Key] = true
		e.Observer = q.Observer
		out = append(out, e)
		if len(out) > q.Limit {
			return fmt.Errorf("the %s give more than the %d endpoints max_endpoints allows", res.what, q.Limit)
		}
		return nil
	}
	listing := discovery.InClusterListing{
		ServiceAccountDir: q.ServiceAccountDir,
		Group:             res.group, Resource: res.name, What: res.what, Namespaced: res.namespaced,
		Namespaces: q.Namespaces, AllNamespaces: q.AllNamespaces, LabelSelector: q.LabelSelector,
		Timeout: q.Timeout, PageSize: q.PageSize, MaxPageBytes: int64(q.MaxPageBytes), Smaller: q.Smaller,
	}
	err := listing.List(ctx, func(where string, raw []byte) (string, error) {
		next, endpoints, err := decodePage(q, raw)
		if err != nil {
			return "", fmt.Errorf("listing %s at %s: %w", res.what, where, err)
		}
		for _, e := range endpoints {
			if err := add(e); err != nil {
				return "", err
			}
		}
		return next, nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b discovery.Endpoint) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// decodePage reads one page of the role's list: its continue token and its
// endpoints.
func decodePage(q discovery.KubernetesQuery, raw []byte) (string, []discovery.Endpoint, error) {
	switch q.Role {
	case RolePod:
		var l list[pod]
		if err := json.Unmarshal(raw, &l); err != nil {
			return "", nil, fmt.Errorf("not a PodList: %w", err)
		}
		var out []discovery.Endpoint
		for i := range l.Items {
			out = append(out, podEndpoints(&l.Items[i], q.IncludeNotReady)...)
		}
		return l.Metadata.Continue, out, nil
	case RoleEndpointSlice:
		var l list[endpointSlice]
		if err := json.Unmarshal(raw, &l); err != nil {
			return "", nil, fmt.Errorf("not an EndpointSliceList: %w", err)
		}
		var out []discovery.Endpoint
		for i := range l.Items {
			if q.AddressType == "" || l.Items[i].AddressType == q.AddressType {
				out = append(out, sliceEndpoints(&l.Items[i], q.IncludeNotReady)...)
			}
		}
		return l.Metadata.Continue, out, nil
	case RoleService:
		var l list[service]
		if err := json.Unmarshal(raw, &l); err != nil {
			return "", nil, fmt.Errorf("not a ServiceList: %w", err)
		}
		var out []discovery.Endpoint
		for i := range l.Items {
			out = append(out, serviceEndpoints(&l.Items[i])...)
		}
		return l.Metadata.Continue, out, nil
	}
	var l list[node]
	if err := json.Unmarshal(raw, &l); err != nil {
		return "", nil, fmt.Errorf("not a NodeList: %w", err)
	}
	var out []discovery.Endpoint
	for i := range l.Items {
		if e, ok := nodeEndpoint(&l.Items[i], q.IncludeNotReady); ok {
			out = append(out, e)
		}
	}
	return l.Metadata.Continue, out, nil
}

// isReady says the conditions hold Ready, True.
func isReady(conditions []kubeCondition) bool {
	return slices.ContainsFunc(conditions, func(c kubeCondition) bool { return c.Type == "Ready" && c.Status == "True" })
}

// filledMaps is the map fields of names, each left out when empty.
func filledMaps(named map[string]map[string]string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for name, m := range named {
		if len(m) > 0 {
			out[name] = m
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// podEndpoints are a pod's endpoint, keyed <namespace>/<name>/<uid>, and an
// endpoint of each port its containers and its sidecars (init containers with
// restartPolicy Always, which run beside them) declare, keyed the same and
// :<port> (portKey); a port declared twice is taken once, with the first
// container that declares it. A pod without an IP has none. So a pod made again with a new
// UID, as a StatefulSet's pod of the same name is, is a new endpoint.
func podEndpoints(p *pod, includeNotReady bool) []discovery.Endpoint {
	if p.Status.PodIP == "" {
		return nil
	}
	ready := isReady(p.Status.Conditions) && p.Status.Phase == "Running"
	if !ready && !includeNotReady {
		return nil
	}
	key := p.Metadata.Namespace + "/" + p.Metadata.Name + "/" + p.Metadata.UID
	base := map[string]string{
		"namespace": p.Metadata.Namespace, "pod.name": p.Metadata.Name, "pod.uid": p.Metadata.UID,
		"pod.phase": p.Status.Phase, "pod.ready": strconv.FormatBool(ready),
	}
	if p.Spec.NodeName != "" {
		base["node"] = p.Spec.NodeName
	}
	declared := map[string]string{}
	var ports []discovery.Endpoint
	running := slices.Clone(p.Spec.Containers)
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy == "Always" {
			running = append(running, c)
		}
	}
	overTCP := map[int]bool{}
	for _, c := range running {
		for _, port := range c.Ports {
			overTCP[port.ContainerPort] = overTCP[port.ContainerPort] || protocolOf(port.Protocol) == "TCP"
		}
	}
	taken := map[string]bool{}
	for _, c := range running {
		for _, port := range c.Ports {
			if port.ContainerPort <= 0 {
				continue
			}
			number := strconv.Itoa(port.ContainerPort)
			declared[number] = number
			own := portKey(key+":"+number, port.Protocol, overTCP[port.ContainerPort])
			if taken[own] {
				continue
			}
			taken[own] = true
			if port.Name != "" {
				declared[port.Name] = number
			}
			fields := clone(base)
			withAddress(fields, p.Status.PodIP, port.ContainerPort)
			fields["container"] = c.Name
			fields["protocol"] = protocolOf(port.Protocol)
			if port.Name != "" {
				fields["port_name"] = port.Name
			}
			ports = append(ports, discovery.Endpoint{Type: TypePort, Key: own, Fields: fields,
				Maps: filledMaps(map[string]map[string]string{"pod.labels": p.Metadata.Labels, "pod.annotations": p.Metadata.Annotations})})
		}
	}
	fields := clone(base)
	withAddress(fields, p.Status.PodIP, 0)
	own := discovery.Endpoint{Type: TypePod, Key: key, Fields: fields,
		Maps: filledMaps(map[string]map[string]string{"pod.labels": p.Metadata.Labels, "pod.annotations": p.Metadata.Annotations, "pod.ports": declared})}
	return append([]discovery.Endpoint{own}, ports...)
}

// sliceEndpoints are an endpoint of each address of each endpoint of an
// EndpointSlice at each of its ports, keyed <namespace>/<service>/<address>
// (portKey), the slice's name in place of a service it names none of.
func sliceEndpoints(s *endpointSlice, includeNotReady bool) []discovery.Endpoint {
	owner := s.Metadata.Labels[serviceNameLabel]
	if owner == "" {
		owner = s.Metadata.Name
	}
	overTCP := map[int]bool{}
	for _, port := range s.Ports {
		if port.Port != nil {
			overTCP[*port.Port] = overTCP[*port.Port] || protocolOf(port.Protocol) == "TCP"
		}
	}
	var out []discovery.Endpoint
	for _, ep := range s.Endpoints {
		// The API leaves ready out when it is unknown, which is to be read
		// as ready.
		ready := ep.Conditions.Ready == nil || *ep.Conditions.Ready
		if !ready && !includeNotReady {
			continue
		}
		for _, address := range ep.Addresses {
			for _, port := range s.Ports {
				if port.Port == nil {
					continue
				}
				fields := map[string]string{"namespace": s.Metadata.Namespace, "ready": strconv.FormatBool(ready), "protocol": protocolOf(port.Protocol)}
				withAddress(fields, address, *port.Port)
				if port.Name != "" {
					fields["port_name"] = port.Name
				}
				if service := s.Metadata.Labels[serviceNameLabel]; service != "" {
					fields["service.name"] = service
				}
				if ep.NodeName != "" {
					fields["node"] = ep.NodeName
				}
				if ep.TargetRef != nil && ep.TargetRef.Kind == "Pod" {
					fields["pod.name"] = ep.TargetRef.Name
				}
				out = append(out, discovery.Endpoint{Type: TypePort, Key: portKey(s.Metadata.Namespace+"/"+owner+"/"+fields["address"], port.Protocol, overTCP[*port.Port]), Fields: fields,
					Maps: filledMaps(map[string]map[string]string{"slice.labels": s.Metadata.Labels})})
			}
		}
	}
	return out
}

// serviceEndpoints are an endpoint of each port of a Service, at
// <name>.<namespace>.svc, keyed <namespace>/<name>:<port> (portKey).
func serviceEndpoints(s *service) []discovery.Endpoint {
	overTCP := map[int]bool{}
	for _, port := range s.Spec.Ports {
		overTCP[port.Port] = overTCP[port.Port] || protocolOf(port.Protocol) == "TCP"
	}
	var out []discovery.Endpoint
	host := s.Metadata.Name + "." + s.Metadata.Namespace + ".svc"
	for _, port := range s.Spec.Ports {
		if port.Port <= 0 {
			continue
		}
		fields := map[string]string{"namespace": s.Metadata.Namespace, "service.name": s.Metadata.Name, "protocol": protocolOf(port.Protocol)}
		if s.Spec.Type != "" {
			fields["service.type"] = s.Spec.Type
		}
		withAddress(fields, host, port.Port)
		if port.Name != "" {
			fields["port_name"] = port.Name
		}
		out = append(out, discovery.Endpoint{Type: TypeService, Key: portKey(s.Metadata.Namespace+"/"+s.Metadata.Name+":"+strconv.Itoa(port.Port), port.Protocol, overTCP[port.Port]), Fields: fields,
			Maps: filledMaps(map[string]map[string]string{"service.labels": s.Metadata.Labels, "service.annotations": s.Metadata.Annotations})})
	}
	return out
}

// defaultKubeletPort is the kubelet's port when a node does not say.
const defaultKubeletPort = 10250

// nodeEndpoint is a node's endpoint, at its InternalIP and its kubelet's
// port, keyed <name>:<port>. A node without an InternalIP has none.
func nodeEndpoint(n *node, includeNotReady bool) (discovery.Endpoint, bool) {
	if !isReady(n.Status.Conditions) && !includeNotReady {
		return discovery.Endpoint{}, false
	}
	var ip string
	for _, a := range n.Status.Addresses {
		if a.Type == "InternalIP" {
			ip = a.Address
			break
		}
	}
	if net.ParseIP(ip) == nil {
		return discovery.Endpoint{}, false
	}
	port := n.Status.DaemonEndpoints.KubeletEndpoint.Port
	if port <= 0 {
		port = defaultKubeletPort
	}
	fields := map[string]string{"node.name": n.Metadata.Name}
	withAddress(fields, ip, port)
	return discovery.Endpoint{Type: TypeNode, Key: n.Metadata.Name + ":" + strconv.Itoa(port), Fields: fields,
		Maps: filledMaps(map[string]map[string]string{"node.labels": n.Metadata.Labels, "node.annotations": n.Metadata.Annotations})}, true
}

// portKey is the key of a port, which ends in its number: of a port served
// over TCP and another protocol, as DNS's 53 and HTTP/3's 443 are, each is an
// endpoint with a name of its own, the other's key ending in /udp or /sctp.
func portKey(key, protocol string, overTCP bool) string {
	if p := protocolOf(protocol); overTCP && p != "TCP" {
		return key + "/" + strings.ToLower(p)
	}
	return key
}

// samePortOverTCP is the key of the port of key over TCP, and whether key is
// that of the port over another protocol.
func samePortOverTCP(key string) (string, bool) {
	for _, p := range []string{"/udp", "/sctp"} {
		if tcp, ok := strings.CutSuffix(key, p); ok {
			return tcp, true
		}
	}
	return key, false
}

func protocolOf(p string) string {
	if p == "" {
		return "TCP"
	}
	return p
}

func clone(m map[string]string) map[string]string {
	out := make(map[string]string, len(m)+6)
	maps.Copy(out, m)
	return out
}
