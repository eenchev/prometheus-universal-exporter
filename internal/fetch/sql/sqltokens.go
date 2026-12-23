package sql

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// sqlDialect says how a database's SQL is read into tokens (sqlTokens),
// where databases differ.
type sqlDialect struct {
	// nested: block comments nest.
	nested bool
	// slashes: // starts a comment, as -- does.
	slashes bool
	// brackets: [...] is a quoted identifier, in which ]] is a ].
	brackets bool
	// backslash: a \ in a '...' escapes the next character.
	backslash bool
	// dollars: $$...$$ is a string.
	dollars bool
}

// sqlQuoted stands in sqlTokens' result for a string or a quoted identifier.
const sqlQuoted = `"`

// sqlTokens reads text into its words, upper-cased, and its other characters,
// each a token of its own, without blanks and comments. A string or a quoted
// identifier is one token, sqlQuoted, whatever it holds. A word is letters,
// digits, _, $, # and @, so a number is a word too, with what follows it
// unseparated. A comment that a line's end closes is closed by a carriage
// return as by a line feed, as SQL Server closes it.
func sqlTokens(text string, d sqlDialect) []string {
	var tokens []string
	for text != "" {
		c, size := utf8.DecodeRuneInString(text)
		switch {
		case strings.HasPrefix(text, "--"), d.slashes && strings.HasPrefix(text, "//"):
			end := strings.IndexAny(text, "\r\n")
			if end < 0 {
				return tokens
			}
			text = text[end:]
		case strings.HasPrefix(text, "/*"):
			text = afterBlockComment(text, d.nested)
		case c == '\'' || c == '"':
			text = afterQuoted(text[1:], text[0], d.backslash && c == '\'')
			tokens = append(tokens, sqlQuoted)
		case d.brackets && c == '[':
			text = afterQuoted(text[1:], ']', false)
			tokens = append(tokens, sqlQuoted)
		case d.dollars && strings.HasPrefix(text, "$$"):
			_, text, _ = strings.Cut(text[2:], "$$")
			tokens = append(tokens, sqlQuoted)
		case sqlWordRune(c):
			end := strings.IndexFunc(text, func(r rune) bool { return !sqlWordRune(r) })
			if end < 0 {
				end = len(text)
			}
			tokens = append(tokens, strings.ToUpper(text[:end]))
			text = text[end:]
		default:
			if !unicode.IsSpace(c) {
				tokens = append(tokens, text[:size])
			}
			text = text[size:]
		}
	}
	return tokens
}

// sqlWordRune reports whether r stands inside a word (sqlTokens).
func sqlWordRune(r rune) bool {
	return r == '_' || r == '$' || r == '#' || r == '@' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// afterBlockComment is what follows the block comment text begins with:
// nothing when it is not closed.
func afterBlockComment(text string, nested bool) string {
	depth := 0
	for text != "" {
		switch {
		case strings.HasPrefix(text, "/*") && (nested || depth == 0):
			depth++
			text = text[2:]
		case strings.HasPrefix(text, "*/"):
			depth--
			text = text[2:]
			if depth == 0 {
				return text
			}
		default:
			text = text[1:]
		}
	}
	return ""
}

// afterQuoted is what follows the quote that closes the quoted text begun
// before text: nothing when none does. A quote written twice is one in it,
// and with backslash a \ takes the next character's meaning.
func afterQuoted(text string, quote byte, backslash bool) string {
	for i := 0; i < len(text); i++ {
		switch {
		case backslash && text[i] == '\\':
			i++
		case text[i] == quote:
			if i+1 < len(text) && text[i+1] == quote {
				i++
				continue
			}
			return text[i+1:]
		}
	}
	return ""
}

// sqlFirstWord is the first token after opening parentheses, or "".
func sqlFirstWord(tokens []string) string {
	for _, token := range tokens {
		if token != "(" {
			return token
		}
	}
	return ""
}

// sqlSeveral reports whether a ; in tokens is followed by anything but
// another.
func sqlSeveral(tokens []string) bool {
	ended := false
	for _, token := range tokens {
		if token == ";" {
			ended = true
		} else if ended {
			return true
		}
	}
	return false
}
