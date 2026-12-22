package fetch

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Path parameters let one collector serve targets whose paths differ by a
// value that only the scrape knows, such as a tenant, a region or an API
// version:
//
//	request:
//	  path: /api/{{param_tenant}}/v{{param_version:2}}/status
//
// Probed with /probe?target=...&collector=...&param_tenant=acme, this
// requests /api/acme/v2/status. A placeholder has exactly the name of the
// probe parameter that fills it. This way a configuration and the monitor
// that scrapes it can be read side by side.
//
// The syntax is chosen so that it never clashes with ${NAME}, the
// environment reference that --config.expand-env substitutes. Environment
// references are expanded once, as text, when the file is read. Path
// parameters are bound on every probe. The two compose:
// {{param_tenant:${DEFAULT_TENANT}}} takes its default from the environment
// and its value from the probe.
//
// `{{` always opens a placeholder in request.path. A path never needs
// literal double braces, and treating them as text would send an unfilled
// placeholder to the target. So anything after `{{` that is not a
// well-formed placeholder is rejected when the configuration is loaded.

// PathParamPrefix is shared by placeholders and the probe parameters that fill
// them. A probe parameter without it can never be a path parameter, so the two
// namespaces cannot collide with target, collector, path, method and the rest.
const PathParamPrefix = "param_"

// chainParamPrefix starts every parameter a chain fills in itself
// (chaintemplate.go). A placeholder of the collector's own written with it
// is refused at load, and a probe's parameter with it is not passed on.
const chainParamPrefix = PathParamPrefix + "_"

// PathParamName matches the name of a path parameter, PathParamPrefix
// followed by letters, digits and underscores.
var PathParamName = regexp.MustCompile(`^param_[A-Za-z0-9_]+$`)

// PathPlaceholder is one {{param_name}} or {{param_name:default}} in a path,
// or, in a request body, header or query value, the same with a |filter
// (requesttemplate.go).
type PathPlaceholder struct {
	Name       string
	Default    string
	HasDefault bool
	// Filter is how the value is written into a request body; empty is raw.
	Filter string
	// Clock is set for a clock placeholder, {{date}} and the rest
	// (clockplaceholders.go), whose Name is its text between the braces.
	Clock      *clockPlaceholder
	Start, End int // byte offsets of the whole placeholder, braces included
}

// HasPathParams is the cheap test every caller makes first, so a path with no
// placeholders takes exactly the code path it always did.
func HasPathParams(path string) bool {
	return strings.Contains(path, "{{")
}

// parsePathParams finds the placeholders in a path. The error names the
// problem precisely because it is reported at startup, against a file someone
// has to go and edit. In a path, `{{` always opens a placeholder.
func parsePathParams(path string) ([]PathPlaceholder, error) {
	return ParsePlaceholders("request.path", path, true, false)
}

// pathParamValues reads the path parameters from a probe's query string. A
// parameter given twice is an error rather than first-wins: which of two
// tenants a scrape was meant for is not something to guess.
func pathParamValues(values url.Values) (map[string]string, error) {
	var out map[string]string
	for key, given := range values {
		if !strings.HasPrefix(key, PathParamPrefix) {
			continue
		}
		if len(given) > 1 {
			return nil, fmt.Errorf("probe parameter %s is given %d times; give it once", key, len(given))
		}
		if out == nil {
			out = map[string]string{}
		}
		value := ""
		if len(given) == 1 {
			value = given[0]
		}
		out[key] = value
	}
	return out, nil
}

// bindPathParams resolves the placeholders in a path against the probe's
// parameters. It returns the path with each placeholder replaced by an
// opaque token, and the value for each token in order. The tokens survive
// path.Join, which would otherwise clean a value of ".." into a different
// path. They also let applyPathParams escape each value as a single segment
// afterwards.
//
// A value comes from the probe, else from the default, else it is an error.
// A request sent with an unfilled placeholder would reach a path nobody
// configured. An empty probe value counts as not given, so an empty monitor
// parameter falls back to the default instead of producing "//".
func bindPathParams(path string, params map[string]string) (string, []string, error) {
	placeholders, err := parsePathParams(path)
	if err != nil {
		return "", nil, err
	}
	return bindParsedPathParams(path, placeholders, params)
}

// bindParsedPathParams is bindPathParams for a path whose placeholders were
// found already (parsePathParams).
func bindParsedPathParams(path string, placeholders []PathPlaceholder, params map[string]string) (string, []string, error) {
	var b strings.Builder
	values := make([]string, 0, len(placeholders))
	previous := 0
	for i, p := range placeholders {
		value, err := placeholderValue("request.path", p, params)
		if err != nil {
			return "", nil, err
		}
		if err := checkPathParamValue(p.Name, value); err != nil {
			return "", nil, err
		}
		b.WriteString(path[previous:p.Start])
		b.WriteString(pathToken(i))
		values = append(values, value)
		previous = p.End
	}
	b.WriteString(path[previous:])
	return b.String(), values, nil
}

// checkPathParamValue checks the value of every path parameter, whoever
// gave it. "." and ".." are the two values that escaping cannot make safe.
// Both are legal in a path segment, and a server that resolves them would
// serve a different path than the one configured.
func checkPathParamValue(name, value string) error {
	if value == "." || value == ".." {
		return fmt.Errorf("path parameter %s must not be %q", name, value)
	}
	return nil
}

// pathToken marks where a bound value goes. NUL cannot occur in a configured
// path, and path.Join leaves it alone.
func pathToken(i int) string {
	return "\x00" + strconv.Itoa(i) + "\x00"
}

// applyPathParams substitutes the bound values into an escaped path that
// still carries the tokens. Each value is escaped as one path segment,
// whatever it holds. A "/" in it becomes %2F rather than a new segment, and
// a % in a value is a percent sign, never the start of an escape.
func applyPathParams(raw string, values []string) string {
	for i, value := range values {
		raw = strings.Replace(raw, pathToken(i), url.PathEscape(value), 1)
	}
	return raw
}

// CheckPathParams validates a probe's path parameters against the collector
// before anything is fetched. A missing value is then the caller's 400
// rather than a failed scrape of the target.
//
// A parameter that the path does not use is rejected too. It is almost
// always a misspelling, such as param_tenat for param_tenant. When the
// placeholder has a default, the misspelled scrape would otherwise succeed
// against the default tenant and report its numbers as the intended one's.
// A parameter that fills a label value of the collector counts as used
// (labelparams.go).
//
// The error names the places where a placeholder of the collector can
// stand. These are the places of its request type (RequestTemplates).
// Otherwise an operator might look in the wrong place: in the body of a
// graphite collector, which has none, or past the expressions that hold its
// placeholders.
func CheckPathParams(c *model.Collector, overrides RequestOverrides) error {
	unused, err := CheckRequestParams(c, overrides)
	if err != nil {
		return err
	}
	return unusedParamsError(c, overrides, unused)
}

// CheckPastedParams is CheckPathParams for a collector run on a response
// that was pasted, whose request is not made. A parameter that only the
// request needs may be missing, and is taken when given. The label values
// need theirs, as a probe's do.
func CheckPastedParams(c *model.Collector, overrides RequestOverrides) error {
	used := map[string]bool{}
	for _, p := range RequestParams(c) {
		used[p.Name] = true
	}
	if err := checkReaderParams(c, overrides, used); err != nil {
		return err
	}
	return unusedParamsError(c, overrides, paramsNotIn(overrides.Params, used))
}

// CheckReadThroughParams is CheckPathParams for a collector, reader, run on
// what the request of another, requester, answers. That request needs its
// parameters, and so do the label values of reader. The request of reader
// is not made and the label values of requester are not written, so neither
// needs one. Any parameter that requester takes may still be given, since
// the page offers them all.
func CheckReadThroughParams(requester, reader *model.Collector, overrides RequestOverrides) error {
	unused, err := CheckRequestParams(requester, overrides)
	if missing, ok := errors.AsType[*MissingParamError](err); ok && missing.Label {
		// Every placeholder of the request is bound before the labels are.
		used := map[string]bool{}
		for _, p := range RequestParams(requester) {
			used[p.Name] = true
		}
		useExpressionParams(requester, overrides.Params, used)
		unused, err = paramsNotIn(overrides.Params, used), nil
	}
	if err != nil {
		return err
	}
	used := map[string]bool{}
	if err := checkReaderParams(reader, overrides, used); err != nil {
		return err
	}
	return unusedParamsError(requester, overrides, slices.DeleteFunc(unused, func(name string) bool { return used[name] }))
}

// checkReaderParams binds the placeholders of c's label values, and notes
// in used the parameters that they and c's expressions take.
func checkReaderParams(c *model.Collector, overrides RequestOverrides, used map[string]bool) error {
	if c.LabelParams != nil {
		if err := checkLabelParams(c.LabelParams, overrides.Params, used); err != nil {
			return err
		}
	}
	useExpressionParams(c, overrides.Params, used)
	return nil
}

// paramsNotIn are the names of params that used does not have, sorted.
func paramsNotIn(params map[string]string, used map[string]bool) []string {
	var unused []string
	for _, name := range model.SortedKeys(params) {
		if !used[name] && !isClockParam(name) {
			unused = append(unused, name)
		}
	}
	return unused
}

// unusedParamsError refuses the parameters unused, which nothing of c
// takes; nil for none.
func unusedParamsError(c *model.Collector, overrides RequestOverrides, unused []string) error {
	if len(unused) == 0 {
		return nil
	}
	if overrides.PathSet {
		return fmt.Errorf("probe parameters %s are not used: the path probe parameter replaces request.path, and nothing else in the request and no label value of the collector names them", strings.Join(unused, ", "))
	}
	joined := strings.Join(unused, ", ")
	if rt := RequestTypeOf(c); rt != nil && rt.UnusedParams != nil {
		return rt.UnusedParams(c, overrides, joined)
	}
	return UnusedParamsIn(c, joined, fmt.Sprintf("its request.path (%q), body, header or query values or its label values", c.Request.Path))
}

// UnusedParamsIn is the refusal of the probe parameters unused, which no
// placeholder in places, the places a placeholder of the collector can
// stand in, names (RequestType.UnusedParams).
func UnusedParamsIn(c *model.Collector, unused, places string) error {
	// A collector whose expressions read $params has those as one more
	// place a parameter is named in.
	expressions := ""
	if c.ExpressionParams != nil {
		expressions = ", and no expression of its rules reads them as $params.<name>"
		if c.Transform.Type == "python" {
			expressions = ", and its script reads none of them as params[\"<name>\"]"
		}
	}
	return fmt.Errorf("probe parameters %s are not used by collector %q: no placeholder in %s names them%s", unused, c.Name, places, expressions)
}

// UnusedParamsInLabels is UnusedParamsIn of a type whose collectors have
// placeholders in their label values alone.
func UnusedParamsInLabels(c *model.Collector, _ RequestOverrides, unused string) error {
	return UnusedParamsIn(c, unused, "its label values")
}

// requestLabel is the URL that a per-request self-metric carries for a request.
// Path parameters stay as their placeholders. A value such as a tenant or an
// account is exactly what requestLabelURL already keeps out of labels, and
// one series per value would also be unbounded.
func requestLabel(target string, c *model.Collector, overrides RequestOverrides) (string, error) {
	u, err := buildRequestURL(target, c, overrides, false)
	if err != nil {
		return "", err
	}
	label := requestLabelURL(u)
	if !overrides.PathSet && HasPathParams(c.Request.Path) {
		label = strings.NewReplacer("%7B%7B", "{{", "%7D%7D", "}}").Replace(label)
	}
	return label, nil
}
