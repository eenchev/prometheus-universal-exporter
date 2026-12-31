package exporter

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// OTLP is emitted using the standard OTLP/HTTP JSON representation. Keeping
// this optional avoids making the Prometheus scrape path depend on a collector,
// while allowing both probe output and exporter self-health to be forwarded.
type otlpPayload struct {
	ResourceMetrics []otlpResourceMetrics `json:"resourceMetrics"`
}

type otlpResourceMetrics struct {
	Resource     otlpResource       `json:"resource"`
	ScopeMetrics []otlpScopeMetrics `json:"scopeMetrics"`
}

type otlpResource struct {
	Attributes []otlpAttribute `json:"attributes,omitempty"`
}

type otlpScopeMetrics struct {
	Scope   otlpScope    `json:"scope"`
	Metrics []otlpMetric `json:"metrics"`
}

type otlpScope struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type otlpAttribute struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpValue struct {
	StringValue string   `json:"stringValue,omitempty"`
	DoubleValue *float64 `json:"doubleValue,omitempty"`
	IntValue    string   `json:"intValue,omitempty"`
	BoolValue   *bool    `json:"boolValue,omitempty"`
}

type otlpMetric struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Unit        string         `json:"unit,omitempty"`
	Gauge       *otlpGauge     `json:"gauge,omitempty"`
	Sum         *otlpSum       `json:"sum,omitempty"`
	Histogram   *otlpHistogram `json:"histogram,omitempty"`
	Summary     *otlpSummary   `json:"summary,omitempty"`
	// ExponentialHistogram carries the exporter's own durations under
	// otlp.exponential_histograms; nothing a target answers has one.
	ExponentialHistogram *otlpExponentialHistogram `json:"exponentialHistogram,omitempty"`
}

// otlpCumulative is AGGREGATION_TEMPORALITY_CUMULATIVE as OTLP/JSON writes
// it: an enum is its number there, which the OTLP specification's JSON
// encoding requires, not its name, which some receivers refuse.
const otlpCumulative = 2

type otlpHistogram struct {
	DataPoints             []otlpHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                      `json:"aggregationTemporality"`
}

// otlpHistogramDataPoint is one series of a histogram. OTLP bucket counts
// are per bucket, not cumulative like Prometheus buckets. There is one more
// count than there are bounds: the last count covers everything above the
// highest bound, which is Prometheus's +Inf bucket.
type otlpHistogramDataPoint struct {
	Attributes        []otlpAttribute `json:"attributes,omitempty"`
	StartTimeUnixNano string          `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string          `json:"timeUnixNano"`
	Count             string          `json:"count"`
	Sum               *otlpDouble     `json:"sum,omitempty"`
	BucketCounts      []string        `json:"bucketCounts"`
	ExplicitBounds    []otlpDouble    `json:"explicitBounds"`
	Exemplars         []otlpExemplar  `json:"exemplars,omitempty"`
}

// otlpExemplar is an exemplar of a histogram's or a sum's point
// (model.Exemplar): its time, its value, the trace and the span it was
// observed in, hex as OTLP/JSON writes ids, and its other labels as
// filtered attributes.
type otlpExemplar struct {
	FilteredAttributes []otlpAttribute `json:"filteredAttributes,omitempty"`
	TimeUnixNano       string          `json:"timeUnixNano"`
	AsDouble           otlpDouble      `json:"asDouble"`
	SpanID             string          `json:"spanId,omitempty"`
	TraceID            string          `json:"traceId,omitempty"`
}

// otlpTraceIDLabel and otlpSpanIDLabel are the labels of a target's exemplar
// that OTLP carries as the exemplar's trace and span, when they are ids: 32
// and 16 hex digits, as OpenTelemetry's and Prometheus' clients write them,
// not all zeros, which OpenTelemetry takes for no id (otlpID).
var (
	otlpTraceIDLabel = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
	otlpSpanIDLabel  = regexp.MustCompile(`^[0-9a-fA-F]{16}$`)
)

// otlpID is whether value is an id that re matches and that is not all zeros.
func otlpID(re *regexp.Regexp, value string) bool {
	return re.MatchString(value) && strings.Trim(value, "0") != ""
}

// otlpWritable says t is a time since 1970 whose nanoseconds a 64-bit
// number holds, up to the year 2262. Another, as a target that writes an
// exemplar's time in milliseconds gives, would come out negative or of
// another year, and a receiver refuses a whole request for a negative one.
func otlpWritable(t time.Time) bool {
	return t.Unix() >= 0 && t.Unix() < math.MaxInt64/int64(time.Second)
}

// otlpExemplarOf is x as an OTLP point carries it, at the point's time at
// when x has none, or one that OTLP cannot write. A target's trace_id and span_id labels are its trace and
// span when they read as ids, and attributes otherwise, as its other labels
// are.
func otlpExemplarOf(x *model.Exemplar, at string) otlpExemplar {
	out := otlpExemplar{TimeUnixNano: at, AsDouble: otlpDouble(x.Value), SpanID: x.SpanID, TraceID: x.TraceID}
	if otlpWritable(x.Time) {
		out.TimeUnixNano = strconv.FormatInt(x.Time.UnixNano(), 10)
	}
	for _, name := range model.SortedKeys(x.Labels) {
		value := x.Labels[name]
		switch {
		case name == "trace_id" && out.TraceID == "" && otlpID(otlpTraceIDLabel, value):
			out.TraceID = strings.ToLower(value)
		case name == "span_id" && out.SpanID == "" && otlpID(otlpSpanIDLabel, value):
			out.SpanID = strings.ToLower(value)
		default:
			out.FilteredAttributes = append(out.FilteredAttributes, otlpAttribute{Key: name, Value: otlpValue{StringValue: value}})
		}
	}
	return out
}

// otlpExemplars are a histogram's exemplars as OTLP points carry them, nil
// for none.
func otlpExemplars(h *model.Histogram, at string) []otlpExemplar {
	var out []otlpExemplar
	for _, x := range histogramExemplars(h) {
		out = append(out, otlpExemplarOf(x, at))
	}
	return out
}

type otlpExponentialHistogram struct {
	DataPoints             []otlpExponentialHistogramDataPoint `json:"dataPoints"`
	AggregationTemporality int                                 `json:"aggregationTemporality"`
}

// otlpExponentialHistogramDataPoint is one series of an exponential
// histogram (model.ExponentialHistogram). It holds the scale, the count of
// the zero bucket, and the per-bucket counts of the positive buckets from
// the bucket numbered offset on. The exporter's durations are never
// negative, so there are no negative buckets. The zero bucket holds exact
// zeros only, which is the zero threshold OTLP assumes when it is omitted.
// min and max are omitted for a histogram that has observed nothing, since
// it has none.
type otlpExponentialHistogramDataPoint struct {
	Attributes        []otlpAttribute    `json:"attributes,omitempty"`
	StartTimeUnixNano string             `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string             `json:"timeUnixNano"`
	Count             string             `json:"count"`
	Sum               *otlpDouble        `json:"sum,omitempty"`
	Scale             int32              `json:"scale"`
	ZeroCount         string             `json:"zeroCount"`
	Positive          otlpExponentialSet `json:"positive"`
	Min               *otlpDouble        `json:"min,omitempty"`
	Max               *otlpDouble        `json:"max,omitempty"`
	Exemplars         []otlpExemplar     `json:"exemplars,omitempty"`
}

type otlpExponentialSet struct {
	Offset       int32    `json:"offset"`
	BucketCounts []string `json:"bucketCounts"`
}

type otlpSummary struct {
	DataPoints []otlpSummaryDataPoint `json:"dataPoints"`
}

type otlpSummaryDataPoint struct {
	Attributes        []otlpAttribute     `json:"attributes,omitempty"`
	StartTimeUnixNano string              `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string              `json:"timeUnixNano"`
	Count             string              `json:"count"`
	Sum               otlpDouble          `json:"sum"`
	QuantileValues    []otlpQuantileValue `json:"quantileValues,omitempty"`
}

type otlpQuantileValue struct {
	Quantile otlpDouble `json:"quantile"`
	Value    otlpDouble `json:"value"`
}

// otlpDouble is a double as the protobuf JSON mapping writes it: a number, or
// "NaN", "Infinity" or "-Infinity", which JSON numbers cannot express. A
// passed-through NaN would otherwise fail the encoding of the whole export.
type otlpDouble float64

func (d otlpDouble) MarshalJSON() ([]byte, error) {
	v := float64(d)
	switch {
	case math.IsNaN(v):
		return []byte(`"NaN"`), nil
	case math.IsInf(v, 1):
		return []byte(`"Infinity"`), nil
	case math.IsInf(v, -1):
		return []byte(`"-Infinity"`), nil
	}
	return []byte(strconv.FormatFloat(v, 'g', -1, 64)), nil
}

// UnmarshalJSON reads what MarshalJSON writes.
func (d *otlpDouble) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case `"NaN"`:
		*d = otlpDouble(math.NaN())
		return nil
	case `"Infinity"`:
		*d = otlpDouble(math.Inf(1))
		return nil
	case `"-Infinity"`:
		*d = otlpDouble(math.Inf(-1))
		return nil
	}
	v, err := strconv.ParseFloat(strings.Trim(string(b), `"`), 64)
	*d = otlpDouble(v)
	return err
}

type otlpGauge struct {
	DataPoints []otlpNumberDataPoint `json:"dataPoints"`
}

type otlpSum struct {
	DataPoints             []otlpNumberDataPoint `json:"dataPoints"`
	AggregationTemporality int                   `json:"aggregationTemporality"`
	IsMonotonic            bool                  `json:"isMonotonic"`
}

type otlpNumberDataPoint struct {
	Attributes        []otlpAttribute `json:"attributes,omitempty"`
	StartTimeUnixNano string          `json:"startTimeUnixNano,omitempty"`
	TimeUnixNano      string          `json:"timeUnixNano"`
	AsDouble          *otlpDouble     `json:"asDouble,omitempty"`
	AsInt             string          `json:"asInt,omitempty"`
	// Exemplars are a counter's, which a sum's point carries.
	Exemplars []otlpExemplar `json:"exemplars,omitempty"`
}

// otlpResourceIdentity is the OTLP resource a metric set belongs to. Static
// targets may each declare their own service name and resource attributes, so
// one export can carry several resources.
type otlpResourceIdentity struct {
	ServiceName string
	Attributes  map[string]string
}

// otlpResourceSet pairs a drained metric set with the resource it belongs to.
// seqs, set by drainOTLP, holds each metric's place in the queue, so a failed
// export queues it again with its age.
type otlpResourceSet struct {
	Identity otlpResourceIdentity
	Set      model.MetricSet
	seqs     []int64
	// otelNames says the export names its metrics as OpenTelemetry does
	// (otlp.metric_names: otel, otlpNameOf); set where an export's
	// metrics are made, from the configuration it is made under.
	otelNames bool
}

// key is what tells the resource from every other (otlpKey): its service
// name, and each attribute's name and value. Pending metrics are grouped by
// it, and the resources of an export are in the order of their keys.
func (r otlpResourceIdentity) key() string {
	return otlpKey("", r.Attributes, r.ServiceName)
}

func (r otlpResourceIdentity) attributes() []otlpAttribute {
	out := []otlpAttribute{{Key: "service.name", Value: otlpValue{StringValue: r.ServiceName}}}
	for _, name := range model.SortedKeys(r.Attributes) {
		out = append(out, otlpAttribute{Key: name, Value: otlpValue{StringValue: r.Attributes[name]}})
	}
	return out
}

// defaultResourceIdentity is the exporter-wide resource used for probe output
// and self-health metrics. A resource attribute set to "" is omitted, just as
// a transform.labels value set to "" omits the label. The resource carries no
// empty attributes.
//
// With otlp.exporter_instance on, it also carries the replica's name, and so
// does every resource built from it: a static target's (targetResource), the
// log records' (otlplogs.go) and the Collectors page's (debugotlp.go). Like any
// attribute, it is part of the resource's identity (key). The configuration
// check filled in its value and rejected an attribute with that name
// elsewhere on the resource (config.checkExporterInstance). An exporter that
// could not read its host name never gets here.
func defaultResourceIdentity(cfg model.OTLPConfig) otlpResourceIdentity {
	identity := otlpResourceIdentity{ServiceName: cfg.ServiceName, Attributes: map[string]string{}}
	for key, value := range cfg.ResourceAttributes {
		if value != "" {
			identity.Attributes[key] = value
		}
	}
	if e := cfg.ExporterInstance; e.Enabled && e.Attribute != "" && e.Value != "" {
		identity.Attributes[e.Attribute] = e.Value
	}
	return identity
}
