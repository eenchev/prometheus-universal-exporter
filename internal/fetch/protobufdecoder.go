package fetch

import (
	"errors"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The protobuf decoder comes with the grpc request type, which reads the
// descriptors of a message with the modules it links and registers the
// decoder when it is imported (RegisterProtobufDecoder). A build without
// grpc has none, and refuses a collector that decodes with it.

// ProtobufDecoderHooks is the protobuf decoder a build has.
type ProtobufDecoderHooks struct {
	// Check reads the files of a collector's decoder.protobuf and finds
	// its message.
	Check func(c *model.Collector) error
	// Decode reads body as the message and returns it as JSON.
	Decode func(body []byte, c *model.Collector) ([]byte, error)
	// NamedFiles are the files a collector's decoder.protobuf names.
	NamedFiles func(c *model.Collector) []string
	// ReadFiles is what compiling the collector's .proto files looked at.
	ReadFiles func(c *model.Collector) (paths []string, read string)
}

// protobufDecoder is the decoder registered, nil in a build without grpc.
var protobufDecoder *ProtobufDecoderHooks

// RegisterProtobufDecoder makes h the build's protobuf decoder.
func RegisterProtobufDecoder(h *ProtobufDecoderHooks) { protobufDecoder = h }

var errNoProtobufDecoder = errors.New("this build has no protobuf decoder, which comes with the grpc request type; build with grpc among REQUEST_TYPES")

// HasProtobufDecoder says whether this build has the protobuf decoder.
func HasProtobufDecoder() bool { return protobufDecoder != nil }

// CheckProtobufDecoder reads the files of a collector's decoder.protobuf
// and finds its message, so a file that does not compile or a message that
// is not there fails the configuration rather than every scrape. A build
// without the decoder refuses it.
func CheckProtobufDecoder(c *model.Collector) error {
	if protobufDecoder == nil {
		return errNoProtobufDecoder
	}
	return protobufDecoder.Check(c)
}

// DecodeProtobuf reads body as the message of the collector's
// decoder.protobuf and returns it as JSON.
func DecodeProtobuf(body []byte, c *model.Collector) ([]byte, error) {
	if protobufDecoder == nil {
		return nil, errNoProtobufDecoder
	}
	return protobufDecoder.Decode(body, c)
}

// protobufDecoderNamedFiles are the files a collector's decoder.protobuf
// names, which checking it reads when the configuration loads.
func protobufDecoderNamedFiles(c *model.Collector) []string {
	if protobufDecoder == nil {
		return nil
	}
	return protobufDecoder.NamedFiles(c)
}

// protobufDecoderReadFiles is what compiling the .proto files of a
// collector's decoder.protobuf looked at.
func protobufDecoderReadFiles(c *model.Collector) (paths []string, read string) {
	if protobufDecoder == nil {
		return nil, ""
	}
	return protobufDecoder.ReadFiles(c)
}
