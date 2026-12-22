package rules

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// A from_annotations rule makes a target of a pod or a service that asks to
// be scraped by its annotations, as Prometheus's prometheus.io/scrape
// convention has it, under the rule's prefix:
//   - <prefix>scrape: "true" asks for it; without it there is no target.
//   - <prefix>collector names the collector, one of the rule's collectors.
//   - <prefix>port is the port: a pod's must be one it declares, by name or
//     number; a service's names the one of its ports to take, all of them
//     when left out.
//   - <prefix>interval is the target's interval.
//   - <prefix>param.<name> is the collector's parameter <name>.
//   - <prefix>path is the path, of a collector of the http request type.
//
// The target is the endpoint's own host and port, http://host:port for an
// http collector: annotations never set a URL, a host, credentials or
// labels. An annotation under the prefix of any other name, or one of
// these that is wrong, makes no target, and is the rule's error.

// annotationRule is a rule's from_annotations.
type annotationRule struct {
	Prefix     string   `yaml:"prefix"`
	Collectors []string `yaml:"collectors"`
}

// annotationPrefix is what a prefix may be: an annotation name's prefix,
// such as prometheus.io/ or pue.example.com/.
var annotationPrefix = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?/([A-Za-z0-9][A-Za-z0-9._-]*)?$`)

func (a *annotationRule) check(o *discovery.RuleOptions) error {
	if !annotationPrefix.MatchString(a.Prefix) {
		return fmt.Errorf("from_annotations prefix %q must be an annotation prefix ending in /, such as prometheus.io/", a.Prefix)
	}
	if len(a.Collectors) == 0 {
		return errors.New("from_annotations collectors must list the collectors an annotation may name")
	}
	for _, c := range a.Collectors {
		if _, ok := o.Collector(c); !ok {
			return fmt.Errorf("from_annotations collectors names %q, which is no collector of the configuration", c)
		}
	}
	return nil
}

// annotationsOf is the annotations of a pod or service endpoint.
func annotationsOf(e *discovery.Endpoint) map[string]string {
	switch e.Type {
	case TypePod:
		return e.Maps["pod.annotations"]
	case TypeService:
		return e.Maps["service.annotations"]
	}
	return nil
}

// asked is what an endpoint's annotations asked for.
type asked struct {
	collector, requestType, interval, path string
	port                                   string
	params                                 map[string]string
}

// errNotAsked says the endpoint did not ask to be scraped: no error, no
// target.
var errNotAsked = errors.New("not asked")

// read reads the endpoint's annotations under the prefix. errNotAsked says
// it did not ask to be scraped, or, of a service, that the annotations name
// another of its ports; any other error is a wrong annotation.
func (a *annotationRule) read(e *discovery.Endpoint, collectorOf func(string) (string, bool)) (*asked, error) {
	annotations := annotationsOf(e)
	if annotations[a.Prefix+"scrape"] != "true" {
		return nil, errNotAsked
	}
	out := &asked{params: map[string]string{}}
	for _, name := range model.SortedKeys(annotations) {
		key, ok := strings.CutPrefix(name, a.Prefix)
		if !ok {
			continue
		}
		value := annotations[name]
		switch {
		case key == "scrape":
		case key == "collector":
			out.collector = value
		case key == "port":
			out.port = value
		case key == "interval":
			out.interval = value
		case key == "path":
			out.path = value
		case strings.HasPrefix(key, "param."):
			out.params[strings.TrimPrefix(key, "param.")] = value
		default:
			return nil, fmt.Errorf("the annotation %s is none the rule reads: under %s it reads scrape, collector, port, interval, path and param.<name>", name, a.Prefix)
		}
	}
	if out.collector == "" {
		return nil, fmt.Errorf("the endpoint asks to be scraped but has no %scollector", a.Prefix)
	}
	if !slices.Contains(a.Collectors, out.collector) {
		return nil, fmt.Errorf("%scollector is %q, which is not one of the rule's collectors", a.Prefix, out.collector)
	}
	for name := range out.params {
		if !labelNameRE.MatchString(name) {
			return nil, fmt.Errorf("%sparam.%s names no parameter: a parameter's name is letters, digits and _", a.Prefix, name)
		}
	}
	out.requestType, _ = collectorOf(out.collector)
	switch {
	case out.path != "" && !strings.HasPrefix(out.path, "/"):
		return nil, fmt.Errorf("%spath %q must begin with /", a.Prefix, out.path)
	case out.path != "" && out.requestType != "http":
		return nil, fmt.Errorf("%spath is set, but the collector %s is of the %s request type, which takes no path", a.Prefix, out.collector, out.requestType)
	}
	switch e.Type {
	case TypePod:
		if out.port == "" {
			return nil, fmt.Errorf("a pod's annotations must give %sport, one of the ports it declares", a.Prefix)
		}
		number, ok := e.Maps["pod.ports"][out.port]
		if !ok {
			return nil, fmt.Errorf("%sport is %q, which the pod declares no port of", a.Prefix, out.port)
		}
		out.port = number
	case TypeService:
		if out.port != "" && out.port != e.Fields["port"] && out.port != e.Fields["port_name"] {
			return nil, errNotAsked
		}
		out.port = e.Fields["port"]
	}
	return out, nil
}

// labelNameRE is a label's or a parameter's name.
var labelNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// apply puts what the endpoint asked for into made's parts: the target, of
// the endpoint's host and the port, the collector, the parameters, the
// interval and an http collector's path.
func (s *asked) apply(e *discovery.Endpoint, probe bool, p *parts) {
	address := bracketed(e.Fields["host"]) + ":" + s.port
	switch {
	case s.requestType == "http" && probe:
		p.target = "http://" + address + s.path
	case s.requestType == "http":
		p.target = "http://" + address
		if s.path != "" {
			p.request = append(p.request, scalar("path"), scalar(s.path))
		}
	default:
		p.target = address
	}
	p.collector = s.collector
	p.interval = s.interval
	maps.Copy(p.params, s.params)
}

// scalar is a YAML string.
func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
