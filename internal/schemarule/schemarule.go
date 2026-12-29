// Package schemarule holds the building blocks of what the configuration
// schema (internal/config) says beyond the Go types of the keys: the parts
// that the request types' own rules (fetch.RequestType's SchemaRule and
// KeyRules) and the rest of the schema share.
package schemarule

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// WrittenKey is the rule that an object has the key and that it is
// not "". required alone cannot say this, since it only checks that the key
// is present, whatever its value. Every rule about a key that may be
// written "" — one that requires it, or that forbids it beside another — is
// built from it. So key: "" means the key is left out, to the rule as to
// the exporter.
func WrittenKey(key string) map[string]any {
	return map[string]any{"required": []string{key}, "properties": map[string]any{key: map[string]any{"not": map[string]any{"const": ""}}}}
}

// SurroundingBlank is a regular expression class of the characters
// strings.TrimSpace removes from a text, written so Go and JavaScript read
// it the same way. The two non-ASCII characters below U+0100 are written
// as escapes, and the rest as themselves.
const SurroundingBlank = `\t\n\v\f\r \x85\xA0` + "  -     　"

// Caseless is a regular expression matching text without regard to
// case, written so Go and JavaScript read it the same way. Each letter
// becomes a class of its two cases, and anything else is escaped as
// regexp.QuoteMeta escapes it.
func Caseless(text string) string {
	var b strings.Builder
	for _, r := range text {
		if lower, upper := unicode.ToLower(r), unicode.ToUpper(r); lower != upper {
			b.WriteByte('[')
			b.WriteRune(upper)
			b.WriteRune(lower)
			b.WriteByte(']')
			continue
		}
		b.WriteString(regexp.QuoteMeta(string(r)))
	}
	return b.String()
}

// CaselessOneOf is the pattern of a text naming one of names, matched
// the way the exporter matches a name such as request.driver or
// request.record_type: in any case, with or without blanks around it. The
// spec matches a driver and a DNS record type this way, because their
// databases and RFCs name them in any case. So the schema accepts what the
// exporter accepts, rather than refusing what an enum would.
func CaselessOneOf(names ...string) string {
	alternatives := make([]string, len(names))
	for i, name := range names {
		alternatives[i] = Caseless(name)
	}
	blanks := "[" + SurroundingBlank + "]*"
	return "^" + blanks + "(" + strings.Join(alternatives, "|") + ")" + blanks + "$"
}

// OptionalEnum is values with "", which is the key left out, beside
// them: the allowed values of a key that may be left out.
func OptionalEnum(values []string) []string {
	return append(slices.Clone(values), "")
}

// OptionalPattern is pattern taking "" too, which is the key left
// out.
func OptionalPattern(pattern string) string {
	return "^$|" + pattern
}

// OnlyBlanks is text of one blank or more and nothing else: what a
// key that names something may not be. It goes under not, so that the key
// keeps the types it takes, and "" stays the key left out.
func OnlyBlanks() map[string]any {
	return map[string]any{"type": "string", "pattern": "^[" + SurroundingBlank + "]+$"}
}

// HeaderNameChars are the characters of a header name, an HTTP token
// (RFC 9110 § 5.6.2), as a pattern's character class writes them.
const HeaderNameChars = "!#$%&'*+.^_`|~0-9A-Za-z-"

// HeaderNames is the rule of a header's name in request.headers
// (CheckHeaderNames): an HTTP token that is not Accept-Encoding, in any
// case, since the exporter sets that one itself. Only the exporter refuses
// two names that are one header in different case: a schema sees each name
// on its own.
func HeaderNames() map[string]any {
	return map[string]any{
		"pattern": "^[" + HeaderNameChars + "]+$",
		"not":     map[string]any{"pattern": "^" + Caseless("Accept-Encoding") + "$"},
	}
}

// QueryNames is the rule of a name of request.query
// (checkQueryNames): one of at least a character, none of them a control
// character. Any other is sent escaped.
func QueryNames() map[string]any {
	return map[string]any{"minLength": 1, "pattern": `^[^\x00-\x1F\x7F]*$`}
}
