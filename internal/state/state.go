// Package state reads and upgrades task checkpoints while preserving fields
// owned by other workflow stages and versions.
package state

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

const CurrentVersion = 4

var ErrFutureVersion = errors.New("Состояние создано более новой версией dev-task.")

// Data retains the original JSON object, including unrecognized fields and explicit nulls.
type Data map[string]any

func Load(path string) (Data, error) {
	data, err := storage.ReadJSON[Data](path)
	if err == nil && data == nil {
		err = errors.New("Состояние должно быть JSON-объектом.")
	}
	return data, err
}

func (data Data) Save(path string) error {
	if data == nil {
		return errors.New("Состояние должно быть JSON-объектом.")
	}
	return storage.WriteJSON(path, data)
}

// Migrate applies defaults common to all task states. A version older than
// 3 advances only after ConfigureCycle has recovered its execution settings.
func (data Data) Migrate() error {
	version, err := data.version()
	if err != nil {
		return err
	}
	base, exists := data["base_sha"]
	if !exists {
		return errors.New("В состоянии отсутствует поле base_sha.")
	}
	if result := data["result"]; truthy(result) {
		fields, ok := result.(map[string]any)
		if !ok {
			return errors.New("Поле result должно быть JSON-объектом.")
		}
		setDefault(fields, "verification_limits", []any{})
	}
	setDefault(data, "cycle_base_sha", base)
	if data["phase"] == "published" {
		setDefault(data, "last_published_sha", data["commit_sha"])
	}
	if version == 3 {
		data["workflow_version"] = CurrentVersion
	}
	return nil
}

func (data Data) version() (float64, error) {
	value, present := data["workflow_version"]
	if !present {
		return 0, nil
	}
	version, ok := number(value)
	if !ok || math.IsNaN(version) {
		return 0, errors.New("Некорректное поле workflow_version.")
	}
	if version > CurrentVersion {
		return 0, ErrFutureVersion
	}
	return version, nil
}

// ArchiveCycle snapshots only the persisted fields belonging to the current
// cycle, including the previous card rather than the caller's new card.
func (data Data) ArchiveCycle(runDir string) error {
	if !truthy(data["cycle_id"]) {
		return nil
	}
	record := map[string]any{"card_text": ""}
	for _, key := range []string{
		"cycle_id", "cycle_base_sha", "commit_sha", "card_sha", "result", "checks", "review_result",
		"execution_profile", "plan_path", "phase", "cycle_outcome", "check_fix_attempts", "review_fix_attempts",
	} {
		if value, present := data[key]; present {
			record[key] = value
		}
	}
	cardPath := filepath.Join(runDir, "task.md")
	if storage.IsFile(cardPath) {
		text, err := storage.ReadText(cardPath)
		if err != nil {
			return err
		}
		record["card_text"] = text
	}
	var history []any
	if value, present := data["cycle_history"]; present {
		var ok bool
		history, ok = value.([]any)
		if !ok {
			return errors.New("Поле cycle_history должно быть JSON-массивом.")
		}
	}
	data["cycle_history"] = append(history, record)
	return nil
}

func setDefault(data map[string]any, key string, value any) {
	if _, found := data[key]; !found {
		data[key] = value
	}
}

func number(value any) (float64, bool) {
	switch n := value.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil || math.IsInf(f, 0)
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func truthy(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case string:
		return value != ""
	case map[string]any:
		return len(value) != 0
	case []any:
		return len(value) != 0
	default:
		n, ok := number(value)
		return !ok || n != 0
	}
}
