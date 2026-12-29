package model

import "strings"

// IsControl says whether r is an ASCII control character, which a name, a
// header's value or a line of a protocol may not hold: one could end the line,
// and what follows it would be read as another.
func IsControl(r rune) bool { return r < 0x20 || r == 0x7f }

// HasControl says whether text holds a control character (IsControl).
func HasControl(text string) bool { return strings.ContainsFunc(text, IsControl) }
