package transform

import (
	"fmt"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// transformInput is what a transform reads: the decoders whose documents its
// rules can be evaluated against, and how an error names such a response.
type transformInput struct {
	decoders []string
	response string
}

// transformInputs is the single table of which transform reads which
// decoder's document. A scrape checks the document it was handed against it
// (validateTransformInput). A configuration that names a decoder not listed
// for its transform is refused at load (CheckDecoder). So the two never
// disagree. The python transform is not listed: its script gets whatever was
// decoded.
var transformInputs = map[string]transformInput{
	"jq":         {[]string{"json", "yaml", "graphite", "ndjson", "sse", "logfmt", "toml", "ini", "influx", "binary", "protobuf", model.DecoderNone}, "a structured JSON/YAML"},
	"yq":         {[]string{"json", "yaml", "graphite", "ndjson", "sse", "logfmt", "toml", "ini", "influx", "binary", "protobuf", model.DecoderNone}, "a structured JSON/YAML"},
	"regex":      {[]string{"text"}, "a text"},
	"csv":        {[]string{"csv"}, "a CSV"},
	"css":        {[]string{"html"}, "an HTML"},
	"xpath":      {[]string{"xml", "html"}, "an XML or HTML"},
	"prometheus": {[]string{"prometheus"}, "a Prometheus"},
}

// ReadableDecoders is the decoders whose documents a transform of the given
// type reads, and nil for one that reads them all, as python does.
func ReadableDecoders(transformType string) []string {
	return slices.Clone(transformInputs[transformType].decoders)
}

// validateTransformInput refuses, on a scrape, a decoded document the
// transform cannot read.
func validateTransformInput(d *decode.Decoded, transformType string) error {
	input, listed := transformInputs[transformType]
	if !listed || slices.Contains(input.decoders, d.Kind) {
		return nil
	}
	// A sql collector's rows, which no decoder.type names, are read by a
	// csv transform by column, and by jq and yq as the list of objects they
	// are; the configuration allows it no other transform.
	if d.Kind == decode.KindRows && (transformType == "csv" || jqFamily(transformType)) {
		return nil
	}
	if jqFamily(transformType) {
		return fmt.Errorf("transform %q cannot map response format %q; use a structured JSON/YAML response or a compatible transform", transformType, d.Kind)
	}
	return fmt.Errorf("%s transform requires %s response, got %q", transformType, input.response, d.Kind)
}

// CheckDecoder refuses, at configuration load, a decoder.type that the
// collector's transform can never read, since every scrape would fail
// whatever the target answered. A decoder chosen per response (auto) is
// checked at scrape time instead, unless a file's extension picks it
// (CheckAutoDecoder). A jq or yq transform with a pre_script is
// not checked: its rules read the mapping or list the script leaves,
// whatever was decoded (applyPreScript). For every other transform the
// script's result is read as the decoder's own kind of document.
func CheckDecoder(x *model.Collector) error {
	if x.Decoder.Type == "" || x.Decoder.Type == "auto" {
		return nil
	}
	return checkDecoderRead(x, x.Decoder.Type, ",", true)
}

// CheckAutoDecoder is CheckDecoder for a collector whose decoder.type is
// auto but whose every answer is decoded with decoder, as chosen says: the
// extension of the file it names, such as its request.path "a.csv", or what
// makes its answer, such as request.format jmx_exporter. settable says
// whether another decoder.type can be written, which the advice then names.
func CheckAutoDecoder(x *model.Collector, decoder, chosen string, settable bool) error {
	return checkDecoderRead(x, decoder, ", chosen by "+chosen+" as decoder.type is auto,", settable)
}

// checkDecoderRead refuses decoder when the collector's transform can never
// read it. chosen, written after the decoder, says how it was chosen and ends
// in a comma.
func checkDecoderRead(x *model.Collector, decoder, chosen string, settable bool) error {
	input, listed := transformInputs[x.Transform.Type]
	if !listed || slices.Contains(input.decoders, decoder) {
		return nil
	}
	if jqFamily(x.Transform.Type) && strings.TrimSpace(x.Transform.PreScript) != "" {
		return nil
	}
	var advice []string
	switch {
	case !settable:
	case len(input.decoders) > 1:
		advice = append(advice, "set decoder.type to one of them")
	default:
		advice = append(advice, "set decoder.type to "+input.decoders[0])
	}
	if jqFamily(x.Transform.Type) {
		advice = append(advice, "give the transform a pre_script that leaves its rules a mapping or a list")
	}
	advice = append(advice, "use a transform that reads "+decoder+": "+model.Choices(transformsReading(decoder)))
	if len(advice) > 1 {
		advice[len(advice)-1] = "or " + advice[len(advice)-1]
	}
	return fmt.Errorf("collector %q decodes with %s%s which its %s transform cannot read: it reads %s; %s", x.Name, decoder, chosen, x.Transform.Type, model.Choices(input.decoders), strings.Join(advice, ", "))
}

// transformsReading is the transforms that read a decoder's document, in the
// order of model.TransformTypes.
func transformsReading(decoder string) []string {
	var out []string
	for _, transformType := range model.TransformTypes {
		if input, listed := transformInputs[transformType]; !listed || slices.Contains(input.decoders, decoder) {
			out = append(out, transformType)
		}
	}
	return out
}
