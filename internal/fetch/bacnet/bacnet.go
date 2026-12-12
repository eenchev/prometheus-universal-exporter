package bacnet

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/bacnetwire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The bacnet request type reads properties of a building's devices over
// BACnet/IP with ReadPropertyMultiple: a controller's temperatures and
// setpoints, a meter's power, whether a fan runs.
//
//	request:
//	  type: bacnet
//	  points:
//	    - name: zone_temp
//	      object: analog-input:3       # type:instance, the type by name or number
//	      property: present-value      # the default
//	    - name: fan_running
//	      object: binary-value:12
//
// The target is the device's address, host, host:port or bacnet://host:port,
// UDP port 47808. A device behind a BACnet router, as an MS/TP controller
// behind its IP router, is bacnet://router:47808/<network>:<mac>, its network
// number and its MAC address on it in hex. A scrape asks for the points in
// requests of points_per_request, each sent again every 3 seconds while no
// answer comes, and hands the transforms one JSON document with each
// point's value under its name: a number, true or false, text, a list of
// bits for a bit string, null for no value, or a list of them for a
// property of several values. An error the device answers for a point
// fails the scrape, naming the point.
//
// The answers are not segmented: a request whose answer would not fit one
// message is refused by the device, and a smaller points_per_request
// splits it. The type only reads, and needs nothing outside the standard
// library.

// BACnetConfig is a bacnet collector's own request keys.
type BACnetConfig struct {
	Points           []BACnetPoint `yaml:"points"`
	PointsPerRequest int           `yaml:"points_per_request,omitempty"`
}

// BACnetPoint is a point a bacnet collector reads: a property of an object.
type BACnetPoint struct {
	Name     string `yaml:"name"`
	Object   string `yaml:"object"`
	Property string `yaml:"property,omitempty"`
}

func bacnetRequest(c *model.Collector) BACnetConfig {
	own, _ := c.Request.Own.(BACnetConfig)
	return own
}

const (
	// bacnetTimeout bounds a scrape with no deadline of its own.
	bacnetTimeout = 10 * time.Second
	// bacnetResend is how long an answer is waited for before the request
	// is sent again, the standard's APDU timeout.
	bacnetResend          = 3 * time.Second
	bacnetMaxPoints       = 1000
	bacnetDefaultPerBatch = 20
	bacnetMaxPerBatch     = 100
	bacnetMaxDatagram     = 1500
)

// bacnetPorts are the schemes of a bacnet target and their default ports.
var bacnetPorts = map[string]int{"": bacnetwire.Port, "bacnet": bacnetwire.Port}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeBACnet,
		Counters: []fetch.TypeCounter{
			{Suffix: "requests_total", Help: "ReadPropertyMultiple requests this collector sent, each sent again counted."},
			{Suffix: "resends_total", Help: "Those of them sent again, the one before unanswered within 3 seconds."},
			{Suffix: "point_errors_total", Help: "Points a device answered with an error, such as unknown-object."},
		},
		Fields:       []string{"allowed_targets", "denied_targets"},
		Config:       BACnetConfig{},
		KeyRules:     bacnetKeyRules,
		Overrides:    []string{"timeout", fetch.PathParamPrefix},
		TargetFields: []string{"timeout"},
		Requester:    bacnetRequester{},
		JSONAnswer:   true,
		Stage:        "bacnet",
		TargetHint: func(*model.Collector) (string, string) {
			return "Device", "host, host:47808 or bacnet://router:47808/<network>:<mac>"
		},
		AnswerHint: "Paste the JSON document the exporter makes of the points read, as the Response of a run shows it",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, "its label values")
		},
		SchemaRule: func() map[string]any {
			return map[string]any{"required": []any{"points"}}
		},
	})
}

// bacnetRequester is the bacnet request type's Requester.
type bacnetRequester struct{}

// Validate checks a bacnet collector's request and fills in its defaults.
func (bacnetRequester) Validate(x *model.Collector) error {
	own := bacnetRequest(x)
	if len(own.Points) == 0 && !x.RequestNotMade {
		return fmt.Errorf("collector %q request.points is required for request.type bacnet: the properties the scrape reads", x.Name)
	}
	if len(own.Points) > bacnetMaxPoints {
		return fmt.Errorf("collector %q request.points has %d points, more than %d", x.Name, len(own.Points), bacnetMaxPoints)
	}
	if own.PointsPerRequest == 0 {
		own.PointsPerRequest = bacnetDefaultPerBatch
	}
	if own.PointsPerRequest < 1 || own.PointsPerRequest > bacnetMaxPerBatch {
		return fmt.Errorf("collector %q request.points_per_request %d is not from 1 to %d", x.Name, own.PointsPerRequest, bacnetMaxPerBatch)
	}
	names := map[string]bool{}
	points := make([]BACnetPoint, len(own.Points))
	for i, p := range own.Points {
		where := fmt.Sprintf("collector %q request.points[%d]", x.Name, i)
		if !model.ModbusReadName.MatchString(p.Name) {
			return fmt.Errorf("%s.name %q is not a name: letters, digits and _, not starting with a digit", where, p.Name)
		}
		if names[p.Name] {
			return fmt.Errorf("%s.name %q is another point's too", where, p.Name)
		}
		names[p.Name] = true
		if _, err := bacnetwire.ParseObject(p.Object); err != nil {
			return fmt.Errorf("%s.object: %w", where, err)
		}
		if p.Property == "" {
			p.Property = "present-value"
		}
		if _, err := bacnetwire.ParseProperty(p.Property); err != nil {
			return fmt.Errorf("%s.property: %w", where, err)
		}
		points[i] = p
	}
	own.Points = points
	x.Request.Own = own
	return nil
}

// bacnetTarget is a target: the address of the device, or of its router,
// and the device's routed address behind it.
type bacnetTarget struct {
	address fetch.NetAddress
	routed  bacnetwire.Address
}

func (t bacnetTarget) label() string {
	label := "bacnet://" + t.address.HostPort
	if t.routed.Routed() {
		label += "/" + t.routed.String()
	}
	return label
}

// parseTarget reads a target: host, host:port or bacnet://host:port, and
// /<network>:<mac> after it for a device behind a router.
func parseTarget(raw string) (bacnetTarget, error) {
	a, err := fetch.ParseNetTarget("bacnet", raw, bacnetPorts, true)
	if err != nil {
		return bacnetTarget{}, err
	}
	t := bacnetTarget{address: a}
	if rest := strings.TrimPrefix(a.Rest, "/"); rest != "" {
		if t.routed, err = bacnetwire.ParseAddress(rest); err != nil {
			return bacnetTarget{}, fmt.Errorf("target %q: %w", raw, err)
		}
	}
	return t, nil
}

// CheckTarget checks a bacnet collector's target.
func (bacnetRequester) CheckTarget(_ *model.Collector, target string, _ bool) error {
	_, err := parseTarget(target)
	return err
}

// Label is the url label of a bacnet request: bacnet://host:port, and the
// routed address after it.
func (bacnetRequester) Label(target string, _ *model.Collector, _ fetch.RequestOverrides) (string, error) {
	t, err := parseTarget(target)
	if err != nil {
		return "", err
	}
	return t.label(), nil
}

// Method is the http_method label of a bacnet request.
func (bacnetRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "READ" }

// Display renders a bacnet target for logs and labels.
func (bacnetRequester) Display(target string) string {
	return fetch.NetDisplay("bacnet", target, bacnetPorts, true)
}

// Fetch reads the points of a bacnet collector.
func (bacnetRequester) Fetch(ctx context.Context, raw string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	target, err := parseTarget(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, bacnetTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "bacnet", target.address.HostPort); err != nil {
		return nil, err
	}
	conn, lookup, err := fetch.DialUDP(ctx, target.address.HostPort)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	defer fetch.EndOnDone(ctx, conn.SetDeadline)()
	// The name's lookup is the first request's.
	fetch.TraceNextPhases(ctx, lookup)
	own := bacnetRequest(c)
	refs := make([]bacnetwire.Reference, len(own.Points))
	for i, p := range own.Points {
		object, _ := bacnetwire.ParseObject(p.Object)
		property, _ := bacnetwire.ParseProperty(p.Property)
		refs[i] = bacnetwire.Reference{Object: object, Property: property}
	}
	var invoke [1]byte
	_, _ = rand.Read(invoke[:])
	label := target.label()
	values := map[string]any{}
	for first := 0; first < len(refs); first += own.PointsPerRequest {
		last := min(first+own.PointsPerRequest, len(refs))
		var names []string
		for _, p := range own.Points[first:last] {
			names = append(names, p.Name)
		}
		fetch.TraceRequest(ctx, "READ", label, http.Header{"Bacnet-Points": {strings.Join(names, " ")}}, "", false)
		invoke[0]++
		results, sent, err := readBatch(ctx, conn, target.routed, invoke[0], refs[first:last])
		fetch.CountType(ctx, "requests_total", "", uint64(sent)) // #nosec G115 -- a few
		fetch.CountType(ctx, "resends_total", "", uint64(max(sent-1, 0)))
		if err == nil {
			err = bacnetValues(ctx, values, own.Points[first:last], refs[first:last], results)
		}
		if err != nil {
			err = fmt.Errorf("points %d to %d of %s: %w", first, last-1, label, err)
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		fetch.TraceOutcome(ctx, fmt.Sprintf("%d values after %d sent", last-first, sent))
	}
	body, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	fetch.TraceFacts(ctx, fetch.IntFact("bacnet.points", len(values)))
	return fetch.JSONBody(body, raw, c, start), nil
}

// readBatch sends a ReadPropertyMultiple of refs to the device, again
// every bacnetResend while no answer comes, and reads datagrams until its
// answer comes or ctx ends. It returns how many times it sent it.
func readBatch(ctx context.Context, conn net.Conn, to bacnetwire.Address, invoke byte, refs []bacnetwire.Reference) ([]bacnetwire.Result, int, error) {
	request := bacnetwire.ReadPropertyMultiple(to, invoke, refs)
	buf := make([]byte, bacnetMaxDatagram)
	for sent := 1; ; sent++ {
		if _, err := conn.Write(request); err != nil {
			return nil, sent, fetch.NetFailure(ctx, fmt.Errorf("sending the request: %w", err))
		}
		if err := fetch.ReadDeadline(ctx, conn, time.Now().Add(bacnetResend)); err != nil {
			return nil, sent, err
		}
		for {
			n, err := conn.Read(buf)
			if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil {
				break // sent again
			}
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) {
					err = fmt.Errorf("no answer to %d requests sent: %w", sent, err)
				}
				return nil, sent, fetch.NetFailure(ctx, err)
			}
			answer, err := bacnetwire.Parse(buf[:n])
			if errors.Is(err, bacnetwire.ErrNotBACnet) {
				continue
			}
			if err != nil {
				return nil, sent, err
			}
			if answer.InvokeID != invoke || to.Routed() && answer.From.String() != to.String() {
				continue // an answer to another request, or of another device
			}
			results, err := answer.Results(invoke)
			return results, sent, err
		}
	}
}

// bacnetValues puts each point's value into values, one value, null for
// none, or a list of several. A point the device answered with an error
// fails the scrape.
func bacnetValues(ctx context.Context, values map[string]any, points []BACnetPoint, refs []bacnetwire.Reference, results []bacnetwire.Result) error {
	if len(results) != len(refs) {
		return fmt.Errorf("the device answered %d results to %d points asked", len(results), len(refs))
	}
	for i, r := range results {
		p := points[i]
		if r.Reference != refs[i] {
			return fmt.Errorf("result %d is of %s %s, not of point %s, %s %s", i, r.Reference.Object, bacnetwire.PropertyName(r.Reference.Property), p.Name, p.Object, p.Property)
		}
		where := fmt.Sprintf("point %s (%s %s)", p.Name, p.Object, p.Property)
		if r.Err != nil {
			fetch.CountType(ctx, "point_errors_total", "", 1)
			return fmt.Errorf("%s: the device answered %w", where, r.Err)
		}
		switch len(r.Values) {
		case 0:
			values[p.Name] = nil
		case 1:
			values[p.Name] = r.Values[0]
		default:
			values[p.Name] = r.Values
		}
	}
	return nil
}

// bacnetKeyRules is what the configuration schema says of a bacnet
// collector's own keys.
func bacnetKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"points":             {"minItems": 1, "maxItems": bacnetMaxPoints, "description": "bacnet, required: the properties a scrape reads, each a point whose value the document holds under its name. See docs/BACNET.md#points."},
		"points[]":           {"required": []string{"name", "object"}},
		"points[].name":      {"pattern": model.ModbusReadName.String(), "description": "The name the value is put under in the document: letters, digits and _, not starting with a digit, unique among the collector's points."},
		"points[].object":    {"pattern": `^[a-z0-9-]+:[0-9]+$`, "description": "The object, type:instance, the type by its name, such as analog-input, binary-value or device, or its number: " + strings.Join(bacnetwire.ObjectTypeNames(), ", ") + "."},
		"points[].property":  {"pattern": `^([a-z0-9-]+)?$`, "description": "The property read, present-value when left out, by its name or number: " + strings.Join(bacnetwire.PropertyNames(), ", ") + "."},
		"points_per_request": {"minimum": 1, "maximum": bacnetMaxPerBatch, "description": "bacnet: how many points one ReadPropertyMultiple asks for, " + strconv.Itoa(bacnetDefaultPerBatch) + " when left out; lower it for a device whose answer would not fit one message."},
	}
}
