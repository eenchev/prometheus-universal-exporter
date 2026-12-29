package fetch

import (
	"reflect"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The errors of Go's HTTP/2 client are of types internal to net/http, which
// no errors.As can name, and their texts are no promise either. So they are
// recognised by their shape: the end of the type's name, and the kind of the
// value or of one field of it. All that depends on those shapes is here, and
// the rest of the package asks the functions below. An error of another
// shape, as a later Go may give, is not one of them: http2ProtocolError says no,
// and the failure is recognised by the whole of its text (SameFetchFailure).
// TestTheHTTP2ErrorsOfThisGoAreRecognised holds them to the errors of the Go
// the exporter is built with.

// http2ProtocolError reports whether err is the HTTP/2 client closing its
// connection because of what the target sent: a connection error with code
// PROTOCOL_ERROR. Go ends a response this way when its headers exceed
// MaxResponseHeaderBytes while more are still to come: it stops reading
// them, closes the connection and reports this, without mentioning headers.
// It also ends any other protocol violation this way, and nothing here can
// tell the two apart.
func http2ProtocolError(err error) bool {
	found := false
	redact.WalkErrors(err, func(e error) {
		if code, ok := http2ConnectionErrorCode(e); ok && code == http2ErrCodeProtocol {
			found = true
		}
	})
	return found
}

// http2ErrCodeProtocol is PROTOCOL_ERROR among HTTP/2's error codes
// (RFC 9113, section 7).
const http2ErrCodeProtocol = 1

// http2ConnectionErrorCode is the code of e when it is the HTTP/2 client's
// connection error: an error code of a type named for one. e is the error
// itself, not one that wraps it.
func http2ConnectionErrorCode(e error) (uint64, bool) {
	v := reflect.ValueOf(e)
	if v.Kind() != reflect.Uint32 || !strings.HasSuffix(v.Type().Name(), "ConnectionError") {
		return 0, false
	}
	return v.Uint(), true
}

// http2StreamID is the number of the stream that e, the HTTP/2 client's
// stream error, is of: a struct named for one with the stream's number.
func http2StreamID(e error) (string, bool) {
	return uint32Field(reflect.ValueOf(e), "StreamError", "StreamID")
}

// http2LastStreamID is the last stream that e, the HTTP/2 client's error for a
// GOAWAY, names: a struct named for one with that stream's number.
func http2LastStreamID(e error) (string, bool) {
	return uint32Field(reflect.ValueOf(e), "GoAwayError", "LastStreamID")
}

// uint32Field is the field of v by that name as text, when v is a struct
// whose type is named, or ends with, typeName and that has such a field of
// its own, of 32 unsigned bits.
//
// The field is looked up in the type, not in the value. A field of that
// name brought by an embedded struct is not one of the HTTP/2 client's, and
// asking the value for one brought through a nil embedded pointer panics.
func uint32Field(v reflect.Value, typeName, field string) (string, bool) {
	if !v.IsValid() || v.Kind() != reflect.Struct || !strings.HasSuffix(v.Type().Name(), typeName) {
		return "", false
	}
	f, ok := v.Type().FieldByName(field)
	if !ok || len(f.Index) != 1 || f.Type.Kind() != reflect.Uint32 {
		return "", false
	}
	return strconv.FormatUint(v.Field(f.Index[0]).Uint(), 10), true
}
