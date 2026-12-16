package storage

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// DecodeJSON retains exact numbers when the destination contains untyped
// values. In particular, a state read/write does not round large integers.
func DecodeJSON[T any](text string) (T, error) {
	var value T
	// Validate the whole document and retain SyntaxError offsets for callers
	// that present JSON diagnostics.
	if !json.Valid([]byte(text)) {
		return value, json.Unmarshal([]byte(text), &json.RawMessage{})
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	err := decoder.Decode(&value)
	return value, err
}

func ReadJSON[T any](path string) (T, error) {
	text, err := ReadText(path)
	if err != nil {
		var zero T
		return zero, err
	}
	return DecodeJSON[T](text)
}

// JSONStringList formats command arguments and paths as in the Python prompts.
func JSONStringList(values []string) string {
	items := make([]string, len(values))
	for i, value := range values {
		var text strings.Builder
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(value)
		items[i] = strings.TrimSuffix(text.String(), "\n")
	}
	return "[" + strings.Join(items, ", ") + "]"
}

// WriteJSON publishes a complete document in one rename. A private filename
// in the same directory prevents concurrent writers from sharing a temp file.
func WriteJSON(path string, value any) error {
	return writeAtomic(path, func(file *os.File) error {
		encoder := json.NewEncoder(file)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		return encoder.Encode(value)
	})
}

func writeAtomic(path string, write func(*os.File) error) error {
	name := filepath.Join(filepath.Dir(path), ".dev-task-"+rand.Text()+".tmp")
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return err
	}
	defer os.Remove(name)
	defer file.Close()

	if err := write(file); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
