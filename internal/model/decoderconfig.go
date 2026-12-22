package model

// ResponseConfig is a collector's response block: how to read the body the
// target returns. Which decoder reads it is decoder.type.
type ResponseConfig struct {
	// Charset names the encoding of the response when the target does not
	// declare it, or declares it wrongly (decode/textencoding.go).
	Charset    string            `yaml:"charset"`
	CSV        CSVConfig         `yaml:"csv"`
	Namespaces map[string]string `yaml:"namespaces"`
	Graphite   GraphiteConfig    `yaml:"graphite"`
	Binary     BinaryConfig      `yaml:"binary"`
	YAML       YAMLConfig        `yaml:"yaml"`
	Protobuf   ProtobufConfig    `yaml:"protobuf"`
}

// ProtobufConfig is response.protobuf: the message the protobuf decoder
// reads a body as, and the files that describe it, a descriptor set or
// .proto files, as a grpc request names them (fetch/grpc/protobufdecoder.go).
type ProtobufConfig struct {
	// Message is the full name of the message, such as metrics.v1.Report.
	Message string `yaml:"message"`
	// ProtosetFile is a FileDescriptorSet, written with its imports.
	ProtosetFile string `yaml:"protoset_file"`
	// ProtoFiles are .proto files to compile, and ProtoImportPaths the
	// directories their imports are resolved in.
	ProtoFiles       []string `yaml:"proto_files"`
	ProtoImportPaths []string `yaml:"proto_import_paths"`
}

// Set reports whether the block sets anything.
func (p ProtobufConfig) Set() bool {
	return p.Message != "" || p.ProtosetFile != "" || len(p.ProtoFiles) > 0 || len(p.ProtoImportPaths) > 0
}

// YAMLConfig is response.yaml: how the yaml decoder reads a body of more
// than one document.
type YAMLConfig struct {
	// Documents is one, the default, which refuses a second document, or
	// list, which makes the body a list of its documents, in their order,
	// whether it holds one, several or none.
	Documents string `yaml:"documents"`
}

// YAMLDocuments are the values of response.yaml.documents.
var YAMLDocuments = []string{"one", "list"}

// BinaryConfig is response.binary: the layout the binary decoder reads a
// body of a binary protocol by (decode/binary.go), its fields in order, and
// the byte order of those that set none, big by default.
type BinaryConfig struct {
	ByteOrder string        `yaml:"byte_order"`
	Fields    []BinaryField `yaml:"fields"`
}

// Set reports whether response.binary says anything.
func (b BinaryConfig) Set() bool { return b.ByteOrder != "" || len(b.Fields) > 0 }

// BinaryField is one field of response.binary: its name in the document, its
// type, its start (after the previous field when Offset is nil), its count
// (an array when Count is set), the byte length of a string or skip, and its
// byte order (the layout's when empty).
type BinaryField struct {
	Name      string `yaml:"name"`
	Type      string `yaml:"type"`
	Offset    *int   `yaml:"offset"`
	Count     int    `yaml:"count"`
	Length    int    `yaml:"length"`
	ByteOrder string `yaml:"byte_order"`
}

// BinaryTypes are the types of a response.binary field: integers of 1, 2, 4 and 8 bytes,
// unsigned (u) and two's complement (i); IEEE 754 floats of 4 and 8 bytes;
// text of a length, and text up to a NUL byte; and bytes passed over.
var BinaryTypes = []string{"u8", "i8", "u16", "i16", "u32", "i32", "u64", "i64", "f32", "f64", "string", "cstring", "skip"}

// BinaryByteOrders are the values of response.binary's byte_order.
var BinaryByteOrders = []string{"big", "little"}

// MaxBinaryFields is the most fields response.binary may have, and
// MaxBinaryCount the most values one field may hold: a layout is a
// protocol's header and a few registers, and a bound keeps the document one
// rule of its size makes.
const (
	MaxBinaryFields = 1000
	MaxBinaryCount  = 65536
)

// GraphiteConfig is response.graphite: how the graphite decoder turns each
// series' points into the one value a metric rule reads (decode/graphite.go).
type GraphiteConfig struct {
	// Value is how the points of a series become its value: last, the
	// newest point, by default, or max, min, avg or sum.
	Value string `yaml:"value"`
	// MaxAge leaves out a series whose newest point is older than this, so
	// a series whose writer stopped is not exported with its last value.
	MaxAge Duration `yaml:"max_age"`
	// InvalidLines is what a carbon line that cannot be read does: fail,
	// the default, fails the decode; skip leaves the line out, counted and
	// logged.
	InvalidLines string `yaml:"invalid_lines"`
}

// GraphiteValues are the values of response.graphite.value.
var GraphiteValues = []string{"last", "max", "min", "avg", "sum"}

// GraphiteInvalidLines are the values of response.graphite.invalid_lines.
var GraphiteInvalidLines = []string{"fail", "skip"}

// CSVConfig is response.csv: how a CSV body is split into rows and fields.
type CSVConfig struct {
	Header    *bool  `yaml:"header"`
	Delimiter string `yaml:"delimiter"`
	TrimSpace bool   `yaml:"trim_space"`
	// Comment is the character that starts a comment line, which is left
	// out, such as the # of the annotation lines of InfluxDB's annotated
	// CSV. Unset, no line is a comment.
	Comment string `yaml:"comment"`
}

// DecoderConfig is a collector's decoder block. Type names the decoder that
// reads the response: json, ndjson, sse, yaml, toml, ini, xml, csv, html,
// logfmt, influx, prometheus, text, graphite, binary or protobuf, or none, which reads no body. Unset or auto, the transform's type
// picks it when it implies one, and otherwise the response's content type or
// its content.
type DecoderConfig struct {
	Type string `yaml:"type"`
}

// DecoderTypes are the values of decoder.type: auto, which chooses a decoder
// for each response, and the decoders. Validation and the JSON Schema both
// read this list, and a test keeps decode.Decode handling every decoder in it.
var DecoderTypes = []string{"auto", "json", "yaml", "xml", "csv", "html", "prometheus", "text", "graphite", "ndjson", "sse", "logfmt", "toml", "ini", "influx", "binary", "protobuf", DecoderNone}

// DecoderNone is the decoder.type that reads no body: jq and yq rules read
// null, with $status and $headers, and a Python script's data is None, for
// a collector whose rules say what the status and the headers are, such as
// an uptime check, whose target's body may be anything or nothing.
const DecoderNone = "none"
