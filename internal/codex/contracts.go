package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type object = map[string]any

// The exact field sets sent to Codex also drive local validation. Decoding
// into a struct alone would conflate missing, null and zero-valued fields.
type schema struct {
	Type       string   `json:"type"`
	Properties object   `json:"properties"`
	Required   []string `json:"required"`
	Additional bool     `json:"additionalProperties"`
}

func (s schema) matches(v object) bool {
	if len(v) != len(s.Required) {
		return false
	}
	for _, key := range s.Required {
		if _, ok := v[key]; !ok {
			return false
		}
	}
	return true
}

func stageSchema(success string, fields ...string) schema {
	props := object{
		"status":  object{"type": "string", "enum": []string{success, "needs_input", "blocked"}},
		"summary": object{"type": "string"},
	}
	required := []string{"status", "summary"}
	for _, field := range append(fields, "blockers") {
		required = append(required, field)
		switch field {
		case "plan":
			props[field] = object{"type": "string"}
		case "findings":
			props[field] = object{"type": "array", "items": findingSchema}
		default:
			props[field] = object{"type": "array", "items": object{"type": "string"}}
		}
	}
	return schema{Type: "object", Properties: props, Required: required}
}

var (
	findingSchema = schema{Type: "object", Required: []string{"priority", "file", "line", "explanation"}, Properties: object{
		"priority":    object{"type": "string", "enum": []string{"P0", "P1", "P2", "P3"}},
		"file":        object{"type": "string", "description": "Путь к файлу относительно корня текущего worktree, например android/libs/example/File.kt. Абсолютные пути и компоненты '..' запрещены."},
		"line":        object{"type": "integer"},
		"explanation": object{"type": "string"},
	}}
	implementationSchema = stageSchema("implemented", "manual_checks", "verification_limits")
	planningSchema       = stageSchema("planned", "plan")
	reviewSchema         = stageSchema("reviewed", "findings")
	commitSchema         = schema{Type: "object", Required: []string{"status", "subject"}, Properties: object{
		"status":  object{"type": "string", "enum": []string{"generated"}},
		"subject": object{"type": "string"},
	}}
)

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

func stringsOnly(v any) bool {
	items, ok := v.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		if !isString(item) {
			return false
		}
	}
	return true
}

func validStatus(v object, success string) bool {
	status := v["status"]
	return (status == success || status == "needs_input" || status == "blocked") && isString(v["summary"])
}

func validBlockers(v object, success string) bool {
	return (v["status"] == success) == (len(v["blockers"].([]any)) == 0)
}

func validateImplementation(v object) error {
	if !implementationSchema.matches(v) {
		return errors.New("Codex вернул некорректный результат.")
	}
	if !validStatus(v, "implemented") {
		return errors.New("Некорректный статус Codex.")
	}
	for _, key := range []string{"manual_checks", "verification_limits", "blockers"} {
		if !stringsOnly(v[key]) {
			return fmt.Errorf("Некорректное поле %s.", key)
		}
	}
	if !validBlockers(v, "implemented") {
		return errors.New("Для implemented blockers должен быть пустым; для blocked/needs_input нужны blockers.")
	}
	return nil
}

func validatePlanning(v object) error {
	if !planningSchema.matches(v) {
		return errors.New("Codex вернул некорректный результат planning.")
	}
	plan, ok := v["plan"].(string)
	if !validStatus(v, "planned") || !ok || !stringsOnly(v["blockers"]) {
		return errors.New("Некорректные поля planning.")
	}
	if !validBlockers(v, "planned") || v["status"] == "planned" && blank(plan) {
		return errors.New("Для planned нужен непустой план без блокеров; для blocked/needs_input — blockers.")
	}
	return nil
}

func blank(s string) bool {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }) == ""
}

func positiveInteger(v any) bool {
	n, ok := v.(json.Number)
	return ok && len(n) > 0 && n[0] >= '1' && n[0] <= '9' && !strings.ContainsAny(string(n), ".eE")
}

// ValidateReview checks the review schema for fresh and persisted results.
func ValidateReview(v object) error {
	if !reviewSchema.matches(v) {
		return errors.New("Codex вернул некорректный результат review.")
	}
	findings, ok := v["findings"].([]any)
	if !validStatus(v, "reviewed") || !stringsOnly(v["blockers"]) || !ok {
		return errors.New("Некорректный статус или поля review.")
	}
	for _, item := range findings {
		f, _ := item.(object)
		path, _ := f["file"].(string)
		if filepath.IsAbs(path) {
			return fmt.Errorf("Некорректный путь review: file=%s — абсолютный путь. Укажите путь относительно корня текущего worktree.", repr(path))
		}
		priority, _ := f["priority"].(string)
		explanation, _ := f["explanation"].(string)
		if !findingSchema.matches(f) || !slices.Contains([]string{"P0", "P1", "P2", "P3"}, priority) ||
			path == "" || slices.Contains(strings.Split(path, "/"), "..") || !positiveInteger(f["line"]) || blank(explanation) {
			return errors.New("Некорректное замечание review: нужны P0–P3, файл, строка и объяснение.")
		}
	}
	if !validBlockers(v, "reviewed") {
		return errors.New("Некорректные блокеры review.")
	}
	return nil
}

var (
	russian    = regexp.MustCompile("[А-Яа-яЁё]")
	jiraPrefix = regexp.MustCompile("^[A-Z][A-Z0-9]*-[0-9]+")
	control    = regexp.MustCompile("[\\x00-\\x1f\\x7f\\x85\u2028\u2029]")
)

func validateCommit(v object) error {
	if !commitSchema.matches(v) || v["status"] != "generated" {
		return errors.New("Некорректный результат генерации сообщения коммита.")
	}
	s, _ := v["subject"].(string)
	return ValidateCommitSubject(s)
}

// ValidateCommitSubject also checks saved subjects before a commit retry.
func ValidateCommitSubject(s string) error {
	if strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > 160 || control.MatchString(s) || !russian.MatchString(s) || jiraPrefix.MatchString(s) {
		return errors.New("Сообщение коммита: нужна одна строка на русском до 160 символов без номера Jira.")
	}
	return nil
}

// repr formats filenames and command arguments in Python's saved diagnostics.
func repr(s string) string {
	quoted := strconv.Quote(s)
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		return quoted
	}
	s = strings.ReplaceAll(quoted[1:len(quoted)-1], `\"`, `"`)
	return "'" + strings.ReplaceAll(s, "'", `\'`) + "'"
}

// BlockingFindings selects actionable findings from a validated review.
func BlockingFindings(review object) []object {
	result := []object{}
	for _, item := range review["findings"].([]any) {
		f := item.(object)
		switch f["priority"] {
		case "P0", "P1", "P2":
			result = append(result, f)
		}
	}
	return result
}

// MergeImplementation retains earlier manual checks and limitations in first-seen order.
func MergeImplementation(previous, result object, label string) object {
	if len(previous) == 0 {
		return result
	}
	merged := maps.Clone(result)
	merged["summary"] = previous["summary"].(string) + "\n\n" + label + result["summary"].(string)
	for _, key := range []string{"manual_checks", "verification_limits"} {
		seen := map[string]bool{}
		items := []any{}
		for _, source := range []object{previous, result} {
			values, _ := source[key].([]any)
			for _, item := range values {
				value := item.(string)
				if !seen[value] {
					seen[value] = true
					items = append(items, value)
				}
			}
		}
		merged[key] = items
	}
	return merged
}
