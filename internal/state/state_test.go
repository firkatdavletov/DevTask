package state

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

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
