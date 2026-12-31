package decode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The graphite decoder reads Graphite series in either of the two forms they
// travel in, and hands every transform the same document:
//
//   - The render API's JSON, which a graphite collector asks for:
//     [{"target": "app.web01.requests", "tags": {...}, "datapoints": [[42, 1727000000], [null, 1727000060]]}]
//   - Carbon's plaintext lines, as a localfile collector reads them from a
//     file: `app.web01.requests 42 1727000000`, a tagged path written
//     `cpu.load;env=prod;host=a`. A path given several times is one series
//     with several points.
//
// The document is
//
//	{"series": [{"path": "app.web01.requests", "segments": ["app", "web01", "requests"],
//	             "tags": {"name": "app.web01.requests"}, "value": 42, "time": 1727000000,
//	             "points": [[40, 1726999940], [42, 1727000000]]}]}
//
// where value is the series' points reduced to one by
// decoder.graphite.value (by default the newest point, which is what a
// dashboard shows), time is the newest point's, in Unix seconds, and points
// is every point with a value, oldest first. A metric rule reads it like any
// JSON, with items: .series[].
//
// A point without a value (null in the render API, NaN or an infinity on a
// carbon line) is left out, since Graphite means by it that nothing was
// written. A series left with no point is left out altogether: it would
// otherwise reach the rules as a series without a value and fail them on
// every scrape. Also left out are a series whose newest point is older than
// decoder.graphite.max_age, as its writer has stopped, and a series the
// render API answered twice, path, tags and points alike, because two
// expressions matched it. What was left out is reported with the document
// (GraphiteReport), for the self-metrics and the log.
//
// A graphite collector's answer must be render JSON. Anything else, such as
// the HTML of a login page in front of Graphite or a JSON error, is refused
// as what it is, rather than read as carbon lines that fail on the first
// line.

// graphiteNow is the clock max_age and a carbon line without a timestamp
// are measured against; a test sets it.
var graphiteNow = hook.New(time.Now)

// GraphiteReport is what the graphite decoder left out of its document.
type GraphiteReport struct {
	// NoPoints, Stale and Duplicates count the series left out: with no
	// point that has a value, with the newest older than max_age, and
	// answered twice.
	NoPoints, Stale, Duplicates int
	// SkippedLines counts the carbon lines skipped under invalid_lines:
	// skip. FirstSkipped says which was first and why. It is an error, so
	// that the log takes it for the same failure when only the line it
	// names differs (model.SameFailureText).
	SkippedLines int
	FirstSkipped error
}

// LeftOut is how many series were left out.
func (r *GraphiteReport) LeftOut() int { return r.NoPoints + r.Stale + r.Duplicates }

// carbonMillisecondsAbove is the smallest carbon timestamp taken for
// milliseconds: 1e11 seconds is in the year 5138, and 1e11 milliseconds in
// 1973, so no timestamp written by anything running today is ambiguous.
const carbonMillisecondsAbove = 1e11

// graphitePoint is one point of a series, its time in Unix seconds.
type graphitePoint struct{ value, time float64 }

// graphiteSeries is one series as read, before its points are reduced.
type graphiteSeries struct {
	path   string
	tags   map[string]string
	points []graphitePoint
}

// impliesGraphite reports whether the collector's request type is one whose
// decoder is graphite (fetch.RequestType.Decoder), a Graphite render API,
// which answers render JSON and never carbon lines.
func impliesGraphite(c *model.Collector) bool {
	rt := fetch.RequestTypes[c.Request.Type]
	return rt != nil && rt.Decoder == "graphite"
}

// decodeGraphite reads render JSON, a body starting with [, or carbon lines.
func decodeGraphite(r *fetch.HTTPResponse, c *model.Collector) (*Decoded, error) {
	settings := c.Decoder.Graphite
	if how := settings.Value; how != "" && !slices.Contains(model.GraphiteValues, how) {
		return nil, fmt.Errorf("unknown decoder.graphite.value %q; want one of %s", how, strings.Join(model.GraphiteValues, ", "))
	}
	now := graphiteNow.Get()()
	report := &GraphiteReport{}
	var series []*graphiteSeries
	var err error
	body := bytes.TrimSpace(r.Body)
	switch {
	case len(body) > 0 && body[0] == '[':
		series, err = parseGraphiteRender(body, report)
	case impliesGraphite(c):
		// The start of the answer is a value of it, which a probe's caller
		// is not told; that it is empty is no value.
		start := answerStart(body)
		shown := model.ShownAs(start, start)
		if len(body) == 0 {
			shown = shown.ForCaller(start)
		}
		err = model.Errorf("the Graphite server did not answer with render JSON, a list of series; %s", shown)
	default:
		series, err = parseCarbonLines(r.Body, now, settings.InvalidLines == "skip", report)
	}
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(series))
	for _, s := range series {
		document, leftOut := s.document(settings, now)
		switch leftOut {
		case "":
			out = append(out, document)
		case "no points":
			report.NoPoints++
		case "stale":
			report.Stale++
		}
	}
	return &Decoded{Kind: "graphite", Data: map[string]any{"series": out}, Raw: r.Body, Graphite: report}, nil
}

// answerStart describes the start of an answer that is not what was asked
// for, as much as a log line needs to tell a login page from an error.
// It is a value of the answer, so the error that shows it shows it as one
// (model.ShownAs), withheld from a probe's caller.
func answerStart(body []byte) string {
	if len(body) == 0 {
		return "the answer is empty"
	}
	const most = 80
	if len(body) > most {
		return fmt.Sprintf("the answer starts %q…", body[:most])
	}
	return fmt.Sprintf("the answer is %q", body)
}

// parseGraphiteRender reads the render API's format=json answer. A series
// answered twice — path, tags and points alike — is kept once.
func parseGraphiteRender(body []byte, report *GraphiteReport) ([]*graphiteSeries, error) {
	var raw []struct {
		Target     string         `json:"target"`
		Tags       map[string]any `json:"tags"`
		Datapoints [][]any        `json:"datapoints"`
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	if err := d.Decode(&raw); err != nil {
		return nil, fmt.Errorf("graphite render JSON: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("graphite render JSON: trailing data after the list of series")
	}
	out := make([]*graphiteSeries, 0, len(raw))
	seen := map[string]bool{}
	for i, entry := range raw {
		if entry.Target == "" && entry.Tags == nil {
			return nil, model.Errorf("graphite render JSON: series %d: the series %s has no path", model.Position(i), model.Quoted(entry.Target))
		}
		s := &graphiteSeries{}
		s.path, s.tags = renderName(entry.Target, entry.Tags)
		// The render API's own tags, when it gives them, are the series'
		// tags as Graphite knows them, and a function such as alias() may
		// have given the series a target that is not its path. Empty tags
		// are none given: every series Graphite tags has a name.
		if len(entry.Tags) > 0 {
			s.tags = map[string]string{}
			for name, value := range entry.Tags {
				// A null is no value, and no tag.
				if value != nil {
					s.tags[name] = fmt.Sprint(value)
				}
			}
			// carbonapi leaves name out of the tags of some function
			// results; the document always has it.
			if s.tags["name"] == "" {
				s.tags["name"] = s.path
			}
		}
		for j, point := range entry.Datapoints {
			if len(point) != 2 {
				return nil, model.Errorf("graphite render JSON: series %s point %d has %d elements, not [value, timestamp]", model.Quoted(entry.Target), model.Position(j), len(point))
			}
			if point[0] == nil {
				continue
			}
			value, okValue := jsonFloat(point[0])
			at, okTime := jsonFloat(point[1])
			if !okValue || !okTime {
				return nil, model.Errorf("graphite render JSON: series %s point %d is %s, not [value, timestamp] as numbers", model.Quoted(entry.Target), model.Position(j), shownPoint(point))
			}
			s.points = append(s.points, graphitePoint{value, at})
		}
		key := seriesKey(s.path, s.tags) + fmt.Sprint(s.points)
		if seen[key] {
			report.Duplicates++
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out, nil
}

// renderName is the path of a render target, and the tags it is written with.
// given are the tags the render API gave the series, whose name says where
// the path ends when the target is that name with its tags after it: a quote
// or a bracket in it, as in disk.o'neil;dc=a, is then a character like any
// other. A target that does not read as a tagged name, as alias() may make
// one with "CPU; load", is the series' name as it is, whether or not the
// render API gives tags, which graphite-web does since 1.1.
func renderName(target string, given map[string]any) (string, map[string]string) {
	if name, ok := given["name"].(string); ok && name != "" && strings.HasPrefix(target, name+";") {
		if path, tags, err := parseGraphitePath(target, false); err == nil && path == name {
			return path, tags
		}
	}
	path, tags, err := parseGraphitePath(target, true)
	if err != nil {
		return target, map[string]string{"name": target}
	}
	return path, tags
}

// shownPoint is a point of the render API's answer that is not a [value,
// timestamp] pair of numbers, for the error that says so. It is written as
// fmt's %v writes the point: text and numbers as they are, null as <nil>, an
// array as its items between brackets, and an object as map[key:value ...]
// with its keys in order. When long, only its start is shown, as model.Bare
// shows a name. The whole point, which may be most of the answer, is not
// written out just to find its start and its length.
func shownPoint(point []any) model.QuotedValue {
	start := textStart{head: make([]byte, 0, shownPointBytes+1)}
	start.value(point)
	if start.whole == len(start.head) {
		return model.Bare(start.head)
	}
	head := start.head[:headOf(string(start.head), shownPointBytes)]
	return model.ShownAs(string(head)+cutMark(start.whole, false), string(head)+cutMark(start.whole, true))
}

// shownPointBytes is how much of a point its error shows, which is how much
// of a value model.QuoteValue shows.
const shownPointBytes = 64

// textStart is the start of a text written in parts, no more of it than its
// head has room for, and how long the whole text is.
type textStart struct {
	head  []byte
	whole int
}

func (s *textStart) text(part string) {
	s.whole += len(part)
	s.head = append(s.head, part[:min(len(part), cap(s.head)-len(s.head))]...)
}

// value writes a value decoded from JSON as fmt's %v does.
func (s *textStart) value(v any) {
	switch v := v.(type) {
	case nil:
		s.text("<nil>")
	case string:
		s.text(v)
	case json.Number:
		s.text(string(v))
	case []any:
		s.text("[")
		for i, item := range v {
			if i > 0 {
				s.text(" ")
			}
			s.value(item)
		}
		s.text("]")
	case map[string]any:
		s.text("map[")
		for i, key := range model.SortedKeys(v) {
			if i > 0 {
				s.text(" ")
			}
			s.text(key)
			s.text(":")
			s.value(v[key])
		}
		s.text("]")
	default:
		// A boolean, and nothing else: no other value is decoded from JSON.
		s.text(fmt.Sprint(v))
	}
}

// jsonFloat reads a render JSON number. graphite-web writes an infinite
// value as 1e9999 or -1e9999, which parses to an infinity with ErrRange; it
// is taken as the infinity, which the series document then leaves out like
// a null, rather than failing every series of the answer.
func jsonFloat(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	if err != nil && errors.Is(err, strconv.ErrRange) && math.IsInf(f, 0) {
		return f, true
	}
	return f, err == nil
}

// parseCarbonLines reads carbon plaintext, a `<path> <value> [<timestamp>]`
// per line. A missing timestamp, or -1, is now, as carbon takes it. Blank
// lines and lines starting with # are skipped. With skip, a line that cannot
// be read is skipped too and counted in report; without, it fails the decode.
func parseCarbonLines(body []byte, now time.Time, skip bool, report *GraphiteReport) ([]*graphiteSeries, error) {
	var out []*graphiteSeries
	byKey := map[string]*graphiteSeries{}
	for number, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		path, tags, point, err := parseCarbonLine(line, now)
		if err != nil {
			err = model.Errorf("carbon line %d: %w", model.Position(number+1), err)
			if !skip {
				return nil, err
			}
			if report.SkippedLines == 0 {
				// Bounded as a decode error is (failurebound.go), though it
				// quotes no more than the start of the line.
				report.FirstSkipped = boundedFailure(err)
			}
			report.SkippedLines++
			continue
		}
		key := seriesKey(path, tags)
		s := byKey[key]
		if s == nil {
			s = &graphiteSeries{path: path, tags: tags}
			byKey[key] = s
			out = append(out, s)
		}
		s.points = append(s.points, point)
	}
	return out, nil
}

// parseCarbonLine reads one carbon line. Its value and its timestamp are
// read as a rule reads a number in text (model.ParseFloat), and the
// timestamp must be finite. Go's other ways
// of writing a number are not numbers here: digits separated by underscores
// (1_000) and hexadecimal floating-point (0x1p-2). A line with them is not a
// carbon line.
func parseCarbonLine(line string, now time.Time) (string, map[string]string, graphitePoint, error) {
	fields := strings.Fields(line)
	if len(fields) != 2 && len(fields) != 3 {
		return "", nil, graphitePoint{}, model.Errorf("%s has %d fields; want <path> <value> <timestamp>", model.Quoted(line), len(fields))
	}
	path, tags, err := parseGraphitePath(fields[0], false)
	if err != nil {
		return "", nil, graphitePoint{}, err
	}
	value, err := model.ParseFloat(fields[1])
	if err != nil {
		return "", nil, graphitePoint{}, model.Errorf("the value %s is not a number", model.Quoted(fields[1]))
	}
	at := float64(now.Unix())
	if len(fields) == 3 {
		stamp, err := model.ParseFloat(fields[2])
		switch {
		// NaN and the infinities are numbers to a rule but no time: a line
		// stamped with one was left out as a series without points.
		case err != nil, math.IsNaN(stamp), math.IsInf(stamp, 0):
			return "", nil, graphitePoint{}, model.Errorf("the timestamp %s is not a number of Unix seconds", model.Quoted(fields[2]))
		case stamp >= carbonMillisecondsAbove:
			return "", nil, graphitePoint{}, model.Errorf("the timestamp %s is in milliseconds, it seems; carbon lines take Unix seconds", model.Quoted(fields[2]))
		case stamp != -1:
			at = stamp
		}
	}
	return path, tags, graphitePoint{value, at}, nil
}

// parseGraphitePath splits a path from its tags, as Graphite writes a tagged
// series: name;tag=value;tag=value. The tags always hold name, the path,
// which a tag called name does not replace, as in carbon. The path ends
// at the first ;. In a render target that is the first one outside brackets
// and quotes, because a function's name for its result, such as
// movingAverage(cpu.load;env=prod,'5min'), holds its argument's tags, which
// are not the result's. A carbon line names a stored series and no function,
// so a quote or a bracket in its path, as in disk.o'neil;dc=a, is a character
// like any other, as carbon reads it. The tags after the path are
// split on every ;, which no tag value may hold. A value may hold quotes and
// brackets, as owner=o'neil does.
func parseGraphitePath(raw string, render bool) (string, map[string]string, error) {
	path, rest, tagged := strings.Cut(raw, ";")
	if render {
		path, rest, tagged = cutTopLevel(raw)
	}
	if path == "" {
		return "", nil, model.Errorf("the series %s has no path", model.Quoted(raw))
	}
	tags := map[string]string{}
	for tagged {
		var tag string
		tag, rest, tagged = strings.Cut(rest, ";")
		name, value, ok := strings.Cut(tag, "=")
		if !ok || name == "" {
			return "", nil, model.Errorf("the series %s has a tag %s that is not name=value", model.Quoted(raw), model.Quoted(tag))
		}
		tags[name] = value
	}
	tags["name"] = path
	return path, tags, nil
}

// cutTopLevel cuts s at its first ; outside brackets and quotes.
func cutTopLevel(s string) (before, after string, found bool) {
	depth := 0
	var quote rune
	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '(' || r == '[' || r == '{':
			depth++
		case (r == ')' || r == ']' || r == '}') && depth > 0:
			depth--
		case r == ';' && depth == 0:
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// seriesKey tells series apart by path and tags, whatever order a line
// wrote the tags in.
func seriesKey(path string, tags map[string]string) string {
	var b strings.Builder
	b.WriteString(path)
	for _, name := range model.SortedKeys(tags) {
		b.WriteString(";")
		b.WriteString(name)
		b.WriteString("=")
		b.WriteString(tags[name])
	}
	return b.String()
}

// document is the series as the transforms see it, or why it is left out:
// "no points" when it has no point with a value, "stale" when its newest is
// older than max_age.
func (s *graphiteSeries) document(cfg model.GraphiteConfig, now time.Time) (map[string]any, string) {
	points := make([]graphitePoint, 0, len(s.points))
	for _, p := range s.points {
		if isFinite(p.value) && isFinite(p.time) {
			points = append(points, p)
		}
	}
	if len(points) == 0 {
		return nil, "no points"
	}
	// Oldest first; points written for the same time keep their order, so
	// the last written is the newest.
	sort.SliceStable(points, func(i, j int) bool { return points[i].time < points[j].time })
	newest := points[len(points)-1]
	if maxAge := time.Duration(cfg.MaxAge); maxAge > 0 {
		if secondsSince(newest.time, now) > maxAge.Seconds() {
			return nil, "stale"
		}
	}
	value := reduceGraphitePoints(cfg.Value, points)
	segments := strings.Split(s.path, ".")
	segmentValues := make([]any, len(segments))
	for i, segment := range segments {
		segmentValues[i] = segment
	}
	tags := make(map[string]any, len(s.tags))
	for name, tag := range s.tags {
		tags[name] = tag
	}
	pointValues := make([]any, len(points))
	for i, p := range points {
		pointValues[i] = []any{p.value, p.time}
	}
	return map[string]any{
		"path":     s.path,
		"segments": segmentValues,
		"tags":     tags,
		"value":    value,
		"time":     newest.time,
		"points":   pointValues,
	}, ""
}

// secondsSince is how many seconds before now a time in Unix seconds is. It
// is counted in floats, since a time a server or a file chose may be one that
// neither an int64 nor a time.Time holds.
func secondsSince(at float64, now time.Time) float64 {
	return float64(now.Unix()) - at + float64(now.Nanosecond())/float64(time.Second)
}

// reduceGraphitePoints is decoder.graphite.value applied to points, which
// hold at least one and are oldest first. Unset, or last, it is the newest.
func reduceGraphitePoints(how string, points []graphitePoint) float64 {
	switch how {
	case "max", "min":
		out := points[0].value
		for _, p := range points[1:] {
			if how == "max" && p.value > out || how == "min" && p.value < out {
				out = p.value
			}
		}
		return out
	case "sum", "avg":
		sum := 0.0
		for _, p := range points {
			sum += p.value
		}
		if how == "avg" {
			if math.IsInf(sum, 0) {
				// The sum is past what a float holds, and the average, which
				// lies between the points, is not.
				mean := 0.0
				for _, p := range points {
					mean += p.value / float64(len(points))
				}
				return mean
			}
			return sum / float64(len(points))
		}
		return sum
	}
	return points[len(points)-1].value
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// looksLikeCarbon reports whether a body without a content type that says
// what it is reads as carbon lines: every line is `<path> <number> <number>`,
// and some path has a dot or a tag. A Prometheus sample line, whose
// timestamp would also be a third number, cannot have those in its name.
func looksLikeCarbon(body []byte) bool {
	dotted, lines := false, 0
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || strings.ContainsAny(fields[0], `{}"`) {
			return false
		}
		for _, number := range fields[1:] {
			if _, err := strconv.ParseFloat(number, 64); err != nil {
				return false
			}
		}
		if strings.ContainsAny(fields[0], ".;") {
			dotted = true
		}
		lines++
	}
	return lines > 0 && dotted
}
