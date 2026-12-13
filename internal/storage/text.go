package storage

import (
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// WriteText replaces a UTF-8 document atomically.
func WriteText(path, text string) error {
	return writeAtomic(path, func(file *os.File) error {
		_, err := file.WriteString(text)
		return err
	})
}

// ReadText reads UTF-8 and normalizes line endings like Python's read_text.
func ReadText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for pos := 0; pos < len(data); {
		r, size := utf8.DecodeRune(data[pos:])
		if r == utf8.RuneError && size == 1 {
			return "", fmt.Errorf("'utf-8' codec can't decode byte 0x%02x in position %d: invalid UTF-8", data[pos], pos)
		}
		pos += size
	}
	return strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), nil
}
