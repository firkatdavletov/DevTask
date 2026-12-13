package codex

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

func TestContracts(t *testing.T) {
	for _, tc := range []struct{ stage, value, diagnostic string }{
		{"planning", `{"status":"planned","summary":"","plan":" \n","blockers":[]}`, "непустой план"},
		{"planning", `{"status":"blocked","summary":"","plan":"","blockers":["reason"]}`, ""},
		{"planning", `{"status":"planned","summary":"","plan":false,"blockers":[]}`, "поля planning"},
		{"coding", `{"status":"needs_input","summary":"","blockers":[],"manual_checks":[],"verification_limits":[]}`, "нужны blockers"},
		{"coding", `{"status":"implemented","summary":"","blockers":[],"manual_checks":[],"verification_limits":["нет SDK"]}`, ""},
		{"coding", `{"status":"implemented","summary":"","blockers":["x"],"manual_checks":[],"verification_limits":[]}`, "пустым"},
		{"check_fix", `{"status":"implemented","summary":"","blockers":[],"manual_checks":[null],"verification_limits":[]}`, "manual_checks"},
		{"review_fix", `{"status":"implemented","summary":"","blockers":[],"manual_checks":[],"verification_limits":null}`, "verification_limits"},
		{"review", `{"status":"reviewed","summary":"","blockers":[],"findings":[],"extra":1}`, "результат review"},
		{"review", `{"status":"blocked","summary":"","blockers":[],"findings":[]}`, "блокеры review"},
		{"review", `{"status":"needs_input","summary":"","blockers":["?"],"findings":[]}`, ""},
		{"commit_message", `{"status":"generated","subject":"Обновил код"}`, ""},
		{"commit_message", `{"status":"generated","subject":"ABC-0 Обновил"}`, "Jira"},
		{"commit_message", `{"status":"generated","subject":"Обновил\u2028код"}`, "строка"},
		{"commit_message", `{"status":"generated","subject":"Updated"}`, "русском"},
	} {
		value, err := storage.DecodeJSON[object](tc.value)
		if err != nil {
			t.Fatal(err)
		}
		err = stages[tc.stage].validate(value)
		if (tc.diagnostic == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.diagnostic) {
			t.Errorf("%s %s: %v", tc.stage, tc.value, err)
		}
	}
	for _, length := range []int{160, 161} {
		err := validateCommit(object{"status": "generated", "subject": strings.Repeat("ё", length)})
		if (err == nil) != (length == 160) {
			t.Errorf("length %d: %v", length, err)
		}
	}
}

func TestReviewFindings(t *testing.T) {
	finding := object{"file": "src/main.go", "line": json.Number("5"), "priority": "P2", "explanation": "bug"}
	v := object{"status": "reviewed", "summary": "", "blockers": []any{}, "findings": []any{finding}}
	if err := validateReview(v); err != nil {
		t.Fatal(err)
	}
	for key, values := range map[string][]any{
		"file":     {"", "../file", "src/../file", 42, "/usr/local/src/file"},
		"line":     {true, json.Number("1.0"), json.Number("0"), json.Number("-1"), "1"},
		"priority": {"P4", nil}, "explanation": {"  ", nil},
	} {
		old := finding[key]
		for _, value := range values {
			finding[key] = value
			err := validateReview(v)
			if err == nil {
				t.Errorf("accepted %s=%v", key, value)
			}
			if value == "/usr/local/src/file" && !strings.Contains(err.Error(), "file='/usr/local/src/file' — абсолютный путь") {
				t.Error(err)
			}
		}
		finding[key] = old
	}
	v["findings"] = append(v["findings"].([]any), object{"priority": "P3"})
	if !reflect.DeepEqual(BlockingFindings(v), []object{finding}) {
		t.Fatal("incorrect blocking priorities")
	}
}

func TestMergeImplementation(t *testing.T) {
	first := object{"summary": "A", "manual_checks": []any{"a", "b"}}
	last := object{"summary": "B", "manual_checks": []any{"b", "c"}, "verification_limits": []any{"x", "x"}}
	got := MergeImplementation(first, last, "Fix: ")
	want := object{"summary": "A\n\nFix: B", "manual_checks": []any{"a", "b", "c"}, "verification_limits": []any{"x"}}
	if !reflect.DeepEqual(got, want) || last["summary"] != "B" {
		t.Fatal(got)
	}
}
