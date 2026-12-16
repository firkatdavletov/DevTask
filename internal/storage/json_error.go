package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// JSONDecodeError identifies a malformed JSON document in workflow diagnostics.
type JSONDecodeError struct{ error }

func (err *JSONDecodeError) Unwrap() error { return err.error }

// JSONError translates common decoder failures into the reference CLI's diagnostic
// format. Keep the original message for decoder errors without an equivalent.
func JSONError(text string, err error) error {
	return &JSONDecodeError{formatJSONError(text, err)}
}

func formatJSONError(text string, err error) error {
	if strings.HasPrefix(text, "\ufeff") {
		return fmt.Errorf("Unexpected UTF-8 BOM (decode using utf-8-sig): line 1 column 1 (char 0)")
	}
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return err
	}
	pos := int(syntax.Offset) - 1
	message := syntax.Error()
	var reason string
	switch {
	case strings.HasSuffix(message, "looking for beginning of object key string"):
		reason = "Expecting property name enclosed in double quotes"
	case strings.HasSuffix(message, "after object key"):
		reason = "Expecting ':' delimiter"
	case strings.HasSuffix(message, "after object key:value pair"), strings.HasSuffix(message, "after array element"):
		reason = "Expecting ',' delimiter"
	case strings.HasSuffix(message, "after top-level value"):
		reason = "Extra data"
	case message == "unexpected end of JSON input":
		pos = len(text)
		trimmed := strings.TrimSpace(text)
		switch {
		case strings.HasSuffix(trimmed, "{"):
			reason = "Expecting property name enclosed in double quotes"
		case trimmed == "", strings.HasSuffix(trimmed, "["), strings.HasSuffix(trimmed, ":"):
			reason = "Expecting value"
		default:
			return err
		}
	case strings.HasSuffix(message, "looking for beginning of value"):
		reason = "Expecting value"
	default:
		return err
	}
	prefix := text[:pos]
	return fmt.Errorf("%s: line %d column %d (char %d)", reason, strings.Count(prefix, "\n")+1,
		utf8.RuneCountInString(prefix[strings.LastIndexByte(prefix, '\n')+1:])+1, utf8.RuneCountInString(prefix))
}
