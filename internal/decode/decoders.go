package decode

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// KindRows is the Kind of the rows of a statement, which a driver read
// value by value and no decoder decoded; it is shown as the format of the
// answer, as a decoder's name is.
const KindRows = "sql"

// Decoded is a response decoded for a transform. Kind names the decoder.
// Data holds what it produced: normalized JSON or YAML values, the same
// values for NDJSON, server-sent events, logfmt, TOML, INI and InfluxDB line
// protocol (ndjson.go, sse.go, logfmt.go, toml.go, ini.go, influx.go), CSV
// rows, an *xmlquery.Node, an *HTMLDecoded, a model.MetricSet for Prometheus text,
// the Graphite series document (graphite.go), the body as a string, or nil
// for decoder none. Raw is the body the decoder read.
type Decoded struct {
	// Kind is the decoder's name, or KindRows for the rows a driver read.
	Kind string
	Data any
	Raw  []byte
	// Graphite reports what the graphite decoder left out; nil for the
	// others.
	Graphite *GraphiteReport
	// Prometheus reports the sample lines the prometheus decoder left out;
	// nil when it left out none, and for the others.
	Prometheus *PrometheusReport
	// Columns is a sql collector's columns (fetch.HTTPResponse.Columns);
	// nil for the others.
	Columns []string
}

// HTMLDecoded is a parsed HTML document and the body it was parsed from.
type HTMLDecoded struct {
	Document *goquery.Document
	Raw      []byte
}

// sniffedJSON is what a detection that read the body as JSON, to see
// whether it is JSON, made of it: the value, and the body it is the value
// of. Decode returns it rather than reading the same body a second time.
type sniffedJSON struct {
	body  []byte
	value any
	// err is why a body taken for JSON is not read: it holds more values
	// than limits.max_document_nodes.
	err error
}

// of returns the value when body is the body it was read from, the same
// bytes in the same place, and says whether it is.
func (s *sniffedJSON) of(body []byte) (any, bool, error) {
	if s == nil || len(body) == 0 || len(body) != len(s.body) || &body[0] != &s.body[0] {
		return nil, false, nil
	}
	return s.value, true, s.err
}

// ContentTypeDecoder is the decoder decoder.type auto picks for a response
// by its Content-Type alone, and "" when that names none and the content
// decides.
func ContentTypeDecoder(contentType string) string {
	rawCT := strings.ToLower(contentType)
	ct := strings.TrimSpace(strings.Split(rawCT, ";")[0])
	switch {
	case ct == "application/json" || strings.HasSuffix(ct, "+json"):
		return "json"
	case ct == "application/yaml" || ct == "text/yaml" || ct == "application/x-yaml" || ct == "text/x-yaml" || strings.HasSuffix(ct, "+yaml"):
		return "yaml"
	case ct == "application/xml" || ct == "text/xml":
		return "xml"
	case ct == "text/csv":
		return "csv"
	case ct == "text/html":
		return "html"
	case ct == "application/openmetrics-text" || ct == "text/plain" && strings.Contains(rawCT, "version=0.0.4"):
		return "prometheus"
	case ct == fetch.GraphiteContentType:
		return "graphite"
	case ct == "application/x-ndjson" || ct == "application/jsonl":
		return "ndjson"
	case ct == "text/event-stream":
		return "sse"
	case ct == "application/toml":
		return "toml"
	}
	return ""
}

// detectFormatKeeping picks the decoder for a collector whose decoder.type is
// auto, by the response's content type, and then by its content. It also
// gives what the detection read of a body it took for JSON by its content.
func detectFormatKeeping(r *fetch.HTTPResponse, maxNodes int) (string, *sniffedJSON) {
	if decoder := ContentTypeDecoder(r.Headers.Get("Content-Type")); decoder != "" {
		return decoder, nil
	}
	b := bytes.TrimSpace(r.Body)
	// JSON first: a JSON document may hold "# HELP " in a string, while
	// Prometheus exposition, which starts with a comment or a name, never
	// parses as JSON.
	//
	// To find whether it parses, the body is decoded with the json decoder's
	// own decoder (sniffJSON), and the result is kept. Before, encoding/json
	// parsed the body here, the result was thrown away, and then the body was
	// decoded, so a JSON answer without a JSON Content-Type was read twice.
	if len(b) > 0 && (b[0] == '{' || b[0] == '[') {
		if value, ok, err := sniffJSON(b, maxNodes); ok {
			// The value is the body's when the decoder reads the body as
			// it read b, that is, when only JSON whitespace was trimmed. A
			// form feed or a no-break space before or after the document is
			// not JSON whitespace; the decode that follows refuses the body
			// over it and says where it is.
			if len(bytes.Trim(r.Body, " \t\r\n")) == len(b) {
				return "json", &sniffedJSON{body: r.Body, value: value, err: err}
			}
			return "json", nil
		}
	}
	if bytes.Contains(b, []byte("# TYPE ")) || bytes.Contains(b, []byte("# HELP ")) {
		return "prometheus", nil
	}
	// An HTML page is markup too, and rarely well-formed XML, so it is
	// recognised by its doctype or root element before anything starting
	// with < is taken for XML.
	if looksLikeHTML(b) {
		return "html", nil
	}
	if bytes.HasPrefix(b, []byte("<")) {
		return "xml", nil
	}
	if looksLikeCarbon(b) {
		return "graphite", nil
	}
	return "text", nil
}

// looksLikeHTML reports whether markup starts with an HTML doctype or an
// <html> element, in any case, within its first KiB, once comments, an XML
// declaration (XHTML has one) and the whitespace between them are passed
// over. A byte order mark is gone by now (textencoding.go).
func looksLikeHTML(b []byte) bool {
	head := bytes.ToLower(b[:min(len(b), 1024)])
	for {
		head = bytes.TrimLeft(head, " \t\r\n\f")
		switch {
		case bytes.HasPrefix(head, []byte("<!--")):
			end := bytes.Index(head, []byte("-->"))
			if end < 0 {
				return false
			}
			head = head[end+3:]
		case bytes.HasPrefix(head, []byte("<?xml")):
			end := bytes.Index(head, []byte("?>"))
			if end < 0 {
				return false
			}
			head = head[end+2:]
		default:
			return bytes.HasPrefix(head, []byte("<!doctype html")) || bytes.HasPrefix(head, []byte("<html")) && (len(head) == 5 || !isNameByte(head[5]))
		}
	}
}

// isNameByte reports whether c continues an element name, so <htmlfoo> is
// not taken for <html>.
func isNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':'
}

// Decode converts r's body to UTF-8 and decodes it with the decoder that
// c's configuration, the response's content type or its content selects.
// The error for a body that cannot be decoded is no longer than
// maxFailureBytes, whatever the body holds and whichever decoder read it
// (failurebound.go).
func Decode(r *fetch.HTTPResponse, c *model.Collector) (*Decoded, error) {
	decoded, err := decodeBody(r, c)
	if err == nil {
		err = countNodes(decoded, c.Limits.MaxDocumentNodes)
	}
	if err != nil {
		return nil, boundedFailure(err)
	}
	return decoded, nil
}

// decodeBody is Decode, with the error as the decoder made it.
func decodeBody(r *fetch.HTTPResponse, c *model.Collector) (*Decoded, error) {
	// A sql collector's rows were read by its driver, value by value, and
	// are handed on as they are: they have no body to decode
	// (fetch.RequestType.Rows).
	if rt := fetch.RequestTypes[c.Request.Type]; rt != nil && rt.Rows {
		// Of several statements, an object of each one's rows by its name.
		if r.NamedRows != nil {
			return &Decoded{Kind: KindRows, Data: r.NamedRows, Raw: r.Body}, nil
		}
		return &Decoded{Kind: KindRows, Data: r.Rows, Raw: r.Body, Columns: r.Columns}, nil
	}
	// decoder none reads no body, so it converts none either, and a body
	// in an encoding the exporter does not know fails nothing: the rules
	// read null, and a Python script the body as it was sent.
	if c.Decoder.Type == model.DecoderNone {
		return &Decoded{Kind: model.DecoderNone, Raw: r.Body}, nil
	}
	// A binary answer is bytes, read as response.binary lays them out: no
	// charset applies to it, and a conversion would move every byte after
	// one it rewrote (binary.go).
	if c.Decoder.Type == "binary" {
		v, err := decodeBinary(r.Body, c.Response.Binary)
		if err != nil {
			return nil, fmt.Errorf("binary decode: %w", err)
		}
		return &Decoded{Kind: "binary", Data: v, Raw: r.Body}, nil
	}
	// A protobuf answer is bytes too, read as the message response.protobuf
	// names and handed on as the JSON of it (fetch/grpc/protobufdecoder.go).
	if c.Decoder.Type == "protobuf" {
		written, err := fetch.DecodeProtobuf(r.Body, c)
		if err != nil {
			return nil, fmt.Errorf("protobuf decode: %w", err)
		}
		v, err := decodeJSON(written, c.Limits.MaxDocumentNodes)
		if err != nil {
			return nil, fmt.Errorf("protobuf decode: %w", err)
		}
		return &Decoded{Kind: "protobuf", Data: v, Raw: r.Body}, nil
	}
	// The body is converted to UTF-8 before anything reads it (textencoding.go).
	named, err := convertToUTF8(r, c)
	if err != nil {
		return nil, err
	}
	kind := c.Decoder.Type
	var sniffed *sniffedJSON
	if kind == "" || kind == "auto" {
		kind, sniffed = detectFormatKeeping(r, c.Limits.MaxDocumentNodes)
	}
	if !named {
		if err := convertFromDocument(r, kind); err != nil {
			return nil, err
		}
	}
	switch kind {
	case "json":
		// Read in one pass into the values the transforms use (jsonvalue.go),
		// which a detection by content has done already.
		v, read, err := sniffed.of(r.Body)
		if !read {
			v, err = decodeJSON(r.Body, c.Limits.MaxDocumentNodes)
		}
		if err != nil {
			return nil, fmt.Errorf("JSON decode: %w", err)
		}
		return &Decoded{Kind: kind, Data: v, Raw: r.Body}, nil
	case "yaml":
		decodeBody := decodeYAML
		if c.Response.YAML.Documents == "list" {
			decodeBody = decodeYAMLDocuments
		}
		v, err := decodeBody(r.Body)
		if err == nil {
			v, err = yamlTextKeys(v)
		}
		if err != nil {
			return nil, fmt.Errorf("YAML decode: %w", err)
		}
		return &Decoded{Kind: kind, Data: model.Normalize(v), Raw: r.Body}, nil
	case "csv":
		return decodeCSV(r, c)
	case "xml":
		n, err := ParseXML(r.Body)
		return decodedDocument(kind, "XML", r.Body, n, err)
	case "html":
		d, err := ParseHTML(r.Body)
		if err != nil {
			return nil, fmt.Errorf("HTML decode: %w", err)
		}
		return &Decoded{Kind: kind, Data: &HTMLDecoded{Document: d, Raw: r.Body}, Raw: r.Body}, nil
	case "prometheus":
		return decodePrometheus(r, c)
	case "text":
		return &Decoded{Kind: kind, Data: string(r.Body), Raw: r.Body}, nil
	case "graphite":
		return decodeGraphite(r, c)
	case "ndjson":
		v, err := decodeNDJSON(r.Body, c.Limits.MaxDocumentNodes)
		return decodedDocument(kind, "NDJSON", r.Body, v, err)
	case "sse":
		v, err := decodeSSE(r.Body, c.Limits.MaxDocumentNodes)
		return decodedDocument(kind, "SSE", r.Body, v, err)
	case "logfmt":
		v, err := decodeLogfmt(r.Body)
		return decodedDocument(kind, "logfmt", r.Body, v, err)
	case "influx":
		v, err := decodeInflux(r.Body)
		return decodedDocument(kind, "influx", r.Body, v, err)
	case "toml":
		v, err := decodeTOML(r.Body)
		return decodedDocument(kind, "TOML", r.Body, v, err)
	case "ini":
		v, err := decodeINI(r.Body)
		return decodedDocument(kind, "INI", r.Body, v, err)
	default:
		return nil, fmt.Errorf("unsupported decoder %q", kind)
	}
}

// decodedDocument is body decoded as kind to v, or the failure err of it,
// which names the format as name.
func decodedDocument(kind, name string, body []byte, v any, err error) (*Decoded, error) {
	if err != nil {
		return nil, fmt.Errorf("%s decode: %w", name, err)
	}
	return &Decoded{Kind: kind, Data: v, Raw: body}, nil
}

func decodeCSV(r *fetch.HTTPResponse, c *model.Collector) (*Decoded, error) {
	cfg := c.Response.CSV
	delim := ','
	if cfg.Delimiter != "" {
		rr := []rune(cfg.Delimiter)
		if len(rr) != 1 {
			return nil, errors.New("CSV delimiter must be one character")
		}
		delim = rr[0]
	}
	// Comment lines are taken out before anything else reads the body, so
	// a quote in one is no quote of a field. Each leaves its line end, so
	// every line keeps its number.
	body := r.Body
	var tables []int
	if cfg.Comment != "" {
		comment, _ := utf8.DecodeRuneInString(cfg.Comment)
		body, tables = withoutCommentLines(body, comment, delim, cfg.TrimSpace)
	}
	rows, err := readCSV(body, delim, cfg.TrimSpace)
	if err != nil {
		// The line and the column the reader names are where in the body
		// it stopped, which is no part of what the failure is to the log.
		if parse, ok := errors.AsType[*csv.ParseError](err); ok {
			err = model.SameFailureAs(err, strings.Replace(err.Error(), parse.Error(), "parse error: "+parse.Err.Error(), 1))
		}
		return nil, fmt.Errorf("CSV decode: %w", err)
	}
	if len(rows) == 0 {
		return &Decoded{Kind: "csv", Data: []any{}, Raw: r.Body}, nil
	}
	header := true
	if cfg.Header != nil {
		header = *cfg.Header
	}
	// The rows are the reader's own, each a line's cells: a row is not
	// given an entry for a column it is short of (CSVRows).
	if header {
		// record is the record of the body that data row n is.
		rows, record, err := withoutTableHeaders(body, delim, cfg.TrimSpace, rows, tables)
		if err != nil {
			return nil, err
		}
		heads := rows[0]
		column, err := csvColumns(heads, rows[1:], cfg.TrimSpace)
		if err != nil {
			return nil, err
		}
		data := rows[1:]
		for n, row := range data {
			// A field past the header's last column has no name to be read
			// by, and went unseen. A delimiter that split the header's line
			// but not the rows', or a quote read as text, showed only as
			// values in the wrong columns. Empty fields there are what a
			// delimiter at the end of the line leaves, and are not cells of
			// the row.
			if len(row) > len(heads) {
				if i := len(heads) + firstValue(row[len(heads):], cfg.TrimSpace); i < len(row) {
					return nil, model.Errorf("CSV line %d has a value in column %d, which the header does not name; name the column in the header, or set response.csv.header: false and read the columns by number; if the line is split where it should not be, check response.csv.delimiter and response.csv.trim_space", model.Position(csvFieldLine(body, delim, cfg.TrimSpace, record(n), i)), model.Position(i+1))
				}
				row = row[:len(heads)]
				data[n] = row
			}
			if cfg.TrimSpace {
				trimCells(row)
			}
		}
		return &Decoded{Kind: "csv", Data: &CSVRows{named: true, column: column, rows: data}, Raw: r.Body}, nil
	}
	for _, row := range rows {
		// Both sides, as with a header: the reader itself trims only what
		// leads a field.
		if cfg.TrimSpace {
			trimCells(row)
		}
	}
	return &Decoded{Kind: "csv", Data: &CSVRows{rows: rows}, Raw: r.Body}, nil
}

// csvColumns is the column of each name of a CSV header, heads, which it
// trims with trimSpace, over the data rows below it.
func csvColumns(heads []string, data [][]string, trimSpace bool) (map[string]int, error) {
	// A header that names one column twice, or leaves two unnamed, would
	// let the later column silently overwrite the earlier in every row.
	// An unnamed column that is empty in every row, as a delimiter at the
	// end of each line leaves, holds nothing to lose and is left out.
	column := map[string]int{}
	var filled []bool
	for i := range heads {
		if trimSpace {
			heads[i] = strings.TrimSpace(heads[i])
		}
		if heads[i] == "" {
			// Which columns hold a value is found once, in one pass
			// over the cells, at the first unnamed column. Scanning
			// every row for each one cost the unnamed columns times the
			// rows: a body of 450 kB of empty columns held a processor
			// longer than a probe may take.
			if filled == nil {
				filled = filledColumns(data, len(heads), trimSpace)
			}
			if !filled[i] {
				continue
			}
			return nil, fmt.Errorf("CSV header leaves column %d unnamed, and it holds values; name it, or set response.csv.header: false and read the columns by number", i+1)
		}
		if first, seen := column[heads[i]]; seen {
			return nil, model.Errorf("CSV header names column %s twice, as columns %d and %d; rename one, or set response.csv.header: false and read the columns by number", model.Quoted(heads[i]), first+1, i+1)
		}
		column[heads[i]] = i
	}
	return column, nil
}

// withoutTableHeaders returns rows without the header of each table after the
// first, at the records tables names (withoutCommentLines), and the record of
// the body each data row is. A table's header that names the first table's
// columns is the same header written again, as annotated CSV writes it for a
// table of the same columns after comment lines. One that names other columns
// fails the decode: its rows would be read by the first header's names, each
// value under another column's name.
func withoutTableHeaders(body []byte, delimiter rune, trimSpace bool, rows [][]string, tables []int) ([][]string, func(int) int, error) {
	record := func(n int) int { return n + 1 }
	if len(tables) == 0 {
		return rows, record, nil
	}
	same := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			x, y := a[i], b[i]
			if trimSpace {
				x, y = strings.TrimSpace(x), strings.TrimSpace(y)
			}
			if x != y {
				return false
			}
		}
		return true
	}
	kept := make([][]string, 0, len(rows))
	// records are the records of the rows kept after the header.
	records := make([]int, 0, len(rows))
	next := 0
	for i, row := range rows {
		if next < len(tables) && tables[next] == i {
			next++
			if i > 0 {
				if !same(row, rows[0]) {
					return nil, nil, model.Errorf("CSV line %d is the header of a new table, after comment lines, and names other columns than the first header; give every table the same columns, such as with keep() or pivot() in a Flux query", model.Position(csvFieldLine(body, delimiter, trimSpace, i, 0)))
				}
				continue
			}
		}
		kept = append(kept, row)
		if i > 0 {
			records = append(records, i)
		}
	}
	return kept, func(n int) int { return records[n] }, nil
}

// trimCells takes the blanks around each of cells off it, in place.
func trimCells(cells []string) {
	for i, v := range cells {
		cells[i] = strings.TrimSpace(v)
	}
}

// firstValue is the place of the first of fields that holds a value, which
// blanks alone are not under trim, or how many fields there are when none
// does.
func firstValue(fields []string, trim bool) int {
	for i, v := range fields {
		if trim {
			v = strings.TrimSpace(v)
		}
		if v != "" {
			return i
		}
	}
	return len(fields)
}

// filledColumns reports, for each of the first n columns, whether it holds
// a value, which blanks alone are not under trim, in any of rows. It looks
// at each cell once, those of a row past the n-th column at none.
func filledColumns(rows [][]string, n int, trim bool) []bool {
	filled := make([]bool, n)
	looked := 0
	for _, row := range rows {
		for i, v := range row[:min(len(row), n)] {
			looked++
			if filled[i] {
				continue
			}
			if trim {
				v = strings.TrimSpace(v)
			}
			filled[i] = v != ""
		}
	}
	if filledColumnsLooked.Get() != nil {
		filledColumnsLooked.Get()(looked)
	}
	return filled
}

// filledColumnsLooked, when a test sets it, is told how many cells each call
// of filledColumns looked at.
var filledColumnsLooked = hook.New[func(cells int)](nil)

func decodePrometheus(r *fetch.HTTPResponse, c *model.Collector) (*Decoded, error) {
	options := promOptions{openMetrics: isOpenMetrics(r)}
	// A prometheus transform passes on only the series its rules, or its
	// include and exclude, pick. So the decoder keeps only those and stops
	// at the first one past limits.max_metrics, as the transform would
	// have. A body of a million series then costs a scrape that keeps ten
	// only what the ten cost. It stops only for the series the transform is
	// sure to make a series of. A series a rule may carry on without is
	// kept and not counted here (prometheusCounts), and the transform
	// counts those it makes. A pre-script, or a python transform, gets
	// every series, and the transform counts what it makes of them.
	if c.Transform.Type == "prometheus" && strings.TrimSpace(c.Transform.PreScript) == "" {
		options.keep = prometheusKeeps(c)
		options.limit = c.Limits.MaxMetrics
		options.counts = prometheusCounts(c)
	}
	metrics, report, err := parseExpositionReporting(r.Body, options)
	if errors.Is(err, model.ErrLimitExceeded) {
		return nil, err
	}
	if err != nil {
		format := "Prometheus exposition"
		if options.openMetrics {
			format = "OpenMetrics exposition"
		}
		return nil, fmt.Errorf("decoding %s: %w", format, err)
	}
	return &Decoded{Kind: "prometheus", Data: model.MetricSet{Metrics: metrics}, Raw: r.Body, Prometheus: report}, nil
}

// prometheusCounts says which of the series the decoder keeps for a
// prometheus transform count against limits.max_metrics while they are
// decoded, by their metric's name and type. Those are the series the
// transform is sure to make a series of each, so a scrape the decoder stops
// for them is one the transform would have stopped. A rule that carries on
// without a series it fails on (error_mode log or ignore) is not sure to.
// Its type and its scale cannot apply to every metric, and a label it
// requires may be missing on a series (applyPrometheusTransform in the
// transform package). The series only such a rule matches took room for
// what the scrape never exported: a response of twenty series of which the
// rule kept five failed under a limit of ten. So they are kept uncounted,
// as what any other response describes is decoded whole. The transform,
// which stops at the first series it makes past the limit, counts those it
// makes. A metric counts when one of the rules that match its name keeps
// every series of it (prometheusRuleKeeps).
//
// It is nil when every kept series counts. That is the case without rules,
// where include and exclude pass a series on or leave it out and nothing
// fails on one. It is also the case with rules none of which carries on
// without a series, as nearly every collector's are, and with a rule whose
// expression does not compile, for which the decoder keeps everything
// (prometheusKeeps).
func prometheusCounts(c *model.Collector) func(name string, typ model.MetricType) bool {
	carriesOn := false
	for i := range c.Metrics {
		rule := &c.Metrics[i]
		if rule.Type == "" && rule.Scale == nil && !requiresALabel(rule) {
			continue
		}
		if rule.ErrorMode == model.ErrorModeLog || rule.ErrorMode == model.ErrorModeIgnore {
			carriesOn = true
			break
		}
	}
	if !carriesOn {
		return nil
	}
	patterns := make([]*regexp.Regexp, len(c.Metrics))
	for i := range c.Metrics {
		pattern := c.Metrics[i].Expression
		if pattern == "" {
			pattern = "^" + regexp.QuoteMeta(c.Metrics[i].Name) + "$"
		}
		re, err := expr.CompileRegex(pattern)
		if err != nil {
			return nil
		}
		patterns[i] = re
	}
	return func(name string, typ model.MetricType) bool {
		for i, re := range patterns {
			if re.MatchString(name) && prometheusRuleKeeps(&c.Metrics[i], typ) {
				return true
			}
		}
		return false
	}
}

// prometheusRuleKeeps says whether a prometheus rule makes a series of
// every series of a metric of a type that its expression, or its name,
// matches. A rule whose error_mode is fail does, or fails the scrape. A rule
// that carries on does unless it can fail on a series of the metric. It can
// fail through its type on a histogram or a summary, which keeps its own,
// and on any other metric when the type is one of those two, which no other
// can become. It can fail through its scale on a histogram or a summary, and
// through a label it requires, read from each series, on any metric.
func prometheusRuleKeeps(rule *model.MetricRule, typ model.MetricType) bool {
	if rule.ErrorMode != model.ErrorModeLog && rule.ErrorMode != model.ErrorModeIgnore {
		return true
	}
	shaped := typ == model.HistogramMetricType || typ == model.SummaryMetricType
	if rule.Type != "" && rule.Type != typ && (shaped || rule.Type == model.HistogramMetricType || rule.Type == model.SummaryMetricType) {
		return false
	}
	if rule.Scale != nil && shaped {
		return false
	}
	return !requiresALabel(rule)
}

// requiresALabel says whether a rule has a label marked required.
func requiresALabel(rule *model.MetricRule) bool {
	for i := range rule.Labels {
		if rule.Labels[i].Required {
			return true
		}
	}
	return false
}

// prometheusKeeps says which metric names a prometheus transform passes on,
// as applyPrometheusTransform decides. With rules, those are the names a
// rule's expression matches, or its name when it has none. Without rules,
// those are the names include matches (every name when it is empty), less
// those exclude matches. An expression that does not compile keeps
// everything, and the transform reports it.
func prometheusKeeps(c *model.Collector) func(string) bool {
	if len(c.Metrics) > 0 {
		patterns := make([]string, 0, len(c.Metrics))
		for _, rule := range c.Metrics {
			pattern := rule.Expression
			if pattern == "" {
				pattern = "^" + regexp.QuoteMeta(rule.Name) + "$"
			}
			patterns = append(patterns, pattern)
		}
		rules, err := expr.CompileRegexes(patterns)
		if err != nil {
			return nil
		}
		return func(name string) bool { return expr.MatchesAny(rules, name) }
	}
	includes, err := expr.CompileRegexes(c.Transform.Include)
	if err != nil {
		return nil
	}
	excludes, err := expr.CompileRegexes(c.Transform.Exclude)
	if err != nil {
		return nil
	}
	if len(includes) == 0 && len(excludes) == 0 {
		return nil
	}
	return func(name string) bool {
		return (len(includes) == 0 || expr.MatchesAny(includes, name)) && !expr.MatchesAny(excludes, name)
	}
}

// decodeYAML decodes a YAML document as the transforms read it. A scalar
// that YAML reads as a timestamp, such as updated: 2024-06-01, is kept as
// the text it was written as. Decoded, it would be a time.Time, which
// neither jq nor a label can use as written.
//
// The body must be one document. A stream of several is refused, as JSON
// with trailing data is, rather than every document after the first being
// silently dropped. A leading --- and an empty document after the first, as
// a trailing --- makes, are not a second document.
//
// The YAML library decodes the document, except one with a mapping of very
// many keys or with many keys written twice. For those the library takes
// time and memory that grow with the square of the document, so they are
// decoded, and refused, in time and memory linear in it (yamlkeys.go).
//
// The library panics on some documents it should refuse. A merge into a
// mapping that has a sequence or a mapping for a key, `<<: {[x]: 1}` beside
// a key that is no text, hashes what cannot be hashed. The panic took the
// probe with it: an internal error with a stack in the log on every scrape.
// Now it is the decode's failure instead (yamlPanicked). So is a panic of
// the exporter's own code here, which says that it is one and where.
func decodeYAML(body []byte) (any, error) {
	return yamlReading{large: yamlLargeMapping}.decode(body)
}

// decodeYAMLDocuments is the body as the list of its documents
// (yamlReading.documents).
func decodeYAMLDocuments(body []byte) (any, error) {
	return yamlReading{large: yamlLargeMapping, list: true}.decode(body)
}

// errYAMLSecondDocument is the refusal of a body of more than one document.
var errYAMLSecondDocument = errors.New("the body holds more than one YAML document (separated by ---); set response.yaml.documents: list to read them as a list")

func (r yamlReading) decode(body []byte) (v any, err error) {
	defer func() {
		if failed := recover(); failed != nil {
			v, err = nil, yamlPanicked(failed, yamlPanicPlace())
		}
	}()
	decoder := yaml.NewDecoder(bytes.NewReader(body))
	if r.list {
		return r.documents(decoder)
	}
	var root yaml.Node
	if err := decoder.Decode(&root); errors.Is(err, io.EOF) {
		// An empty document.
		return nil, nil
	} else if err != nil {
		return nil, yamlFailure(err)
	}
	for {
		var next yaml.Node
		err := decoder.Decode(&next)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, yamlFailure(err)
		}
		if !emptyYAMLDocument(&next) {
			return nil, errYAMLSecondDocument
		}
	}
	v, _, err = r.document(&root, false)
	return v, err
}

// documents is the body as the list of its documents, in order, for
// response.yaml.documents: list. A document that holds nothing, such as the
// one a trailing --- begins, is not in the list, so an empty body is the
// empty list. A document written null is a null in it. Each is decoded as
// the one document of a body is, and the first refused one refuses the body.
//
// The library keeps a document's anchors for the documents after it, so an
// alias may stand for a node of an earlier one. That node was marked when
// its document was decoded (markYAMLWholeNumbers). So once a document had a
// whole number marked, every later one is checked for marked text.
func (r yamlReading) documents(decoder *yaml.Decoder) (any, error) {
	list := []any{}
	marked := false
	for {
		var root yaml.Node
		err := decoder.Decode(&root)
		if errors.Is(err, io.EOF) {
			return list, nil
		}
		if err != nil {
			return nil, yamlFailure(err)
		}
		if emptyYAMLDocument(&root) {
			continue
		}
		var v any
		if v, marked, err = r.document(&root, marked); err != nil {
			return nil, err
		}
		list = append(list, v)
	}
}

// document is the value of one parsed document. marked says a document
// before it had a whole number marked, and whole whether one has by now.
func (r yamlReading) document(root *yaml.Node, marked bool) (v any, whole bool, err error) {
	timestampsAsText(root, map[*yaml.Node]bool{})
	whole = markYAMLWholeNumbers(root, false) || marked
	if v, err = r.value(root); err != nil {
		return nil, whole, err
	}
	if err := yamlKeysAsText(root); err != nil {
		return nil, whole, err
	}
	if whole {
		v = yamlWholeNumbers(v)
	}
	return v, whole, nil
}

// yamlPlace is where a panic was raised: the file, without its directory,
// the line and the function, with its package's name, and whether that is
// the YAML library's.
type yamlPlace struct {
	file     string
	line     int
	function string
	library  bool
}

// yamlLibrary is the YAML library's package, and yamlRaisesAgain the
// function of it that recovers every panic of a decoding and raises again
// one that is not the library's own error (yaml.go, handleErr).
const (
	yamlLibrary     = "gopkg.in/yaml.v3"
	yamlRaisesAgain = "yaml.v3.handleErr"
)

// yamlPanicPlace is where the panic being recovered was raised. It is for the
// deferred function that recovers it. During that function, what panicked is
// still on the stack: below that function is the runtime, which called it,
// and below the runtime is what was running.
//
// The place is the innermost function there of the YAML library or of the
// exporter. Standard library functions are skipped: the runtime's own, which
// raises a runtime error, reflect's, which the library sets a map through,
// and any other one the two called. So is the library's function that passes
// a panic on, below which is what raised it. So a panic is the library's
// when the library was running, and the exporter's own, a defect here, when
// the exporter was.
func yamlPanicPlace() yamlPlace {
	for size := 64; ; size *= 8 {
		callers := make([]uintptr, size)
		callers = callers[:runtime.Callers(1, callers)]
		frames := runtime.CallersFrames(callers)
		raised := false
		for more := len(callers) > 0; more; {
			var frame runtime.Frame
			frame, more = frames.Next()
			in, function := yamlFunction(frame.Function)
			switch first, _, _ := strings.Cut(in, "/"); {
			case !strings.Contains(first, "."):
				// The standard library's: first of them the runtime's panic.
				raised = true
			case raised && function != yamlRaisesAgain:
				return yamlPlace{file: filepath.Base(frame.File), line: frame.Line, function: function, library: in == yamlLibrary}
			}
		}
		if len(callers) < size {
			// Not on the stack, which this function's caller is.
			return yamlPlace{file: "an unknown file", function: "an unknown function"}
		}
	}
}

// yamlFunction is the path of the package of a function named as the
// runtime names it (`gopkg.in/yaml%2ev3.(*decoder).mapping`), and the
// function's name with its package's (`yaml.v3.(*decoder).mapping`). The
// package path ends at the first dot after its last slash. The name of a
// method or of a function with type arguments may hold both after a
// bracket. A dot in the last part of the path is written %2e.
func yamlFunction(name string) (in, function string) {
	path := name
	if bracket := strings.IndexAny(name, "(["); bracket >= 0 {
		path = name[:bracket]
	}
	last := strings.LastIndexByte(path, '/') + 1
	dot := strings.IndexByte(path[last:], '.')
	if dot < 0 {
		dot = len(path) - last
	}
	return strings.ReplaceAll(name[:last+dot], "%2e", "."), strings.ReplaceAll(name[last:], "%2e", ".")
}

// yamlPanicked is the error for a document the decoding panicked on with
// failed, at a place: in the panic's words and without a stack.
//
// A panic of the YAML library is the library failing on the document. A
// panic of the exporter's own code is a defect of the exporter. The error
// says so and gives the place for whoever is to find it: the document may
// be a good one, and nothing the operator changes in it is known to help.
//
// A runtime error's words can hold numbers from the document, an index or a
// length. So such a failure is recognised (model.SameFailureAs) by its text
// up to there and by the place. It is one failure to the log whatever the
// numbers, and a different one from a runtime error raised elsewhere. No
// line is part of what a failure is recognised by: the file and the
// function are the place in any build.
//
// The panic's words are whatever was raised, which may be long. Only their
// first yamlPartBytes bytes are shown, with their full length, so that what
// the error says after them is still read.
func yamlPanicked(failed any, at yamlPlace) error {
	said := fmt.Sprint(failed)
	_, ours := failed.(runtime.Error)
	// same is the words as the failure is recognised by them: the words
	// themselves, unless they were cut.
	same := said
	if head := headOf(said, yamlPartBytes); head < len(said) {
		said, same = said[:head]+cutMark(len(said), false), said[:head]+cutMark(len(said), true)
	}
	if at.library {
		const library = "the YAML library failed on the document: "
		err := errors.New(library + said)
		if ours {
			return model.SameFailureAs(err, fmt.Sprintf("%sruntime error (%s %s)", library, at.file, at.function))
		}
		if same != said {
			return model.SameFailureAs(err, library+same)
		}
		return err
	}
	const exporter, report = "the exporter failed on the YAML document (%s %s): %s", "; this is a defect of the exporter and not of the document, please report it"
	err := fmt.Errorf(exporter+report, fmt.Sprintf("%s:%d", at.file, at.line), at.function, said)
	if ours {
		return model.SameFailureAs(err, fmt.Sprintf(exporter, at.file, at.function, "runtime error"))
	}
	return model.SameFailureAs(err, fmt.Sprintf(exporter+report, at.file, at.function, same))
}

// yamlFailure gives an error of the YAML library the text the failure is
// recognised by (model.SameFailureAs). That is its text without the lines it
// names: they are where in the body it happened, not part of what the
// failure is to the log. The message is unchanged, except for a list of
// problems longer than yamlProblemsShown (yamlProblems).
//
// The library keeps the line only in the text it writes, so here, and only
// here, the text is read for it, in the forms the library itself writes
// (gopkg.in/yaml.v3 v3.0.1, decode.go):
//
//   - A scanner's or a parser's error is `yaml: line N: problem`.
//   - A *yaml.TypeError lists its problems, each `line N: problem`. The one
//     such problem a document decoded into plain values has, a key written
//     twice, ends with the line of the first, `already defined at line N`.
//   - Every other error of the library has no line: an unknown anchor, an
//     anchor that holds itself, excessive aliasing, a merge of something
//     that is no mapping, a tagged value that does not fit its tag.
//
// A text in none of these forms is recognised by all of it, as before.
//
// The library counts lines from nought and writes no line at all for line
// nought (decode.go, fail). A scanner's or a parser's error on the
// document's first line is `yaml: problem`; on any other it is `yaml: line
// N: problem`. If the line were only marked, as in a list of problems, a
// failure that moved to or from the first line would read as another
// failure to the log. So such an error is recognised by its problem alone,
// `yaml: problem`, which is how the first line's already reads: the words
// `line N: ` are left out, not replaced.
//
// An error that holds a part of the document in full holds only its start
// (yamlPartCut). A problem with a key written twice holds only the start of
// the key (yamlKeyCut). A document the parser refuses for its depth is
// refused in the exporter's words (yamlParserDepth). Every other error reads
// as the library wrote it.
func yamlFailure(err error) error {
	if problems, ok := err.(*yaml.TypeError); ok { //nolint:errorlint // the library returns its list of problems as it is, wrapped in nothing
		return yamlProblems(problems)
	}
	const library = "yaml: "
	text := err.Error()
	if short, same, cut := yamlPartCut(text); cut {
		// A new error, of the short text alone: the library's holds the whole.
		return model.SameFailureAs(errors.New(short), same)
	}
	problem, ok := strings.CutPrefix(text, library)
	if !ok {
		return err
	}
	if line, deep := yamlParserDepth(problem); deep {
		return yamlTooDeepAt(line)
	}
	if same := withoutYAMLLines(problem); same != problem {
		return model.SameFailureAs(err, library+strings.TrimPrefix(same, "line "+model.MovingMark+": "))
	}
	return err
}

// yamlParserDepth reports whether problem is the YAML library's parser
// refusing a document for its depth, and the line it names, "" when it
// names none.
//
// The parser bounds nesting by indentation and nesting in brackets, each at
// 10,000 levels (gopkg.in/yaml.v3 v3.0.1, scannerc.go, max_indents and
// max_flow_level). It refuses a document past either in the same words,
// `exceeded max depth of 10000`, after a line unless that is the document's
// first. The line is where the level too many opens or, for indentation
// levels, that of the last key or value written before them (the scanner's
// mark of its last simple key). Every level of either kind is a sequence or
// a mapping, so such a document nests deeper than a response may
// (MaxDepth). So does one the parser lets through because it nests both
// ways, or through an alias, which the exporter refuses itself
// (yamlTooDeep). That was one mistake read as two, and the library's words
// do not say what the 10000 bounds. So the parser's refusal is given the
// exporter's words.
//
// Only that text is recognised, whole, and only with the depth that is
// MaxDepth. If the library came to bound a document elsewhere, or to word
// its refusal differently, its error would read as the library wrote it.
func yamlParserDepth(problem string) (line string, deep bool) {
	rest, deep := strings.CutSuffix(problem, fmt.Sprintf("exceeded max depth of %d", MaxDepth))
	if !deep || rest == "" {
		return "", deep
	}
	rest, lined := strings.CutPrefix(rest, "line ")
	line, ended := strings.CutSuffix(rest, ": ")
	// A line as the library writes one: a number from 1, in digits alone.
	if !lined || !ended || line == "" || line[0] == '0' || strings.Trim(line, "0123456789") != "" {
		return "", false
	}
	return line, true
}

// yamlProblemsShown is how many of a document's problems its error lists;
// the rest are counted.
const yamlProblemsShown = 10

// yamlProblems is the error for a document the YAML library refused with a
// list of problems, and what that failure is recognised by.
//
// The library lists a key written k times as k(k-1)/2 problems, one for
// each two of them, so the list grows with the square of the document. 1200
// lines of `a: 1` (6 kB) are 719,400 problems and 40 MB of text, which would
// be logged as one line and answered to the scraper. So the error lists the
// first yamlProblemsShown problems as the library words them, and says how
// many more there were. A list no longer than that is the library's own
// error, untouched. The text of the whole list is never made.
//
// The failure is recognised by its problems without their lines, each
// written once however many times it is listed. So a list of items that
// each write a key twice has one problem per item, and is the same failure
// when it grows by an item. At most yamlProblemsShown different problems
// are told apart. Past that the recognised text ends, like the error, with
// the mark for how many more there are.
//
// A problem with a key written twice holds the key, of which only the start
// is shown (yamlKeyCut), so that all ten problems of a long key are read.
// The error is then a list of the cut problems, and the library's error,
// which holds the keys whole, is let go of.
func yamlProblems(problems *yaml.TypeError) error {
	var err error = problems
	// moved is whether the failure is recognised by another text than its
	// own: the count of the problems left out is no part of it.
	moved := len(problems.Errors) > yamlProblemsShown
	shown := problems.Errors
	if moved {
		more := "problems"
		if len(problems.Errors) == yamlProblemsShown+1 {
			more = "problem"
		}
		// A copy, so that the library's list can be let go of.
		shown = append(slices.Clone(problems.Errors[:yamlProblemsShown]), fmt.Sprintf("... and %d more %s", len(problems.Errors)-yamlProblemsShown, more))
		err = &yaml.TypeError{Errors: shown}
	}
	for i := range min(len(problems.Errors), yamlProblemsShown) {
		short, cut := yamlKeyCut(problems.Errors[i], false)
		if !cut {
			continue
		}
		if !moved {
			// A copy here too: the library's list holds the keys whole.
			shown, moved = slices.Clone(shown), true
			err = &yaml.TypeError{Errors: shown}
		}
		shown[i] = short
	}
	same := make([]string, 0, min(len(problems.Errors), yamlProblemsShown+1))
	var masked []byte
listed:
	for _, problem := range problems.Errors {
		if short, cut := yamlKeyCut(problem, true); cut {
			problem = short
		}
		masked = appendWithoutYAMLLines(masked[:0], problem)
		for _, known := range same {
			if known == string(masked) {
				continue listed
			}
		}
		if len(same) == yamlProblemsShown {
			same = append(same, "... and "+model.MovingMark+" more problems")
			break
		}
		moved = moved || string(masked) != problem
		same = append(same, string(masked))
	}
	if !moved && len(same) == len(problems.Errors) {
		return err
	}
	return model.SameFailureAs(err, (&yaml.TypeError{Errors: same}).Error())
}

// withoutYAMLLines is a problem of the YAML library with the mark of a
// position (model.MovingMark) in place of the line it starts with, as in
// `line 12: did not find expected key`, and of the line a key written twice
// ends with. A problem that starts with no line is returned as it is.
func withoutYAMLLines(problem string) string {
	return string(appendWithoutYAMLLines(nil, problem))
}

// appendWithoutYAMLLines adds to text what withoutYAMLLines makes of
// problem. A list of problems is read through it into one buffer, so that a
// problem listed many times costs no text of its own.
func appendWithoutYAMLLines(text []byte, problem string) []byte {
	const starts, ends = "line ", " already defined at line "
	rest, ok := strings.CutPrefix(problem, starts)
	if !ok {
		return append(text, problem...)
	}
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	if digits == 0 || !strings.HasPrefix(rest[digits:], ": ") {
		return append(text, problem...)
	}
	rest = rest[digits:]
	text = append(append(text, starts...), model.MovingMark...)
	// The line a key written twice ends with: the digits the problem ends
	// with, after the words for it.
	first := len(rest)
	for first > 0 && rest[first-1] >= '0' && rest[first-1] <= '9' {
		first--
	}
	if first < len(rest) && strings.HasSuffix(rest[:first], ends) && strings.HasPrefix(rest, ": mapping key ") {
		return append(append(text, rest[:first]...), model.MovingMark...)
	}
	return append(text, rest...)
}

// emptyYAMLDocument reports whether a document holds nothing, not even an
// explicit null.
func emptyYAMLDocument(document *yaml.Node) bool {
	if len(document.Content) == 0 {
		return true
	}
	content := document.Content[0]
	return len(document.Content) == 1 && content.Kind == yaml.ScalarNode && content.ShortTag() == "!!null" && content.Value == "" && content.Style == 0
}

// timestampsAsText retags every timestamp scalar under n as a string.
func timestampsAsText(n *yaml.Node, seen map[*yaml.Node]bool) {
	if n == nil || seen[n] {
		return
	}
	seen[n] = true
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!timestamp" {
		n.Tag = "!!str"
	}
	for _, child := range n.Content {
		timestampsAsText(child, seen)
	}
	timestampsAsText(n.Alias, seen)
}
