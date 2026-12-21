package discovery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/kubeapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The kubernetes source: the EndpointSlices of the cluster the process runs
// in.

// ServiceAccountDir is where Kubernetes mounts a pod's service account:
// its token, the cluster's CA and the pod's namespace. Tests point it at a
// directory of their own.
var ServiceAccountDir = hook.New(kubeapi.ServiceAccountDir)

// KubernetesPageSize is how many EndpointSlices one listing request asks for
// at first. The rest follow with the answer's continue token. A page should
// fit in MaxAnswerBytes, 16 MiB. A page that does not is asked for
// again with half as many slices (internal/kubeapi), which costs a refused
// request of up to 16 MiB at every refresh.
//
// The API server sends whole slices. The EndpointSlice controller puts up to
// 100 endpoints in one (its --max-endpoints-per-slice default). An endpoint
// with names of their longest (a 253-byte pod and node name, a 63-byte
// namespace and hostname), an IPv6 address, its uid, zone, hints and
// conditions is about 1 KiB of JSON. So a full slice with its metadata,
// copied Service labels and managed fields is about 100 KiB. 100 of them are
// about 10 MiB, which fits with room to spare; 500 were about 50 MiB, which
// a large cluster's listing reached. TestAKubernetesPageOfTheWorstCaseFits
// builds such a page. A cluster that raises --max-endpoints-per-slice makes
// larger slices, whose listing falls to smaller pages. Only a single slice
// over 16 MiB, some 16000 endpoints, cannot be listed.
const KubernetesPageSize = kubeapi.PageSize

// endpointSliceList is the part of a discovery.k8s.io/v1 EndpointSliceList
// a kubernetes source reads.
type endpointSliceList struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []endpointSlice `json:"items"`
}

type endpointSlice struct {
	Metadata struct {
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels"`
	} `json:"metadata"`
	AddressType string `json:"addressType"`
	Endpoints   []struct {
		Addresses  []string `json:"addresses"`
		Conditions struct {
			Ready *bool `json:"ready"`
		} `json:"conditions"`
		Hostname  string `json:"hostname"`
		NodeName  string `json:"nodeName"`
		TargetRef *struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		} `json:"targetRef"`
	} `json:"endpoints"`
	Ports []struct {
		Name string `json:"name"`
		Port *int   `json:"port"`
	} `json:"ports"`
}

// serviceNameLabel is the label an EndpointSlice names its Service by.
const serviceNameLabel = "kubernetes.io/service-name"

// RefreshKubernetes lists the EndpointSlices k selects from the API server
// of the cluster the process runs in, with the pod's service account. It
// uses the account's token, read again at every listing so a rotated one is
// used, and the cluster's CA, which must have signed the API server's
// certificate. The whole listing, every page of every namespace, takes at
// most timeout. A listing that falls to smaller pages is logged once at
// debug level, with the page size it fell to.
func RefreshKubernetes(ctx context.Context, k *model.KubernetesConfig, mapping map[string]string, limit int, timeout time.Duration, logger *slog.Logger) ([]Target, error) {
	portName, portNumber, _ := KubernetesPort(k)
	var out []Target
	seen := map[string]bool{}
	listing := InClusterListing{
		ServiceAccountDir: ServiceAccountDir.Get(),
		Group:             "/apis/discovery.k8s.io/v1", Resource: "endpointslices", What: "EndpointSlices", Namespaced: true,
		Namespaces: k.Namespaces, AllNamespaces: k.AllNamespaces, LabelSelector: k.LabelSelector,
		Timeout: timeout, PageSize: KubernetesPageSize, MaxPageBytes: MaxAnswerBytes,
		// Told once a path is listed, with the size it fell to.
		Smaller: func(path string, size int) {
			logger.Debug("a page of EndpointSlices was larger than a discovery answer may be; the listing asked for smaller pages", "path", path, "bytes", MaxAnswerBytes, "page_size", size)
		},
	}
	err := listing.List(ctx, func(where string, raw []byte) (string, error) {
		var list endpointSliceList
		if err := json.Unmarshal(raw, &list); err != nil {
			return "", fmt.Errorf("listing EndpointSlices at %s: not an EndpointSliceList: %w", where, err)
		}
		for i := range list.Items {
			if !kubernetesTakes(k, list.Items[i].AddressType) {
				continue
			}
			for _, d := range sliceTargets(&list.Items[i], portName, portNumber, k.IncludeNotReady) {
				if seen[d.Address] {
					continue
				}
				seen[d.Address] = true
				d.Labels = MapLabels(d.Labels, mapping)
				out = append(out, d)
				if len(out) > limit {
					return "", fmt.Errorf("the EndpointSlices hold more than the %d targets max_targets allows", limit)
				}
			}
		}
		return list.Metadata.Continue, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Address < out[j].Address })
	return out, nil
}

// sliceTargets are the targets of one EndpointSlice: each address of each
// endpoint, ready unless includeNotReady, at the port named portName or
// numbered portNumber, with the meta labels of the endpoint and the slice.
// A slice without that port has none.
func sliceTargets(s *endpointSlice, portName string, portNumber int, includeNotReady bool) []Target {
	port := 0
	for _, p := range s.Ports {
		if p.Port != nil && ((portName != "" && p.Name == portName) || (portNumber != 0 && *p.Port == portNumber)) {
			port, portName = *p.Port, p.Name
			break
		}
	}
	if port == 0 {
		return nil
	}
	base := map[string]string{
		"__meta_kubernetes_namespace":          s.Metadata.Namespace,
		"__meta_kubernetes_endpointslice_name": s.Metadata.Name,
		"__meta_kubernetes_endpoint_port_name": portName,
	}
	if s.AddressType != "" {
		base["__meta_kubernetes_endpointslice_address_type"] = s.AddressType
	}
	if service := s.Metadata.Labels[serviceNameLabel]; service != "" {
		base["__meta_kubernetes_service_name"] = service
	}
	// In the labels' order, so of two whose names one sanitized name stands
	// for, the same one wins at every refresh.
	for _, name := range model.SortedKeys(s.Metadata.Labels) {
		base["__meta_kubernetes_endpointslice_label_"+SanitizeLabelName(name)] = s.Metadata.Labels[name]
	}
	var out []Target
	for _, ep := range s.Endpoints {
		// The API leaves ready out when it is unknown, which is to be read
		// as ready.
		ready := ep.Conditions.Ready == nil || *ep.Conditions.Ready
		if !ready && !includeNotReady {
			continue
		}
		labels := make(map[string]string, len(base)+4)
		for name, value := range base {
			labels[name] = value
		}
		labels["__meta_kubernetes_endpoint_ready"] = strconv.FormatBool(ready)
		if ep.Hostname != "" {
			labels["__meta_kubernetes_endpoint_hostname"] = ep.Hostname
		}
		if ep.NodeName != "" {
			labels["__meta_kubernetes_node_name"] = ep.NodeName
		}
		if ep.TargetRef != nil && ep.TargetRef.Kind == "Pod" {
			labels["__meta_kubernetes_pod_name"] = ep.TargetRef.Name
		}
		for _, address := range ep.Addresses {
			out = append(out, Target{Address: net.JoinHostPort(address, strconv.Itoa(port)), Labels: labels})
		}
	}
	return out
}

// SanitizeLabelName writes every character a label name cannot hold as _,
// as Prometheus writes a Kubernetes label into a meta label's name.
func SanitizeLabelName(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			return r
		}
		return '_'
	}, name)
}

// DefaultAddressType is the addressType of the EndpointSlices a kubernetes
// source takes by default.
const DefaultAddressType = "IPv4"

var (
	// DNSLabel is a Kubernetes namespace's name.
	DNSLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	// PortName is the name of a Service's port.
	PortName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// CheckKubernetes checks a kubernetes source, an observer's of role when
// observer.
func CheckKubernetes(k *model.KubernetesConfig, refresh time.Duration, refreshText string, observer bool, role string) error {
	if k.AllNamespaces && len(k.Namespaces) > 0 {
		return errors.New("kubernetes sets both namespaces and all_namespaces; list namespaces, or take them all")
	}
	seen := map[string]bool{}
	for _, ns := range k.Namespaces {
		if !DNSLabel.MatchString(ns) || len(ns) > 63 {
			return fmt.Errorf("kubernetes.namespaces has %q, which is not a namespace's name", ns)
		}
		if seen[ns] {
			return fmt.Errorf("kubernetes.namespaces lists %q twice", ns)
		}
		seen[ns] = true
	}
	if err := CheckLabelSelector(k.LabelSelector); err != nil {
		return fmt.Errorf("kubernetes.label_selector %q: %w", k.LabelSelector, err)
	}
	switch {
	case observer && k.Port != "":
		return errors.New("kubernetes.port is set, but an observer's endpoints carry every port; a rule's match picks the port, such as port_name: metrics")
	case observer && Rules != nil && !slices.Contains(Rules.Roles(), cmp.Or(role, "endpointslice")):
		return fmt.Errorf("kubernetes.role %q is none of %s", role, strings.Join(Rules.Roles(), ", "))
	case observer && k.AddressType != "" && cmp.Or(role, "endpointslice") != "endpointslice":
		return fmt.Errorf("kubernetes.address_type is the endpointslice role's, not the %s role's", role)
	case !observer:
		if _, _, err := KubernetesPort(k); err != nil {
			return err
		}
	}
	switch k.AddressType {
	case "", "IPv4", "IPv6", "any":
	default:
		return fmt.Errorf("kubernetes.address_type %q must be IPv4, IPv6 or any", k.AddressType)
	}
	return CheckTimeout("kubernetes", k.Timeout, refresh, refreshText)
}

// MaxPortName is the most characters a port's name has: a Service's port
// names are DNS labels, which its EndpointSlices repeat. Only a container's
// port names are held to 15.
const MaxPortName = 63

// KubernetesPort is the port k's targets are at: its name, or its number.
func KubernetesPort(k *model.KubernetesConfig) (name string, number int, err error) {
	if n, convErr := strconv.Atoi(k.Port); convErr == nil {
		if n < 1 || n > 65535 {
			return "", 0, fmt.Errorf("kubernetes.port %d is not a port from 1 to 65535", n)
		}
		return "", n, nil
	}
	if !PortName.MatchString(k.Port) || len(k.Port) > MaxPortName {
		return "", 0, fmt.Errorf("kubernetes.port %q is neither a port's name, as the Service names it, nor its number", k.Port)
	}
	return k.Port, 0, nil
}

// kubernetesTakes reports whether k takes an EndpointSlice of addressType:
// every one with any, and otherwise the one family it names, IPv4 unless
// address_type says otherwise.
func kubernetesTakes(k *model.KubernetesConfig, addressType string) bool {
	want := k.AddressType
	if want == "" {
		want = DefaultAddressType
	}
	return want == "any" || addressType == want
}

var (
	// selectorKey is a label key: an optional DNS subdomain prefix and a
	// name of at most 63 characters.
	selectorKey = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	// selectorValue is a label value: empty, or as a key's name.
	selectorValue = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$`)
	// setRequirement is "key in (a, b)" or "key notin (a, b)".
	setRequirement = regexp.MustCompile(`^(\S+)\s+(in|notin)\s*\(([^()]*)\)$`)
)

// CheckLabelSelector refuses a label selector the API server would refuse,
// so the mistake is told at load rather than at every listing. A selector
// is a comma separated list of key, !key, key=value, key==value,
// key!=value, key in (values) and key notin (values).
func CheckLabelSelector(selector string) error {
	if strings.TrimSpace(selector) == "" {
		return nil
	}
	for _, req := range splitSelector(selector) {
		req = strings.TrimSpace(req)
		if req == "" {
			return errors.New("it has an empty requirement")
		}
		if m := setRequirement.FindStringSubmatch(req); m != nil {
			if !selectorKey.MatchString(m[1]) {
				return fmt.Errorf("%q is not a label key", m[1])
			}
			for _, v := range strings.Split(m[3], ",") {
				if !selectorValue.MatchString(strings.TrimSpace(v)) {
					return fmt.Errorf("%q is not a label value", strings.TrimSpace(v))
				}
			}
			continue
		}
		key, value, op := req, "", ""
		for _, candidate := range []string{"!=", "==", "="} {
			if k, v, found := strings.Cut(req, candidate); found {
				key, value, op = k, v, candidate
				break
			}
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if op == "" {
			key = strings.TrimSpace(strings.TrimPrefix(key, "!"))
		}
		if !selectorKey.MatchString(key) {
			return fmt.Errorf("%q is not a label key", key)
		}
		if !selectorValue.MatchString(value) {
			return fmt.Errorf("%q is not a label value", value)
		}
	}
	return nil
}

// splitSelector splits a selector at the commas outside parentheses.
func splitSelector(selector string) []string {
	var parts []string
	depth, start := 0, 0
	for i, c := range selector {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, selector[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, selector[start:])
}
