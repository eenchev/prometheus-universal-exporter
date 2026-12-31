package grpc

import (
	"math"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The protobuf JSON mapping has no form for some values of the well-known
// types: a Timestamp past the year 9999 or a Duration past 10,000 years, as
// a service writes for "never", a FieldMask whose path cannot be turned into
// a JSON name, and a Value that is unset or a number that is not finite. The
// runtime then renders nothing of the message, for one field that may be
// none a rule reads. mend makes such an answer one the mapping has a form
// for.
//
//   - A Timestamp, Duration or FieldMask field becomes unset, which is
//     rendered null, and as a value of a map its entry is left out.
//   - A Value's number becomes the text the mapping has for a double:
//     "NaN", "Infinity" or "-Infinity". An unset Value is null.
//
// One of the first three in a repeated field, or as the answer itself, is
// left as it is, and fails the answer: a list has no place for a null of
// them, and leaving it out would move the others.
func mend(m protoreflect.Message, resolver anyResolver) {
	switch m.Descriptor().FullName() {
	case "google.protobuf.Value":
		mendValue(m)
	case "google.protobuf.Any":
		mendAny(m, resolver)
		return
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsMap():
			if fd.MapValue().Message() == nil {
				break
			}
			v.Map().Range(func(key protoreflect.MapKey, value protoreflect.Value) bool {
				if formless(value.Message()) {
					v.Map().Clear(key)
				} else {
					mend(value.Message(), resolver)
				}
				return true
			})
		case fd.Message() == nil:
		case fd.IsList():
			for i := range v.List().Len() {
				mend(v.List().Get(i).Message(), resolver)
			}
		case formless(v.Message()):
			m.Clear(fd)
		default:
			mend(v.Message(), resolver)
		}
		return true
	})
}

// formless says m is a Timestamp, a Duration or a FieldMask that the JSON
// mapping has no form for.
func formless(m protoreflect.Message) bool {
	switch m.Descriptor().FullName() {
	case "google.protobuf.Timestamp", "google.protobuf.Duration", "google.protobuf.FieldMask":
		_, err := protojson.Marshal(m.Interface())
		return err != nil
	}
	return false
}

// mendValue gives the google.protobuf.Value m a kind the JSON mapping has a
// form for.
func mendValue(m protoreflect.Message) {
	fields := m.Descriptor().Fields()
	number := fields.ByName("number_value")
	switch m.WhichOneof(number.ContainingOneof()) {
	case nil:
		m.Set(fields.ByName("null_value"), protoreflect.ValueOfEnum(0))
	case number:
		switch n := m.Get(number).Float(); {
		case math.IsNaN(n):
			m.Set(fields.ByName("string_value"), protoreflect.ValueOfString("NaN"))
		case math.IsInf(n, 0):
			m.Set(fields.ByName("string_value"), protoreflect.ValueOfString(map[bool]string{true: "Infinity", false: "-Infinity"}[n > 0]))
		}
	}
}

// mendAny mends the message a google.protobuf.Any carries, when its type is
// known.
func mendAny(m protoreflect.Message, resolver anyResolver) {
	fields := m.Descriptor().Fields()
	url, value := fields.ByName("type_url"), fields.ByName("value")
	carried, err := resolver.FindMessageByURL(m.Get(url).String())
	if err != nil {
		return
	}
	inner := carried.New()
	if proto.Unmarshal(m.Get(value).Bytes(), inner.Interface()) != nil {
		return
	}
	mend(inner, resolver)
	if raw, err := proto.Marshal(inner.Interface()); err == nil {
		m.Set(value, protoreflect.ValueOfBytes(raw))
	}
}
