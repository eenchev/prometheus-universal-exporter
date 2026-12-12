package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// jsonAnswerTypes are the request types whose answer is a JSON document the
// exporter makes, rather than what a target sends.
var jsonAnswerTypes = []string{
	"amqp", "bacnet", "dns", "grpc", "icmp", "imap", "ipmi", "kafka", "kubernetes", "ldap", "modbus", "modbusrtu", "mongodb", "mqtt",
	"nats", "ntp", "opcua", "pop3", "radius", "redis", "sip", "smtp", "snmp", "tlscert", "whois",
}

// A collector of a type answered with a JSON document decodes it as JSON:
// its decoder is json, left out or written, without the warning a decoder
// left to the answer gets; another decoder is refused, and so is a
// transform that does not read JSON. Each type of jsonAnswerTypes the build
// has, and no other, says it is answered so.
func TestATypeAnsweredWithJSONDecodesJSON(t *testing.T) {
	for _, name := range jsonAnswerTypes {
		if !slices.Contains(fetch.KnownRequestTypes, name) {
			t.Errorf("jsonAnswerTypes names %s, which is no request type", name)
		}
	}
	for name, rt := range fetch.RequestTypes {
		if rt.JSONAnswer != slices.Contains(jsonAnswerTypes, name) {
			t.Errorf("the %s request type answers with JSON: %v, which jsonAnswerTypes does not say", name, rt.JSONAnswer)
		}
		if !rt.JSONAnswer {
			continue
		}
		collector := func(decoder, transform string) *model.Collector {
			return &model.Collector{Name: "c", Request: model.RequestConfig{Type: name}, Decoder: model.DecoderConfig{Type: decoder}, Transform: model.TransformConfig{Type: transform}}
		}
		python := collector("", "python")
		python.Transform.Script = "pass"
		for _, c := range []*model.Collector{collector("", "jq"), collector("json", "jq"), collector("", "yq"), python} {
			written := c.Decoder.Type
			if err := normalizeFormats(c); err != nil || c.Decoder.Type != "json" {
				t.Errorf("%s with decoder %q and transform %s: decoder %q, %v", name, written, c.Transform.Type, c.Decoder.Type, err)
			}
		}
		for want, c := range map[string]*model.Collector{
			"decodes with xml, but " + fetch.TypeArticle(name) + " " + name + " collector's answer is JSON":                             collector("xml", "jq"),
			"transforms with regex, which cannot read the JSON " + fetch.TypeArticle(name) + " " + name + " collector is answered with": collector("", "regex"),
		} {
			if err := normalizeFormats(c); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v, want %q", name, err, want)
			}
		}
	}
}
