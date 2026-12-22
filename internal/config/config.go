package config

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// namePattern is what a collector's and a label's name may look like.
var namePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// Validate checks a configuration and fills in its defaults. It reports
// every mistake it finds, one per line, in the order of the collectors and
// their rules (model.Problems), so a configuration with several mistakes can
// be fixed in one pass. Within one collector, the checks that later checks
// build on (the request, limits, formats and error policies) stop that
// collector at the first mistake. Its metric rules are then each checked in
// full.
func Validate(c *model.Config) error {
	return validate(c, loadOptions{})
}

// validate is Validate with options. namedFilesUnread (WithoutNamedFiles)
// leaves unopened the files the configuration names: the TLS files of
// otlp.tls, the files of web.basic_auth, and the descriptor files of grpc
// collectors. The method and messages of those collectors are then not
// checked against the files. Every other check is made. exporterInstance
// (WithExporterInstanceName) is the value otlp.exporter_instance takes when
// it is left out.
func validate(c *model.Config, options loadOptions) error {
	namedFilesUnread := options.namedFilesUnread
	if len(c.Collectors) == 0 {
		if len(c.CollectorFiles) > 0 {
			return errors.New("no collectors: neither collectors nor the files collector_files matched define any")
		}
		return errors.New("collectors must not be empty")
	}
	var errs []error
	denied := c.DeniedTargets
	if err := fetch.CheckDeniedTargets(denied); err != nil {
		errs, denied = append(errs, err), nil
	}
	seen := map[string]bool{}
	for i := range c.Collectors {
		x := &c.Collectors[i]
		fetch.MergeDeniedTargets(x, denied)
		// A problem with a collector that a collector file defines names
		// that file, which is the one to edit.
		file := collectorFileOf(c, x.Name)
		if err := checkCollectorName(x); err != nil {
			errs = append(errs, inCollectorFile(file, err))
		}
		if seen[x.Name] {
			errs = append(errs, fmt.Errorf("duplicate collector %q", x.Name))
			continue
		}
		seen[x.Name] = true
		if namedFilesUnread {
			x.DescriptorFilesUnread = true
		}
		warned := len(c.Warnings)
		errs = append(errs, inCollectorFile(file, withDefaultsNoted(validateCollector(c, x), x)))
		for j := warned; j < len(c.Warnings); j++ {
			c.Warnings[j] = defaultsNoted(c.Warnings[j], x)
		}
	}
	errs = append(errs, fetch.ValidateHostRateLimits(c.RateLimits), validateWebAuthSettings(c, namedFilesUnread), validateSelfMetricTypes(c.Web.SelfMetrics.Groups.Types), validateOTLP(&c.OTLP, options))
	errs = append(errs, validateSecretStores(c))
	if err := model.JoinProblems(errs...); err != nil {
		return err
	}
	// Every expression compiled once, and each stays compiled as long as the
	// configuration is in force, however many it has.
	expr.ReserveExpressions(expressionCount(c))
	return nil
}

// checkCollectorName refuses a collector whose name is not one a probe can
// ask for, and Prometheus label values and metric names can carry.
func checkCollectorName(x *model.Collector) error {
	if !namePattern.MatchString(x.Name) {
		return fmt.Errorf("collector %q has invalid name", x.Name)
	}
	return nil
}

// expressionCount is how many expressions the configuration's rules and
// transforms hold, which bounds how many compiled programs it needs.
func expressionCount(c *model.Config) int {
	n := 0
	for i := range c.Collectors {
		x := &c.Collectors[i]
		n += len(x.Transform.Include) + len(x.Transform.Exclude)
		for _, rule := range x.Metrics {
			n += 2 + len(rule.Labels)
		}
	}
	return n
}

// validateCollector checks one collector and fills in its defaults, in the
// order its settings are read: the request, the limits, the cache and the
// names, the response and its transform, the error policies, the metric
// rules, and the derived series.
func validateCollector(c *model.Config, x *model.Collector) error {
	if err := fetch.ValidateRequest(x); err != nil {
		return err
	}
	// The label value placeholders are read before checkPlaceholdersAreFilled,
	// which refuses a placeholder that nothing fills and needs to know which
	// values are filled. They are kept with the collector for its probes.
	labels, err := fetch.ParseLabelParams(x, func(index int) string { return transform.RuleName(&x.Metrics[index], index) })
	if err != nil {
		return err
	}
	x.LabelParams = labels
	x.ExpressionParams = fetch.ParseExpressionParams(x)
	x.TransformClock = fetch.TransformClockUseOf(x)
	// Its requests are timed only when a rule or script reads the timings.
	x.TimingsUnread = !transform.ReadsTimings(x)
	if err := checkPlaceholdersAreFilled(x); err != nil {
		return err
	}
	if err := checkLimitValues(x); err != nil {
		return err
	}
	applyLimitDefaults(&x.Limits)
	if err := validateCache(x); err != nil {
		return err
	}
	if err := transform.ValidateNameEscaping(x); err != nil {
		return err
	}
	if x.MaxConcurrentProbes < 0 {
		return fmt.Errorf("collector %q max_concurrent_probes must not be negative", x.Name)
	}
	if err := validateFailureBackoff(x); err != nil {
		return err
	}
	for _, id := range x.Lint.Ignore {
		if !slices.Contains(model.LintRules, id) {
			return fmt.Errorf("collector %q lint.ignore has unknown rule %q; want one of %s", x.Name, id, strings.Join(model.LintRules, ", "))
		}
	}
	decoderUnset := strings.TrimSpace(x.Decoder.Type) == ""
	if err := normalizeFormats(x); err != nil {
		return err
	}
	// When the decoder is unset and the transform does not imply one, the
	// decoder is chosen per response. That works, but a response that changes
	// its Content-Type, or a file that changes its extension, silently changes
	// how it is read. So the operator is told once on every start and reload.
	if decoderUnset && x.Decoder.Type == "auto" && !requestTypeOf(x).Rows {
		c.Warnings = append(c.Warnings, undecidedDecoderWarning(x))
	}
	// Retries of a POST or PATCH need retry.non_idempotent, since sending one
	// again may repeat what it did; without it they are not made, which the
	// operator who set attempts is told.
	if method := fetch.ConfiguredMethod(x); x.Request.Retry.Attempts > 0 && !x.Request.Retry.NonIdempotent && !fetch.IdempotentMethod(method) {
		c.Warnings = append(c.Warnings, fmt.Sprintf("collector %q sets request.retry.attempts, but its method %s is not idempotent, so a failed request is not retried; set request.retry.non_idempotent to retry it anyway", x.Name, strings.ToUpper(method)))
	}
	for _, policy := range []struct {
		key   string
		value *string
	}{
		{"on_fetch_error", &x.ErrorHandling.OnFetchError},
		{"on_decode_error", &x.ErrorHandling.OnDecodeError},
		{"on_transform_error", &x.ErrorHandling.OnTransformError},
	} {
		if *policy.value == "" {
			*policy.value = model.ErrorPolicyFail
		}
		if err := checkErrorPolicy(x.Name, "error_handling."+policy.key, *policy.value); err != nil {
			return err
		}
	}
	if err := transform.ValidateMetricsPrefix(x); err != nil {
		return err
	}
	if err := checkProbeSeriesNames(x); err != nil {
		return err
	}
	for _, lib := range append(x.Transform.Libraries, x.Transform.RequiredLibs...) {
		if err := checkPythonLibrary(x.Name, lib); err != nil {
			return err
		}
	}
	// The rules and the transform settings are checked apart from each
	// other, and all their mistakes reported; the metric families are
	// checked only when the rules they are made of are sound.
	err = model.JoinProblems(validateMetricRules(x), checkCSVColumns(x), transform.CheckTransformSettings(x))
	if err != nil {
		return err
	}
	if err := checkMetricFamilies(x); err != nil {
		return err
	}
	c.Warnings = append(c.Warnings, transform.UnmadeLabelSettings(x)...)
	// The derived entries read the rules' names and types, and are checked
	// once those are sound.
	return transform.CheckDerived(x)
}

// checkLimitValues refuses a limit, or request.max_response_bytes, that is
// no limit: negative, or under the least it may be. A defaults block's are
// checked with it too (checkDefaults).
func checkLimitValues(x *model.Collector) error {
	if x.Limits.MaxResponseBytes < 0 {
		return fmt.Errorf("collector %q limits.max_response_bytes must not be negative", x.Name)
	}
	if err := checkLimits(x); err != nil {
		return err
	}
	if err := checkLeastLimits(x); err != nil {
		return err
	}
	if m := x.Limits.MaxScriptMemory; m < 0 || (m > 0 && m < minScriptMemory) {
		return fmt.Errorf("collector %q limits.max_script_memory must be 0, for no limit, or at least 32MiB, since it bounds the Python interpreter and its libraries too; got %d bytes", x.Name, m)
	}
	if m := x.Limits.MaxExpressionMemory; m > 0 && m < minExpressionMemory {
		return fmt.Errorf("collector %q limits.max_expression_memory is %d bytes, and it is at least 1MiB, since it is held against the memory of the whole exporter; leave it out, or 0, for the default, 256MiB", x.Name, m)
	}
	return nil
}

// checkCSVColumns requires a csv transform that reads rows without a header
// row to name its columns by number, from 1. With response.csv.header false
// there is no name to find a column by, and a rule naming one would find
// nothing in any row.
func checkCSVColumns(x *model.Collector) error {
	if x.Transform.Type != "csv" || x.Response.CSV.Header == nil || *x.Response.CSV.Header {
		return nil
	}
	var errs []error
	check := func(what, column string) {
		if n, err := strconv.Atoi(column); err != nil || n < 1 || strconv.Itoa(n) != column {
			errs = append(errs, fmt.Errorf("collector %q %s reads column %q, but response.csv.header is false, so columns are named by number, from 1; write the column's number, such as \"2\"", x.Name, what, column))
		}
	}
	for i := range x.Metrics {
		rule := &x.Metrics[i]
		check(transform.RuleName(rule, i), rule.Expression)
		for _, label := range rule.Labels {
			if !label.Static() {
				check(fmt.Sprintf("%s label %q", transform.RuleName(rule, i), label.Name), label.Expression)
			}
		}
	}
	return model.JoinProblems(errs...)
}

// minScriptMemory is the smallest limits.max_script_memory allowed. Less is
// not enough for an interpreter with its libraries to start.
const minScriptMemory = 32 << 20

// minExpressionMemory is the least limits.max_expression_memory: the limit
// is held against the growth of the whole exporter's memory, which other
// scrapes move by more than less than this.
const minExpressionMemory = 1 << 20

// applyLimitDefaults gives every unset limit its default.
// limits.max_response_bytes is not filled in: when it is unset,
// request.max_response_bytes alone decides, and 10 MiB applies when neither
// is set (fetch.responseLimit).
func applyLimitDefaults(l *model.Limits) {
	if l.MaxMetrics <= 0 {
		l.MaxMetrics = 10000
	}
	if l.MaxLabelsPerMetric <= 0 {
		l.MaxLabelsPerMetric = 20
	}
	if l.MaxLabelValueLength <= 0 {
		l.MaxLabelValueLength = 500
	}
	if l.MaxMetricNameLength <= 0 {
		l.MaxMetricNameLength = 200
	}
	if l.MaxLabelNameLength <= 0 {
		l.MaxLabelNameLength = 200
	}
	if l.MaxHelpLength <= 0 {
		l.MaxHelpLength = 2000
	}
	if l.ScriptTimeout <= 0 {
		l.ScriptTimeout = model.Duration(100 * time.Millisecond)
	}
	if l.MaxOutputBytes <= 0 {
		l.MaxOutputBytes = 1 << 20
	}
	if l.MaxCacheEntries <= 0 {
		l.MaxCacheEntries = 1000
	}
	if l.MaxExpressionMemory <= 0 {
		l.MaxExpressionMemory = 256 << 20
	}
}

// requestTypeOf returns the registration of a collector's request type. It
// says what the configuration requires of the collector beyond its request
// block: its decoder and transform. A collector whose type is not built has
// an empty one; validating its request refuses that collector first.
func requestTypeOf(x *model.Collector) *fetch.RequestType {
	if rt := fetch.RequestTypes[x.Request.Type]; rt != nil {
		return rt
	}
	return &fetch.RequestType{}
}

// normalizeFormats refuses a missing or unknown transform and an unknown
// decoder, and infers the decoder a transform implies. Each is taken as
// written: lower case, without surrounding blanks, the only spelling the
// schemas accept.
func normalizeFormats(x *model.Collector) error {
	if err := decode.CheckCharset(x.Response.Charset); err != nil {
		return fmt.Errorf("collector %q response.charset: %w", x.Name, err)
	}
	switch {
	case x.Transform.Type == "":
		return fmt.Errorf("collector %q has no transform.type; it is required: %s", x.Name, strings.Join(model.TransformTypes, ", "))
	case !slices.Contains(model.TransformTypes, x.Transform.Type):
		return fmt.Errorf("collector %q has unknown transform %q; want one of %s, in lower case", x.Name, x.Transform.Type, strings.Join(model.TransformTypes, ", "))
	}
	if x.Decoder.Type == "" {
		x.Decoder.Type = "auto"
	}
	if !slices.Contains(model.DecoderTypes, x.Decoder.Type) {
		return fmt.Errorf("collector %q has unknown decoder %q; want one of %s, in lower case", x.Name, x.Decoder.Type, strings.Join(model.DecoderTypes, ", "))
	}
	rt := requestTypeOf(x)
	if x.Decoder.Type == "auto" && rt.Decoder != "" {
		// A graphite render API answers JSON a jq rule could read as it
		// is, but the graphite decoder is what a graphite collector is
		// for; decoder json reads the answer as it came.
		x.Decoder.Type = rt.Decoder
	}
	if err := checkJSONAnswer(x, rt); err != nil {
		return err
	}
	if rt.Rows {
		if err := checkSQLFormats(x); err != nil {
			return err
		}
	}
	if x.Decoder.Type == "auto" && !rt.Rows {
		switch x.Transform.Type {
		case "regex":
			x.Decoder.Type = "text"
		case "csv":
			x.Decoder.Type = "csv"
		case "css":
			x.Decoder.Type = "html"
		case "prometheus":
			x.Decoder.Type = "prometheus"
		}
	}
	if x.Transform.Type == "python" && strings.TrimSpace(x.Transform.Script) == "" {
		return fmt.Errorf("collector %q Python transform requires a script", x.Name)
	}
	if err := checkGraphiteResponse(x); err != nil {
		return err
	}
	if err := checkBinaryResponse(x); err != nil {
		return err
	}
	if err := checkProtobufResponse(x); err != nil {
		return err
	}
	// A decoder the transform can never read would fail every scrape.
	if err := transform.CheckDecoder(x); err != nil {
		return err
	}
	// So would one a file's extension picks for it, or one the answer the
	// exporter makes is always decoded with.
	if err := checkFileDecoders(x); err != nil {
		return err
	}
	if x.Decoder.Type == "auto" && rt.PromTextAnswer != nil {
		if chosen := rt.PromTextAnswer(x); chosen != "" {
			if err := transform.CheckAutoDecoder(x, "prometheus", chosen+", which answers Prometheus text,", false); err != nil {
				return err
			}
		}
	}
	return checkSettingsApply(x)
}

// checkJSONAnswer decodes as JSON a collector whose answer is JSON: that
// of a request type answered with a JSON document, of a chain, and the
// merged pages of request.pagination. Its decoder must be json, or left
// out, and its transform one that reads JSON.
func checkJSONAnswer(x *model.Collector, rt *fetch.RequestType) error {
	if rt.JSONAnswer {
		// A type whose answer the exporter makes, as a grpc call's or a dns
		// lookup's, is answered as JSON, whatever else its decoder could be.
		switch x.Decoder.Type {
		case "auto", "json":
			x.Decoder.Type = "json"
		default:
			return fmt.Errorf("collector %q decodes with %s, but %s %s collector's answer is JSON; leave decoder.type out, or set json", x.Name, x.Decoder.Type, fetch.TypeArticle(x.Request.Type), x.Request.Type)
		}
		switch x.Transform.Type {
		case "jq", "yq", "python":
		default:
			return fmt.Errorf("collector %q transforms with %s, which cannot read the JSON %s %s collector is answered with; use jq, yq or python", x.Name, x.Transform.Type, fetch.TypeArticle(x.Request.Type), x.Request.Type)
		}
	}
	if rt.JSONDocument != nil {
		if document := rt.JSONDocument(x); document != "" {
			switch x.Decoder.Type {
			case "auto", "json":
				x.Decoder.Type = "json"
			default:
				return fmt.Errorf("collector %q decodes with %s, but it is answered with %s; leave decoder.type out, or set json", x.Name, x.Decoder.Type, document)
			}
			switch x.Transform.Type {
			case "jq", "yq", "python":
			default:
				return fmt.Errorf("collector %q transforms with %s, which cannot read %s; use jq, yq or python", x.Name, x.Transform.Type, document)
			}
		}
	}
	if err := checkChainAnswer(x); err != nil {
		return err
	}
	if fetch.CollectorPolicy(x).Pagination != nil {
		// The pages are read as JSON to find the next one and their items,
		// and merged into one JSON document, whatever their Content-Type.
		switch x.Decoder.Type {
		case "auto", "json":
			x.Decoder.Type = "json"
		default:
			return fmt.Errorf("collector %q decodes with %s, but request.pagination reads its pages as JSON and merges them into one JSON document; leave decoder.type out, or set json", x.Name, x.Decoder.Type)
		}
	}
	return nil
}

// checkSQLFormats checks what reads a sql collector's rows. The driver reads
// them value by value, so no decoder and no response setting applies to
// them. Only the transforms that read rows by column or a list of objects
// can map them.
func checkSQLFormats(x *model.Collector) error {
	if x.Decoder.Type != "auto" {
		return fmt.Errorf("collector %q decodes with %s, but a sql collector's rows are read by its driver, with no body to decode; leave decoder.type out", x.Name, x.Decoder.Type)
	}
	switch x.Transform.Type {
	case "csv", "jq", "yq", "python":
	default:
		return fmt.Errorf("collector %q transforms with %s, which cannot read the rows of a statement; use csv, which reads a column by name, one series a row, or jq, yq or python, which read the rows as a list of objects", x.Name, x.Transform.Type)
	}
	if x.Transform.Type == "csv" && fetch.SQLNamedResults(x) {
		return fmt.Errorf("collector %q transforms with csv, which reads the rows of one statement by column, and runs request.statements, whose document is an object of each one's rows by its name; use jq, yq or python, which read .<name>, or a collector of each statement", x.Name)
	}
	if r := x.Response; r.Charset != "" || r.CSV != (model.CSVConfig{}) || len(r.Namespaces) > 0 || r.Graphite != (model.GraphiteConfig{}) || r.Binary.Set() || r.YAML != (model.YAMLConfig{}) {
		return fmt.Errorf("collector %q sets response settings, which apply to the body of a response, and a sql collector's rows have none; leave the response block out", x.Name)
	}
	return nil
}

// checkProtobufResponse checks response.protobuf and the protobuf decoder,
// which reads a body as the message it names (fetch/grpc/protobufdecoder.go).
// The decoder needs a message and the files that describe it: a descriptor
// set or .proto files, not both. The block is for the decoder, chosen by
// decoder.type. A build without the grpc request type has neither. The files
// are read now, so a message that is not in them fails the configuration,
// unless it was loaded without them (model.Collector.DescriptorFilesUnread).
func checkProtobufResponse(x *model.Collector) error {
	p := x.Response.Protobuf
	switch {
	case p.Set() && x.Decoder.Type != "protobuf":
		return fmt.Errorf("collector %q sets response.protobuf, the message of the protobuf decoder, but its decoder is %s; set decoder.type to protobuf", x.Name, cmp.Or(x.Decoder.Type, "chosen by the transform or the answer"))
	case x.Decoder.Type != "protobuf":
		return nil
	case !fetch.HasProtobufDecoder():
		return fmt.Errorf("collector %q decodes with protobuf: %w", x.Name, fetch.CheckProtobufDecoder(x))
	case strings.TrimSpace(p.Message) == "":
		return fmt.Errorf("collector %q decodes with protobuf and has no response.protobuf.message; name the message the body is, by its full name, such as metrics.v1.Report", x.Name)
	case p.ProtosetFile != "" && (len(p.ProtoFiles) > 0 || len(p.ProtoImportPaths) > 0):
		return fmt.Errorf("collector %q sets response.protobuf.protoset_file and proto_files or proto_import_paths; the message is read from a descriptor set or from .proto files, so keep one", x.Name)
	case p.ProtosetFile == "" && len(p.ProtoFiles) == 0:
		return fmt.Errorf("collector %q decodes with protobuf and names no file that describes %s; set response.protobuf.proto_files to the .proto files, or protoset_file to a descriptor set that protoc --descriptor_set_out --include_imports or buf build -o writes", x.Name, p.Message)
	}
	for i, file := range p.ProtoFiles {
		if strings.TrimSpace(file) == "" {
			return fmt.Errorf("collector %q response.protobuf.proto_files[%d] is empty", x.Name, i)
		}
	}
	for i, dir := range p.ProtoImportPaths {
		if strings.TrimSpace(dir) == "" {
			return fmt.Errorf("collector %q response.protobuf.proto_import_paths[%d] is empty", x.Name, i)
		}
	}
	switch x.Transform.Type {
	case "jq", "yq", "python":
	default:
		return fmt.Errorf("collector %q decodes with protobuf, whose document is JSON-like, and its transform is %s; use jq, yq or python", x.Name, cmp.Or(x.Transform.Type, "unset"))
	}
	if x.DescriptorFilesUnread {
		return nil
	}
	if err := fetch.CheckProtobufDecoder(x); err != nil {
		return fmt.Errorf("collector %q response.protobuf: %w", x.Name, err)
	}
	return nil
}

// checkBinaryResponse checks response.binary and the binary decoder, which
// reads a body by that layout alone (decode/binary.go). The decoder needs a
// layout, and a layout is for the decoder, chosen by decoder.type, since no
// response is recognized as binary by its content. Its document is
// JSON-like, which jq, yq and python read. Each field has a type. A field
// that appears in the document has a name no other field has; a skip, which
// appears in none, has no name. A string and a skip have a length in bytes,
// a cstring may have one (the most bytes it reads), and a number has none.
// count, for a list of numbers, is at most model.MaxBinaryCount. Nothing is
// negative.
func checkBinaryResponse(x *model.Collector) error {
	b := x.Response.Binary
	switch {
	case b.Set() && x.Decoder.Type != "binary":
		return fmt.Errorf("collector %q sets response.binary, the layout of the binary decoder, but its decoder is %s; set decoder.type to binary", x.Name, cmp.Or(x.Decoder.Type, "chosen by the transform or the answer"))
	case x.Decoder.Type != "binary":
		return nil
	case len(b.Fields) == 0:
		return fmt.Errorf("collector %q decodes with binary and response.binary.fields is empty; list the fields the answer holds, in order, such as - {name: registers, type: u16, count: 2}", x.Name)
	case len(b.Fields) > model.MaxBinaryFields:
		return fmt.Errorf("collector %q response.binary has %d fields, more than the %d it may have", x.Name, len(b.Fields), model.MaxBinaryFields)
	case b.ByteOrder != "" && !slices.Contains(model.BinaryByteOrders, b.ByteOrder):
		return fmt.Errorf("collector %q response.binary.byte_order is %q; want big or little, in lower case", x.Name, b.ByteOrder)
	}
	switch x.Transform.Type {
	case "jq", "yq", "python":
	default:
		return fmt.Errorf("collector %q decodes a binary answer, which a %s transform cannot read; use jq, yq or python, whose rules read the fields by name, as in path: .registers[0]", x.Name, x.Transform.Type)
	}
	names := map[string]int{}
	for i, f := range b.Fields {
		at := fmt.Sprintf("collector %q response.binary.fields[%d]", x.Name, i)
		if !slices.Contains(model.BinaryTypes, f.Type) {
			return fmt.Errorf("%s type is %q; want one of %s, in lower case", at, f.Type, strings.Join(model.BinaryTypes, ", "))
		}
		switch {
		case f.Type == "skip" && f.Name != "":
			return fmt.Errorf("%s is a skip and has the name %q; a skip passes bytes over and is in no document, so leave its name out", at, f.Name)
		case f.Type != "skip" && f.Name == "":
			return fmt.Errorf("%s has no name; name the field the rules read it by", at)
		case f.Offset != nil && *f.Offset < 0:
			return fmt.Errorf("%s offset is %d; it is the byte the field starts at, from 0", at, *f.Offset)
		case f.ByteOrder != "" && !slices.Contains(model.BinaryByteOrders, f.ByteOrder):
			return fmt.Errorf("%s byte_order is %q; want big or little, in lower case", at, f.ByteOrder)
		case f.Count < 0 || f.Count > model.MaxBinaryCount:
			return fmt.Errorf("%s count is %d; it is how many values the field holds, from 1 to %d, or left out for one", at, f.Count, model.MaxBinaryCount)
		case f.Length < 0:
			return fmt.Errorf("%s length is %d; it is how many bytes the field is", at, f.Length)
		}
		textual := f.Type == "string" || f.Type == "cstring" || f.Type == "skip"
		switch {
		case (f.Type == "string" || f.Type == "skip") && f.Length == 0:
			return fmt.Errorf("%s is a %s and has no length; write how many bytes it is", at, f.Type)
		case !textual && f.Length != 0:
			return fmt.Errorf("%s is a %s, whose length is its type's, and sets length; leave length out, or write count for several of them", at, f.Type)
		case textual && f.Count != 0:
			return fmt.Errorf("%s is a %s and sets count; count is for a list of numbers", at, f.Type)
		}
		if f.Name != "" {
			if j, ok := names[f.Name]; ok {
				return fmt.Errorf("%s has the name %q of fields[%d]; each field is a member of the document, so name them apart", at, f.Name, j)
			}
			names[f.Name] = i
		}
	}
	return nil
}

// checkGraphiteResponse checks response.graphite; value defaults to last. It
// applies to the graphite decoder, which a per-response decoder choice may
// turn out to be. A collector with another decoder refuses the block, since
// it would be ignored. The graphite decoder's document is JSON-like, so only
// the transforms that read one can map it.
func checkGraphiteResponse(x *model.Collector) error {
	g := &x.Response.Graphite
	set := *g != model.GraphiteConfig{}
	if set && x.Decoder.Type != "graphite" && x.Decoder.Type != "auto" {
		return fmt.Errorf("collector %q sets response.graphite, which applies to the graphite decoder, but its decoder is %s", x.Name, x.Decoder.Type)
	}
	if g.Value != "" && !slices.Contains(model.GraphiteValues, g.Value) {
		return fmt.Errorf("collector %q response.graphite.value is %q; want one of %s, in lower case", x.Name, g.Value, strings.Join(model.GraphiteValues, ", "))
	}
	if g.MaxAge < 0 {
		return fmt.Errorf("collector %q response.graphite.max_age must not be negative", x.Name)
	}
	if g.InvalidLines != "" && !slices.Contains(model.GraphiteInvalidLines, g.InvalidLines) {
		return fmt.Errorf("collector %q response.graphite.invalid_lines is %q; want fail or skip, in lower case", x.Name, g.InvalidLines)
	}
	if x.Decoder.Type == "graphite" {
		switch x.Transform.Type {
		case "jq", "yq", "python":
		default:
			return fmt.Errorf("collector %q decodes Graphite series, which a %s transform cannot read; use jq, yq or python, whose rules read the series document, as in items: .series[]", x.Name, x.Transform.Type)
		}
	}
	return nil
}

// validateSelfMetricTypes checks web.self_metrics.groups.types: each key a
// request type of the source tree, and one switched on a type this build
// has, since its families would never be published. One switched off may be
// a type the build leaves out, which publishes none anyway.
func validateSelfMetricTypes(types map[string]bool) error {
	for _, name := range slices.Sorted(maps.Keys(types)) {
		if !slices.Contains(fetch.KnownRequestTypes, name) {
			return fmt.Errorf("web.self_metrics.groups.types names %q, which is no request type; want one of %s", name, strings.Join(fetch.KnownRequestTypes, ", "))
		}
		if types[name] {
			if err := fetch.UnbuiltTypeError(fmt.Sprintf("web.self_metrics.groups.types switches on the self-metrics of request type %q", name), name); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateWebAuthSettings checks the exporter's own basic authentication,
// which cannot share the Authorization header with a collector forwarding it.
// namedFilesUnread leaves its files unread (validate).
func validateWebAuthSettings(c *model.Config, namedFilesUnread bool) error {
	if c.Web.BasicAuth == nil || !c.Web.BasicAuth.Enabled {
		return nil
	}
	if err := validateWebAuth(c.Web.BasicAuth, namedFilesUnread); err != nil {
		return err
	}
	for i := range c.Collectors {
		collector := &c.Collectors[i]
		if collector.Request.ForwardAuthorization {
			return fmt.Errorf("web.basic_auth cannot be enabled with collector %q request.forward_authorization", collector.Name)
		}
	}
	return nil
}

// checkPythonLibrary rejects a declared library the image does not install.
// BeautifulSoup gets its own message: it was installed until lxml.html took
// over its job, so a configuration written for it needs pointing somewhere.
func checkPythonLibrary(collector, lib string) error {
	if transform.PythonLibraries[lib] {
		return nil
	}
	if lib == "beautifulsoup4" || lib == "bs4" {
		return fmt.Errorf("collector %q declares Python library %q, which the image no longer installs; parse HTML with lxml.html instead and declare lxml", collector, lib)
	}
	return fmt.Errorf("collector %q declares unsupported Python library %q; the supported libraries are lxml, PyYAML and python-dateutil", collector, lib)
}

// LogNotices logs what Validate recorded about a loaded configuration
// without refusing it, once per warning, so the operator hears about each on
// every start and reload until it is changed.
func LogNotices(logger *slog.Logger, path string, c *model.Config) {
	for _, message := range c.Warnings {
		logger.Warn("configuration warning", "file", path, "warning", message)
	}
}

// undecidedDecoderWarning says how a collector without a decoder.type, whose
// transform implies none, decodes what it reads.
func undecidedDecoderWarning(x *model.Collector) string {
	how := "by the Content-Type header of each response"
	if requestTypeOf(x).FileExtensions {
		how = "by the extension of each file"
	}
	return fmt.Sprintf("collector %q sets no decoder.type, so it decodes %s, and by the content when that does not say; set decoder.type to fix the decoder", x.Name, how)
}

// checkErrorPolicy refuses a policy that is not fail, log or ignore as
// written: lower case, without surrounding blanks, the only spelling the
// schemas accept. So a file an editor flags is one the exporter refuses, and
// the other way round.
func checkErrorPolicy(collector, key, value string) error {
	if slices.Contains(model.ErrorPolicies, value) {
		return nil
	}
	return fmt.Errorf("collector %q %s has invalid value %q; want %s, in lower case", collector, key, value, model.Choices(model.ErrorPolicies))
}

// validateFailureBackoff checks failure_backoff and fills in its defaults:
// after 3, initial 30s, max 10m (or initial when that is longer, so a block
// that sets only initial above 10m is not refused for a max it did not
// write), and min_budget 1s. A block with enabled: false is checked the same
// way, as a schema checks it, and then removed. The collector then backs off
// from nothing, and on a reload and in the cache key it compares as one
// without the block, which is how it scrapes. An enabled block is kept
// without enabled, since both spellings are the same.
func validateFailureBackoff(c *model.Collector) error {
	b := c.FailureBackoff
	if b == nil {
		return nil
	}
	if err := checkFailureBackoff(c.Name, b); err != nil {
		return err
	}
	if model.BackoffSwitchedOff(b) {
		c.FailureBackoff = nil
	}
	b.Enabled = nil
	return nil
}

// checkFailureBackoff is validateFailureBackoff's check of the block of
// the collector named, filling in its defaults.
func checkFailureBackoff(name string, b *model.FailureBackoffConfig) error {
	if b.After == nil {
		after := model.DefaultFailureBackoffAfter
		b.After = &after
	} else if *b.After < 1 {
		return fmt.Errorf("collector %q failure_backoff.after must be at least 1, the consecutive failed scrapes of a target before its scrapes stop contacting it; got %d", name, *b.After)
	}
	if b.Initial == nil {
		initial := model.Duration(model.DefaultFailureBackoffInitial)
		b.Initial = &initial
	} else if *b.Initial <= 0 {
		return fmt.Errorf("collector %q failure_backoff.initial must be a positive duration, such as 30s; got %s", name, time.Duration(*b.Initial))
	}
	if b.Max == nil {
		longest := max(model.Duration(model.DefaultFailureBackoffMax), *b.Initial)
		b.Max = &longest
	} else if *b.Max < *b.Initial {
		return fmt.Errorf("collector %q failure_backoff.max %s must not be shorter than failure_backoff.initial %s", name, time.Duration(*b.Max), time.Duration(*b.Initial))
	}
	if b.MinBudget == nil {
		floor := model.Duration(model.DefaultFailureBackoffMinBudget)
		b.MinBudget = &floor
	} else if *b.MinBudget <= 0 {
		return fmt.Errorf("collector %q failure_backoff.min_budget must be a positive duration, the least budget a trip that timed out must have had to count as the target's failure, such as 1s; got %s", name, time.Duration(*b.MinBudget))
	}
	return nil
}

// validateCache checks a collector's cache when the configuration loads.
func validateCache(c *model.Collector) error {
	if c.Cache.TTL < 0 {
		return fmt.Errorf("collector %q cache.ttl must not be negative", c.Name)
	}
	if c.Cache.StaleIfError < 0 {
		return fmt.Errorf("collector %q cache.stale_if_error must not be negative", c.Name)
	}
	return nil
}
