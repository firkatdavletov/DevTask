package inputs

import (
	"strings"
	"unicode"
)

// Python's str.strip also recognizes the four ASCII information separators.
func strip(value string) string {
	return strings.TrimFunc(value, func(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f })
}
