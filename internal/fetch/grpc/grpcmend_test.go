package grpc

import (
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const mendSource = `syntax = "proto3";
package t;
import "google/protobuf/any.proto";
import "google/protobuf/duration.proto";
import "google/protobuf/field_mask.proto";
import "google/protobuf/struct.proto";
import "google/protobuf/timestamp.proto";
message Lease {
  int32 id = 1;
  google.protobuf.Timestamp expires = 2;
  google.protobuf.Duration left = 3;
  google.protobuf.FieldMask mask = 4;
  google.protobuf.Value extra = 5;
  google.protobuf.Struct labels = 6;
  repeated Lease children = 7;
  map<string, google.protobuf.Timestamp> seen = 8;
  map<string, Lease> by_name = 9;
  google.protobuf.Any any = 10;
  repeated google.protobuf.Timestamp times = 11;
}
`

// A value the JSON mapping has no form for is null, or the text of a number
// that is not finite, wherever it is in the message, and the other fields
// are kept; in a list of them it fails the answer.
func TestAValueTheJSONMappingHasNoFormForIsMended(t *testing.T) {
	dir := t.TempDir()
	path := writeProto(t, dir, "lease.proto", mendSource)
	c := &model.Collector{Decoder: model.DecoderConfig{Type: "protobuf", Protobuf: model.ProtobufConfig{Message: "t.Lease", ProtoFiles: []string{path}, ProtoImportPaths: []string{filepath.Dir(path)}}}}

	raw := func(m proto.Message) []byte {
		t.Helper()
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	field := func(num protowire.Number, content []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), content)
	}
	entry := func(num protowire.Number, key string, content []byte) []byte {
		return field(num, append(field(1, []byte(key)), field(2, content)...))
	}
	join := func(parts ...[]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	id := func(n uint64) []byte {
		return protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), n)
	}
	never := raw(&timestamppb.Timestamp{Seconds: math.MaxInt64 / 1000})
	good := raw(&timestamppb.Timestamp{Seconds: 1})
	forever := raw(&durationpb.Duration{Seconds: math.MaxInt64})
	numbers := raw(&structpb.Struct{Fields: map[string]*structpb.Value{
		"inf": structpb.NewNumberValue(math.Inf(-1)), "list": structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewNumberValue(math.NaN()), {}, structpb.NewNumberValue(2)}}),
	}})
	const lease = `"left":null,"mask":null,"extra":null,"labels":null,"children":[],"seen":{},"by_name":{},"any":null,"times":[]`
	for name, tc := range map[string]struct {
		body []byte
		want string
	}{
		"fields": {
			join(id(7), field(2, never), field(3, forever), field(4, raw(&fieldmaskpb.FieldMask{Paths: []string{"aB"}})), field(5, nil)),
			`{"id":7,"expires":null,` + lease + `}`,
		},
		"a good time beside a bad duration": {
			join(field(2, good), field(3, forever)),
			`{"id":0,"expires":"1970-01-01T00:00:01Z",` + lease + `}`,
		},
		"numbers": {
			join(field(5, raw(structpb.NewNumberValue(math.Inf(1)))), field(6, numbers)),
			`{"id":0,"expires":null,` + strings.NewReplacer(`"extra":null`, `"extra":"Infinity"`, `"labels":null`, `"labels":{"inf":"-Infinity","list":["NaN",null,2]}`).Replace(lease) + `}`,
		},
		"nested": {
			join(field(7, join(id(1), field(2, never))), entry(8, "bad", never), entry(8, "good", good), entry(9, "x", join(id(2), field(2, never)))),
			`{"id":0,"expires":null,` + strings.NewReplacer(`"children":[]`, `"children":[{"id":1,"expires":null,`+lease+`}]`, `"seen":{}`, `"seen":{"good":"1970-01-01T00:00:01Z"}`, `"by_name":{}`, `"by_name":{"x":{"id":2,"expires":null,`+lease+`}}`).Replace(lease) + `}`,
		},
		"in an Any": {
			field(10, raw(&anypb.Any{TypeUrl: "type.googleapis.com/t.Lease", Value: join(id(3), field(2, never))})),
			`{"id":0,"expires":null,` + strings.Replace(lease, `"any":null`, `"any":{"@type":"type.googleapis.com/t.Lease","id":3,"expires":null,`+lease+`}`, 1) + `}`,
		},
	} {
		got, err := decodeProtobuf(tc.body, c)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// The runtime varies the spaces it writes.
		if got := strings.NewReplacer(" ", "", "\n", "").Replace(string(got)); got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, tc.want)
		}
	}
	for name, body := range map[string][]byte{
		"a list of times":        field(11, never),
		"an Any of unknown type": field(10, raw(&anypb.Any{TypeUrl: "type.googleapis.com/t.Nope", Value: []byte{8, 1}})),
	} {
		if got, err := decodeProtobuf(body, c); err == nil {
			t.Errorf("%s: %s", name, got)
		}
	}
}
