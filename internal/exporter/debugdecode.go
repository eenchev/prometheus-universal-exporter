package exporter

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/antchfx/xmlquery"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// Pick values, for a body that is not JSON: what the collector's decoder
// makes of it, so that the values the Collectors page shows to pick from are
// the ones the rules read (pages/pick.js). JSON the page reads itself.

// debugDecodeRequest is what /debug/decode takes: the collector's YAML, of
// which only how it decodes is read, and the pasted body.
type debugDecodeRequest struct {
	Collector   string `json:"collector"`
	Body        string `json:"body"`
	ContentType string `json:"content_type"`
}

// debugDecoded is what /debug/decode answers: Error alone, or the decoder,
// and one of Document, the values a jq rule reads; Table; Markup, the nodes
// of an XML or HTML document; and Text.
type debugDecoded struct {
	Error    string          `json:"error,omitempty"`
	Decoder  string          `json:"decoder,omitempty"`
	Document json.RawMessage `json:"document,omitempty"`
	Table    *debugTable     `json:"table,omitempty"`
	Markup   []any           `json:"markup,omitempty"`
	Text     *string         `json:"text,omitempty"`
}

// debugTable is the rows of a CSV body, each its cells in the order of
// Columns: the header's names, or the numbers from 1 that a rule names the
// columns by where there is no header.
type debugTable struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// debugMaxMarkupNodes is how many nodes of a document the page is sent: a
// tree of more is no longer one to pick from by eye.
const debugMaxMarkupNodes = 50000

func (s *Server) debugDecodeHandler(w http.ResponseWriter, r *http.Request) {
	refuse := func(code int, err error) { writeDebugJSON(w, code, debugDecoded{Error: err.Error()}) }
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		refuse(http.StatusMethodNotAllowed, errors.New("use POST to decode a body on the Collectors page"))
		return
	}
	if err := debugSameOrigin(r); err != nil {
		refuse(http.StatusForbidden, err)
		return
	}
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		refuse(http.StatusUnsupportedMediaType, errors.New("a body to decode is sent in JSON, with Content-Type: application/json"))
		return
	}
	var req debugDecodeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, debugMaxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			refuse(http.StatusRequestEntityTooLarge, fmt.Errorf("a body to decode may be at most %d bytes", debugMaxRequestBytes))
			return
		}
		refuse(http.StatusBadRequest, fmt.Errorf("this is not the JSON the Collectors page sends: %w", err))
		return
	}
	if len(req.Body) > debugMaxBodyBytes || len(req.Collector) > debugMaxCollectorBytes {
		refuse(http.StatusRequestEntityTooLarge, fmt.Errorf("the Collectors page takes a body of at most %d bytes and a collector of at most %d", debugMaxBodyBytes, debugMaxCollectorBytes))
		return
	}
	select {
	case s.debugSlots <- struct{}{}:
		defer func() { <-s.debugSlots }()
	default:
		refuse(http.StatusServiceUnavailable, fmt.Errorf("the Collectors page already has %d runs in progress; try again when one has finished", debugMaxConcurrent))
		return
	}
	decoded, err := decodeToPick(req)
	if err != nil {
		refuse(http.StatusUnprocessableEntity, err)
		return
	}
	writeDebugJSON(w, http.StatusOK, decoded)
}

// decodeToPick decodes the body as the collector's decoder does. The
// collector is one being written, whose rules may be none yet or wrong, so
// it is not checked as a run checks it: only its decoder, its response block
// and the kind of its transform are read, and nothing it names is opened.
func decodeToPick(req debugDecodeRequest) (*debugDecoded, error) {
	var written struct {
		Response  model.ResponseConfig `yaml:"response"`
		Decoder   model.DecoderConfig  `yaml:"decoder"`
		Transform struct {
			Type string `yaml:"type"`
		} `yaml:"transform"`
	}
	if err := yaml.Unmarshal([]byte(req.Collector), &written); err != nil {
		return nil, fmt.Errorf("the collector's YAML: %w", err)
	}
	c := &model.Collector{Response: written.Response, Decoder: written.Decoder}
	switch c.Decoder.Type {
	case "protobuf", "binary":
		// Bytes, which a text box does not hold as they were.
		return nil, fmt.Errorf("a %s answer is bytes, which cannot be pasted as text", c.Decoder.Type)
	case "", "auto":
		// The one decoder the transform reads, as a load has it.
		if reads := transform.ReadableDecoders(written.Transform.Type); len(reads) == 1 {
			c.Decoder.Type = reads[0]
		}
	}
	headers := http.Header{}
	if req.ContentType != "" {
		headers.Set("Content-Type", req.ContentType)
	}
	d, err := decode.Decode(&fetch.HTTPResponse{StatusCode: http.StatusOK, Headers: headers, Body: []byte(req.Body)}, c)
	if err != nil {
		return nil, err
	}
	answer := &debugDecoded{Decoder: d.Kind}
	nodes := markupNodes{prefixes: map[string]string{}}
	for prefix, namespace := range c.Response.Namespaces {
		nodes.prefixes[namespace] = prefix
	}
	switch data := d.Data.(type) {
	case *decode.CSVRows:
		answer.Table = tableToPick(data)
	case *xmlquery.Node:
		answer.Markup = nodes.xml(data)
	case *decode.HTMLDecoded:
		answer.Markup = nodes.html(data.Document.Nodes[0])
	case string:
		answer.Text = &data
	case model.MetricSet:
		return nil, errors.New("this is Prometheus text, whose metrics have names and labels already: set transform.type to prometheus, and Run gives them all")
	default:
		if d.Kind == "csv" {
			return nil, errors.New("the CSV has no rows")
		}
		if answer.Document, err = json.Marshal(nameNonFinite(data)); err != nil {
			return nil, fmt.Errorf("the body has a value JSON cannot show: %w", err)
		}
	}
	if nodes.count > debugMaxMarkupNodes {
		return nil, fmt.Errorf("the document has more than %d nodes, too many to pick from here", debugMaxMarkupNodes)
	}
	return answer, nil
}

// nameNonFinite is a document with the numbers of YAML and TOML that JSON has
// none of, its infinities and NaN, as texts: one of them would keep the page
// from showing any other value. The document given stays as it is.
func nameNonFinite(data any) any {
	switch v := data.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return strconv.FormatFloat(v, 'g', -1, 64)
		}
	case []any:
		out := make([]any, len(v))
		for i, entry := range v {
			out[i] = nameNonFinite(entry)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, entry := range v {
			out[key] = nameNonFinite(entry)
		}
		return out
	}
	return data
}

func tableToPick(rows *decode.CSVRows) *debugTable {
	table := &debugTable{Rows: make([][]string, rows.Len())}
	if rows.Named() {
		// In the order the header has them.
		columns := rows.Columns()
		table.Columns = make([]string, 0, len(columns))
		places := make([]int, 0, len(columns))
		for place := range rows.Width() {
			for _, column := range columns {
				if column.Place == place {
					table.Columns, places = append(table.Columns, column.Name), append(places, place)
				}
			}
		}
		for i := range table.Rows {
			row := rows.Row(i)
			for _, place := range places {
				if place < len(row) {
					table.Rows[i] = append(table.Rows[i], row[place])
				} else {
					table.Rows[i] = append(table.Rows[i], "")
				}
			}
		}
		return table
	}
	for i := range rows.Longest() {
		table.Columns = append(table.Columns, strconv.Itoa(i+1))
	}
	for i := range table.Rows {
		table.Rows[i] = rows.Row(i)
	}
	return table
}

// markupNodes writes a document's nodes as the page reads them: an element
// as a list of its name, its attributes, each a name and a value, and its
// nodes; and text as a string. What a rule of the page never selects is left
// out: comments, declarations and blanks between elements.
type markupNodes struct {
	count int
	// prefixes are those that response.namespaces gives, by namespace.
	prefixes map[string]string
}

// name is the name of an XML element or attribute as an expression of the
// collector writes it: as the document does or, with response.namespaces,
// by the prefix given to its namespace.
func (m *markupNodes) name(prefix, local, namespace string) string {
	if given := m.prefixes[namespace]; namespace != "" && given != "" {
		return given + ":" + local
	}
	switch {
	case prefix == "" && (len(m.prefixes) == 0 || namespace == ""):
		return local
	case len(m.prefixes) == 0 || prefix == "xml":
		return prefix + ":" + local
	}
	return "*[local-name()='" + local + "']"
}

func (m *markupNodes) add(out []any, node any) []any {
	m.count++
	return append(out, node)
}

func (m *markupNodes) xml(parent *xmlquery.Node) []any {
	out := []any{}
	for n := parent.FirstChild; n != nil && m.count <= debugMaxMarkupNodes; n = n.NextSibling {
		switch n.Type {
		case xmlquery.ElementNode:
			attributes := [][2]string{}
			for _, a := range n.Attr {
				if a.Name.Space != "xmlns" && a.Name.Local != "xmlns" {
					attributes = append(attributes, [2]string{m.name(a.Name.Space, a.Name.Local, a.NamespaceURI), a.Value})
				}
			}
			out = m.add(out, []any{m.name(n.Prefix, n.Data, n.NamespaceURI), attributes, m.xml(n)})
		case xmlquery.TextNode, xmlquery.CharDataNode:
			if strings.TrimSpace(n.Data) != "" {
				out = m.add(out, n.Data)
			}
		}
	}
	return out
}

func (m *markupNodes) html(parent *html.Node) []any {
	out := []any{}
	for n := parent.FirstChild; n != nil && m.count <= debugMaxMarkupNodes; n = n.NextSibling {
		switch n.Type {
		case html.ElementNode:
			attributes := [][2]string{}
			for _, a := range n.Attr {
				// svg's xlink:href, which no simple path names.
				if a.Namespace == "" {
					attributes = append(attributes, [2]string{a.Key, a.Val})
				}
			}
			nodes := []any{}
			// The code of a page is no value of it.
			if n.Data != "script" && n.Data != "style" {
				nodes = m.html(n)
			}
			out = m.add(out, []any{n.Data, attributes, nodes})
		case html.TextNode:
			if strings.TrimSpace(n.Data) != "" {
				out = m.add(out, n.Data)
			}
		}
	}
	return out
}
