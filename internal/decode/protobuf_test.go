//go:build !select_request_types || request_type_grpc

package decode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"google.golang.org/protobuf/encoding/protowire"
)

const reportProto = `syntax = "proto3";
package metrics.v1;
message Item {
  string id = 1;
  uint32 count = 2;
}
message Report {
  string name = 1;
  int64 total = 2;
  repeated Item items = 3;
  double ratio = 4;
  bool healthy = 5;
}
`

// reportBody is a metrics.v1.Report on the wire: name, total, one item and
// a ratio, with healthy left unset.
func reportBody() []byte {
	item := protowire.AppendTag(nil, 1, protowire.BytesType)
	item = protowire.AppendString(item, "disk")
	item = protowire.AppendTag(item, 2, protowire.VarintType)
	item = protowire.AppendVarint(item, 7)
	b := protowire.AppendTag(nil, 1, protowire.BytesType)
	b = protowire.AppendString(b, "nightly")
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, 42)
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, item)
	b = protowire.AppendTag(b, 4, protowire.Fixed64Type)
	return protowire.AppendFixed64(b, 0x3FE0000000000000) // 0.5
}

func protobufCollector(t *testing.T, message string) *model.Collector {
	t.Helper()
	file := filepath.Join(t.TempDir(), "report.proto")
	if err := os.WriteFile(file, []byte(reportProto), 0o600); err != nil {
		t.Fatal(err)
	}
	return &model.Collector{
		Name:     "report",
		Decoder:  model.DecoderConfig{Type: "protobuf"},
		Response: model.ResponseConfig{Protobuf: model.ProtobufConfig{Message: message, ProtoFiles: []string{file}}},
	}
}

// The protobuf decoder reads a body as the message response.protobuf names
// and hands on what a grpc answer reads as: fields by their .proto names,
// the unset ones with their zero values, a 64-bit integer as a string.
func TestTheProtobufDecoderReadsTheMessage(t *testing.T) {
	c := protobufCollector(t, "metrics.v1.Report")
	d, err := Decode(&fetch.HTTPResponse{Body: reportBody(), Headers: map[string][]string{"Content-Type": {"application/x-protobuf"}}}, c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(d.Data)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"healthy":false,"items":[{"count":7,"id":"disk"}],"name":"nightly","ratio":0.5,"total":"42"}`
	if d.Kind != "protobuf" || string(got) != want {
		t.Fatalf("kind %q, data %s, want %s", d.Kind, got, want)
	}
}

// A body that is not the message fails the decode, and says which message
// it was read as; a message the files do not have is said so.
func TestTheProtobufDecoderRefusesWhatIsNotTheMessage(t *testing.T) {
	c := protobufCollector(t, "metrics.v1.Report")
	_, err := Decode(&fetch.HTTPResponse{Body: []byte(`{"name": "nightly"}`)}, c)
	if err == nil || !strings.Contains(err.Error(), "protobuf decode: the body is not a metrics.v1.Report message") {
		t.Fatalf("err=%v", err)
	}
	c = protobufCollector(t, "metrics.v1.Missing")
	if err := fetch.CheckProtobufDecoder(c); err == nil || !strings.Contains(err.Error(), `message "metrics.v1.Missing" is not in proto_files`) {
		t.Fatalf("err=%v", err)
	}
}

// A google.protobuf.Any is read as the message it carries when the
// collector's files define it or it is built into the exporter, as in a grpc
// answer, and a type in neither is named.
func TestTheProtobufDecoderReadsAnAny(t *testing.T) {
	const anyProto = `syntax = "proto3";
package metrics.v1;
import "google/protobuf/any.proto";
message Item { string id = 1; uint32 count = 2; }
message Envelope { google.protobuf.Any detail = 1; }
`
	file := filepath.Join(t.TempDir(), "envelope.proto")
	if err := os.WriteFile(file, []byte(anyProto), 0o600); err != nil {
		t.Fatal(err)
	}
	c := protobufCollector(t, "metrics.v1.Envelope")
	c.Response.Protobuf.ProtoFiles = []string{file}
	// carrying is an Envelope whose Any names the type and holds one varint
	// field.
	carrying := func(name string, field protowire.Number, value uint64) []byte {
		held := protowire.AppendVarint(protowire.AppendTag(nil, field, protowire.VarintType), value)
		detail := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "type.googleapis.com/"+name)
		detail = protowire.AppendBytes(protowire.AppendTag(detail, 2, protowire.BytesType), held)
		return protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), detail)
	}
	for _, tc := range []struct {
		name  string
		field protowire.Number
		want  string
	}{
		{"metrics.v1.Item", 2, `{"detail":{"@type":"type.googleapis.com/metrics.v1.Item","count":3,"id":""}}`},
		{"google.protobuf.Duration", 1, `{"detail":{"@type":"type.googleapis.com/google.protobuf.Duration","value":"3s"}}`},
	} {
		d, err := Decode(&fetch.HTTPResponse{Body: carrying(tc.name, tc.field, 3)}, c)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got, err := json.Marshal(d.Data); err != nil || string(got) != tc.want {
			t.Errorf("%s: %s, %v; want %s", tc.name, got, err, tc.want)
		}
	}
	if _, err := Decode(&fetch.HTTPResponse{Body: carrying("metrics.v1.Missing", 1, 3)}, c); err == nil || !strings.Contains(err.Error(), "metrics.v1.Missing") {
		t.Errorf("a type in no file: %v", err)
	}
}
