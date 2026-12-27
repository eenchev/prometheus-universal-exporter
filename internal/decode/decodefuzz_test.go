package decode

import (
	"net/http"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// fuzzDecoders are the decoders FuzzDecodersRefuseWhatTheyCannotRead
// reads a body with.
var fuzzDecoders = []string{"auto", "json", "yaml", "csv", "xml", "html", "prometheus", "text", "graphite", "ndjson", "logfmt", "influx", "toml", "ini"}

// FuzzDecodersRefuseWhatTheyCannotRead holds every decoder to any body, of
// any Content-Type: it decodes the body or fails, within five seconds, never
// panicking, and its failure is no longer than maxFailureBytes
// (go test -run=^$ -fuzz=FuzzDecodersRefuseWhatTheyCannotRead ./internal/decode).
func FuzzDecodersRefuseWhatTheyCannotRead(f *testing.F) {
	for i, seed := range []string{
		`{"a":[1,2,{"b":null}]}`, "a: 1\nb: [x, y]\n", "a,b\n1,2\n", "<a x='1'><b>t</b></a>", "<html><body><p>x</p></body></html>",
		"# TYPE m counter\nm_total{a=\"b\"} 1\n", "plain", "[{\"target\":\"a\",\"datapoints\":[[1,2]]}]", "{\"a\":1}\n{\"b\":2}\n",
		"a=1 b=\"x y\"\n", "m,t=a f=1i 1\n", "[s]\na = 1\n", "[s]\na=1\n", "&a [*a, *a]",
	} {
		f.Add([]byte(seed), byte(i), "", byte(0))
	}
	f.Add([]byte("a;b\n#c\n1;2"), byte(3), "text/csv; charset=iso-8859-1", byte(7))
	f.Add([]byte("---\na: 1\n---\nb: 2\n"), byte(2), "application/yaml", byte(1))
	f.Fuzz(func(t *testing.T, body []byte, which byte, contentType string, options byte) {
		c := &model.Collector{Name: "fuzz", Decoder: model.DecoderConfig{Type: fuzzDecoders[int(which)%len(fuzzDecoders)]}}
		c.Limits.MaxDocumentNodes = 10000
		if options&1 != 0 {
			c.Decoder.YAML.Documents = "list"
		}
		if options&2 != 0 {
			c.Decoder.CSV.Delimiter = ";"
		}
		if options&4 != 0 {
			c.Decoder.CSV.Comment = "#"
		}
		if options&8 != 0 {
			c.Decoder.CSV.TrimSpace = true
		}
		headers := http.Header{}
		if contentType != "" {
			headers.Set("Content-Type", contentType)
		}
		done := make(chan error, 1)
		go func() {
			_, err := Decode(&fetch.HTTPResponse{StatusCode: http.StatusOK, Body: body, Headers: headers}, c)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil && len(err.Error()) > maxFailureBytes {
				t.Fatalf("decoder %s: a failure of %d bytes", c.Decoder.Type, len(err.Error()))
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("decoder %s took more than five seconds on %q", c.Decoder.Type, body)
		}
	})
}
