package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func TestMigratePreservesExistingDefaultsAndExtensibleFields(t *testing.T) {
	data, err := storage.DecodeJSON[Data](`{
		"workflow_version": 3, "base_sha": "base", "cycle_base_sha": "previous-head",
		"phase": "published", "commit_sha": "head", "last_published_sha": null,
		"result": {"status":"implemented","blockers":["SDK"],"verification_limits":null},
		"ext": {"count": 9007199254740993}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := data.Migrate(); err != nil {
		t.Fatal(err)
	}
	result := data["result"].(map[string]any)
	if data["workflow_version"] != CurrentVersion || data["cycle_base_sha"] != "previous-head" ||
		data["last_published_sha"] != nil || result["verification_limits"] != nil ||
		!reflect.DeepEqual(result["blockers"], []any{"SDK"}) ||
		data["ext"].(map[string]any)["count"] != json.Number("9007199254740993") {
		t.Fatalf("migration changed persisted fields: %+v", data)
	}
}

func TestFutureStateIsRejectedBeforeMutation(t *testing.T) {
	data := Data{"workflow_version": CurrentVersion + 1, "base_sha": "base", "result": map[string]any{"status": "implemented"}}
	for _, action := range []func() error{
		data.Migrate,
		func() error { return data.ConfigureCycle(t.TempDir(), CycleOptions{Rerun: true}) },
	} {
		if err := action(); !errors.Is(err, ErrFutureVersion) {
			t.Fatalf("expected future version error, got %v", err)
		}
		if len(data) != 3 || len(data["result"].(map[string]any)) != 1 {
			t.Fatalf("rejected state was mutated: %+v", data)
		}
	}
}

func TestBeginContinuationArchivesPublishedStateAndResetsCurrentCycle(t *testing.T) {
	dir := t.TempDir()
	if err := storage.WriteText(filepath.Join(dir, "task.md"), "Published card\r\n"); err != nil {
		t.Fatal(err)
	}
	pr := map[string]any{"number": json.Number("42"), "url": "https://github.test/pull/42"}
	data := Data{
		"workflow_version": 3, "phase": "published", "cycle_id": "cycle-old",
		"base_sha": "task-base", "commit_sha": "published-head", "pr": pr, "worktree": "/existing",
		"setup_completed": true, "coding_started": true, "check_fix_attempts": 2, "review_fix_attempts": 3,
		"checked_tree": "tree", "reviewed_tree": "tree", "cycle_outcome": "published", "commit_message": "old message",
	}
	if err := data.BeginContinuation(dir, CycleOptions{
		Profile: inputs.Profile{Complexity: "medium"}, SkipPlanning: true, SkipReview: true,
	}); err != nil {
		t.Fatal(err)
	}
	want := Data{
		"workflow_version": CurrentVersion, "phase": "prepared", "continuation": true,
		"base_sha": "task-base", "cycle_base_sha": "published-head", "last_published_sha": "published-head",
		"previous_card_text": "Published card\n", "worktree": "/existing", "pr": pr,
		"setup_completed": false, "coding_started": false, "check_fix_attempts": 0, "review_fix_attempts": 0,
		"planning_status": "skipped", "planning_skip_reason": "--skip-planning", "review_skip_reason": "--skip-review",
	}
	for field, expected := range want {
		if !reflect.DeepEqual(data[field], expected) {
			t.Errorf("%s = %#v, want %#v", field, data[field], expected)
		}
	}
	for _, field := range []string{"commit_sha", "checked_tree", "reviewed_tree", "cycle_outcome", "commit_message"} {
		if _, exists := data[field]; exists {
			t.Errorf("current cycle retained %s", field)
		}
	}
	wantHistory := []any{map[string]any{
		"cycle_id": "cycle-old", "cycle_base_sha": "task-base", "commit_sha": "published-head", "phase": "published",
		"card_text": "Published card\n", "cycle_outcome": "published", "check_fix_attempts": 2, "review_fix_attempts": 3,
	}}
	if !reflect.DeepEqual(data["cycle_history"], wantHistory) || data["cycle_id"] == "cycle-old" {
		t.Fatalf("unexpected continuation history: %+v", data)
	}
}

func TestBeginContinuationWithMissingCardPreservesPublishedCycle(t *testing.T) {
	data := Data{"workflow_version": CurrentVersion, "phase": "published", "base_sha": "base",
		"cycle_base_sha": "base", "last_published_sha": "head", "commit_sha": "head", "cycle_id": "cycle-old"}
	if err := data.BeginContinuation(t.TempDir(), CycleOptions{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want missing card error, got %v", err)
	}
	if data["phase"] != "published" || data["commit_sha"] != "head" || data["cycle_id"] != "cycle-old" || data["cycle_history"] != nil {
		t.Fatalf("published cycle changed: %+v", data)
	}
}
