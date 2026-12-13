package reports

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

// Keep saved JSON fields intact, including the key order of objects embedded in Markdown.
type object map[string]json.RawMessage

func (data object) field(key, fallback string) json.RawMessage {
	if value, found := data[key]; found {
		return value
	}
	return json.RawMessage(fallback)
}

func (data object) text(key string) string {
	return decode[string](data[key])
}

func decode[T any](value json.RawMessage) T {
	result, _ := storage.DecodeJSON[T](string(value))
	return result
}

func raw(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

func truthy(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case string:
		return value != ""
	case json.Number:
		n, _ := value.Float64()
		return n != 0
	case []any:
		return len(value) != 0
	case map[string]any:
		return len(value) != 0
	default:
		return true
	}
}

func display(value any) string {
	switch value := value.(type) {
	case nil:
		return "None"
	case bool:
		if value {
			return "True"
		}
		return "False"
	case json.Number:
		if strings.ContainsAny(string(value), ".eE") {
			n, _ := value.Float64()
			return floatText(n)
		}
		if value == "-0" {
			return "0"
		}
		return string(value)
	default:
		return fmt.Sprint(value)
	}
}

func floatText(value float64) string {
	magnitude := math.Abs(value)
	if magnitude != 0 && (magnitude < 1e-4 || magnitude >= 1e16) {
		return strconv.FormatFloat(value, 'e', -1, 64)
	}
	text := strconv.FormatFloat(value, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// Python renders the profile and review findings with a space after each JSON
// delimiter, preserving the saved field order and Unicode text.
func inlineJSON(value json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var line strings.Builder
	var appendValue func()
	appendValue = func() {
		token, _ := decoder.Token()
		switch token := token.(type) {
		case json.Delim:
			open := token
			line.WriteRune(rune(open))
			for first := true; decoder.More(); first = false {
				if !first {
					line.WriteString(", ")
				}
				if open == '{' {
					appendValue()
					line.WriteString(": ")
				}
				appendValue()
			}
			end, _ := decoder.Token()
			line.WriteRune(rune(end.(json.Delim)))
		case json.Number:
			line.WriteString(display(token))
		default:
			var encoded bytes.Buffer
			encoder := json.NewEncoder(&encoded)
			encoder.SetEscapeHTML(false)
			_ = encoder.Encode(token)
			line.WriteString(strings.TrimSuffix(encoded.String(), "\n"))
		}
	}
	appendValue()
	return line.String()
}
