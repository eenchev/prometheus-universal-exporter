//go:build !select_request_types || (request_type_http && request_type_grpc)

package exporter

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The files of response.protobuf, without which it does not load, are not
// left out of a copy: the note says that a run of it is refused. With
// --web.debug.dangerous they are, each to be written in.
func TestEditACopyNotesTheProtobufDecodersFiles(t *testing.T) {
	proto := testutil.WriteFile(t, "m.proto", "syntax = \"proto3\";\npackage p;\nmessage M { int64 v = 1; }\n")
	cfg, err := config.Load(testutil.WriteFile(t, "config.yaml", `collectors:
  - name: message
    request: {type: http}
    decoder: {type: protobuf}
    response: {protobuf: {message: p.M, proto_files: [`+proto+`]}}
    transform: {type: jq}
    metrics: [{name: v, expression: .v}]
`))
	if err != nil {
		t.Fatal(err)
	}
	c := &cfg.Collectors[0]
	if _, note, err := copiedCollectorYAML(c, false); err != nil || !strings.Contains(note, "a run of the copy is refused, so run the collector by its name") {
		t.Errorf("the note: %v %q", err, note)
	}
	requireWithheldPathsDropped(t, c)
}
