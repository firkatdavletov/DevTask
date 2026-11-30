package inputs

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func decodeText(data []byte) (string, error) {
	for pos := 0; pos < len(data); {
		r, size := utf8.DecodeRune(data[pos:])
		if r == utf8.RuneError && size == 1 {
			return "", fmt.Errorf("'utf-8' codec can't decode byte 0x%02x in position %d: invalid UTF-8", data[pos], pos)
		}
		pos += size
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), nil
}

// Python's str.strip also recognizes the four ASCII information separators.
func strip(value string) string {
	return strings.TrimFunc(value, func(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f })
}
