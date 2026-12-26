package pagekit

import "strings"

// NameParts is s in parts that each end after an underscore or after a slash
// between two words, where a long name, such as a metric type or a target,
// may go on to the next line. An error code in capitals, such as NOT_FOUND,
// stays whole. The parts joined are s.
func NameParts(s string) []string {
	var parts []string
	start := 0
	for i := 1; i < len(s)-1; i++ {
		slash := s[i] == '/' && !strings.ContainsRune("/:<\" ", rune(s[i-1])) && s[i+1] != '/'
		underscore := s[i] == '_' && (s[i+1] < 'A' || s[i+1] > 'Z')
		if (slash || underscore) && !strings.ContainsRune(" \"", rune(s[i+1])) {
			parts = append(parts, s[start:i+1])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}
