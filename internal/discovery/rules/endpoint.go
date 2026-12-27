package rules

import (
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The endpoint types.
const (
	TypePod     = "pod"
	TypePort    = "port"
	TypeService = "service"
	TypeNode    = "node"
	TypeDNS     = discovery.EndpointTypeDNS
	TypeGroup   = "group"
)

// The kubernetes roles.
const (
	RolePod           = "pod"
	RoleEndpointSlice = "endpointslice"
	RoleService       = "service"
	RoleNode          = "node"
)

// Roles are the kubernetes roles, endpointslice the default.
var Roles = []string{RolePod, RoleEndpointSlice, RoleService, RoleNode}

// shape is what an endpoint of one type, from one kind and role of
// observer, has: its scalar fields and its map fields, by path.
type shape struct {
	kind, role, typ string
	scalars, maps   []string
}

// shapes are every endpoint an observer may give. A port of the pod role and
// a port of the endpointslice role are both of type port, with other fields.
var shapes = []shape{
	{discovery.KindKubernetes, RolePod, TypePod,
		[]string{"address", "host", "namespace", "pod.name", "pod.uid", "pod.phase", "pod.ready", "node"},
		[]string{"pod.labels", "pod.annotations", "pod.ports"}},
	{discovery.KindKubernetes, RolePod, TypePort,
		[]string{"address", "host", "port", "port_name", "protocol", "namespace", "pod.name", "pod.uid", "pod.phase", "pod.ready", "container", "node"},
		[]string{"pod.labels", "pod.annotations"}},
	{discovery.KindKubernetes, RoleEndpointSlice, TypePort,
		[]string{"address", "host", "port", "port_name", "protocol", "namespace", "service.name", "pod.name", "node", "ready"},
		[]string{"slice.labels"}},
	{discovery.KindKubernetes, RoleService, TypeService,
		[]string{"address", "host", "port", "port_name", "protocol", "namespace", "service.name", "service.type"},
		[]string{"service.labels", "service.annotations"}},
	{discovery.KindKubernetes, RoleNode, TypeNode,
		[]string{"address", "host", "port", "node.name"},
		[]string{"node.labels", "node.annotations"}},
	{discovery.KindDNSSD, "", TypeDNS,
		[]string{"address", "host", "port", "dns.name", "dns.srv_target", "dns.srv_port"}, nil},
	{discovery.KindFileSD, "", TypeGroup, []string{"address", "host", "port"}, []string{"labels"}},
	{discovery.KindHTTPSD, "", TypeGroup, []string{"address", "host", "port"}, []string{"labels"}},
}

// numberFields and boolFields are the scalar fields a when program reads as
// numbers and booleans; every other one is a string.
var (
	numberFields = map[string]bool{"port": true, "dns.srv_port": true}
	boolFields   = map[string]bool{"ready": true, "pod.ready": true}
)

// shapesOf are the shapes the observer gives.
func shapesOf(o discovery.Observer) []shape {
	role := o.Role
	if o.Kind == discovery.KindKubernetes && role == "" {
		role = RoleEndpointSlice
	}
	var out []shape
	for _, s := range shapes {
		if s.kind == o.Kind && s.role == role {
			out = append(out, s)
		}
	}
	return out
}

// defines says the shape has a field at path: a scalar, a map, or a key of
// a map.
func (s shape) defines(path string) bool {
	if slices.Contains(s.scalars, path) || slices.Contains(s.maps, path) {
		return true
	}
	for _, m := range s.maps {
		if strings.HasPrefix(path, m+".") && len(path) > len(m)+1 {
			return true
		}
	}
	return false
}

// lookup is the endpoint's value at path, a scalar's text or a map's key's
// value, and whether it has one.
func lookup(e *discovery.Endpoint, path string) (string, bool) {
	if v, ok := e.Fields[path]; ok {
		return v, true
	}
	for name, m := range e.Maps {
		if key, ok := strings.CutPrefix(path, name+"."); ok {
			v, has := m[key]
			return v, has
		}
	}
	return "", false
}

// shownValue is the endpoint's value at path as an explanation or an error
// shows it: withheld when the path is a key of one of its maps whose name
// reads as a credential, such as pod.annotations.example.com/db-password,
// and with what reads as a credential in it masked otherwise
// (fetch.RedactText).
func shownValue(e *discovery.Endpoint, path, value string) string {
	for name := range e.Maps {
		if key, ok := strings.CutPrefix(path, name+"."); ok && fetch.CredentialName(key) {
			return fetch.Redacted
		}
	}
	return fetch.RedactText(value)
}

// document is the endpoint as a when program reads it: type, key and
// observer, and each field at its path, numbers and booleans as such and
// maps as objects.
func document(e *discovery.Endpoint) map[string]any {
	doc := map[string]any{"type": e.Type, "key": e.Key, "observer": e.Observer}
	put := func(path string, v any) {
		parts := strings.Split(path, ".")
		at := doc
		for _, p := range parts[:len(parts)-1] {
			next, ok := at[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				at[p] = next
			}
			at = next
		}
		at[parts[len(parts)-1]] = v
	}
	for path, text := range e.Fields {
		var v any = text
		switch {
		case numberFields[path]:
			if n, err := strconv.Atoi(text); err == nil {
				v = n
			}
		case boolFields[path]:
			if b, err := strconv.ParseBool(text); err == nil {
				v = b
			}
		}
		put(path, v)
	}
	for path, m := range e.Maps {
		obj := make(map[string]any, len(m))
		for k, v := range m {
			obj[k] = v
		}
		put(path, obj)
	}
	return doc
}

// withAddress sets the address, host and port fields of host and port, the
// address with an IPv6 host in brackets; a port of 0 leaves the port out.
func withAddress(fields map[string]string, host string, port int) {
	fields["host"] = host
	if port == 0 {
		fields["address"] = bracketed(host)
		return
	}
	fields["port"] = strconv.Itoa(port)
	fields["address"] = net.JoinHostPort(host, strconv.Itoa(port))
}

// bracketed is host, in brackets when it is an IPv6 address.
func bracketed(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// shardKeyOf is the endpoint's key without its port: what shard_key:
// endpoint allocates by, so every port of one pod, say, goes to one replica.
func shardKeyOf(key string) string {
	whole := key
	key, _ = samePortOverTCP(key)
	i := strings.LastIndexByte(key, ':')
	if i < 0 || strings.LastIndexByte(key, ']') > i {
		return whole
	}
	if _, err := strconv.Atoi(key[i+1:]); err != nil {
		return whole
	}
	return key[:i]
}

// sampleEndpoint stands for an endpoint of the shape when a rule is checked
// at load: an address of TEST-NET-1 (RFC 5737), which reaches nothing, at
// port 9100, or a service's name, and "sample" for every other field. Its
// maps are empty, and lookupSample reads any key of an empty map.
func sampleEndpoint(s shape) *discovery.Endpoint {
	e := &discovery.Endpoint{Type: s.typ, Key: "sample", Observer: "sample", Fields: map[string]string{}, Maps: map[string]map[string]string{}}
	for _, f := range s.scalars {
		switch {
		case numberFields[f]:
			e.Fields[f] = "9100"
		case boolFields[f]:
			e.Fields[f] = "true"
		default:
			e.Fields[f] = "sample"
		}
	}
	host := "192.0.2.1"
	if s.typ == TypeService {
		host = "svc.ns.svc"
	}
	port := 9100
	if s.typ == TypePod {
		port = 0
	}
	withAddress(e.Fields, host, port)
	for _, m := range s.maps {
		e.Maps[m] = map[string]string{}
	}
	return e
}

// lookupSample is lookup of a sample endpoint, but any key of a map left
// empty is "sample", and a pod's port of any name 9100.
func lookupSample(e *discovery.Endpoint, path string) (string, bool) {
	if v, ok := lookup(e, path); ok {
		return v, true
	}
	for name, m := range e.Maps {
		if _, ok := strings.CutPrefix(path, name+"."); ok && len(m) == 0 {
			if name == "pod.ports" {
				return "9100", true
			}
			return "sample", true
		}
	}
	return "", false
}
