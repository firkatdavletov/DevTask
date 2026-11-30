package state

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (data Data) legacyCodingStarted(runDir string) (bool, error) {
	if value, present := data["coding_started"]; present {
		return truthy(value), nil
	}
	phase, present := data["phase"]
	if !present {
		return false, errors.New("В состоянии отсутствует поле phase.")
	}
	if phase != "prepared" {
		return true, nil
	}
	cycleID := data["cycle_id"]
	ambiguous, hadLogs := false, false
	attempts, _ := os.ReadDir(runDir)
	for _, attempt := range attempts {
		if !strings.HasPrefix(attempt.Name(), "attempt-") {
			continue
		}
		path := filepath.Join(runDir, attempt.Name())
		usagePath := filepath.Join(path, "usage.json")
		_, usageErr := os.Stat(usagePath)
		_, eventsErr := os.Stat(filepath.Join(path, "events.jsonl"))
		if usageErr != nil && eventsErr != nil {
			continue
		}
		hadLogs = true
		usage, _ := storage.ReadJSON[map[string]any](usagePath)
		if stage, present := usage["stage"]; present && stage != "coding" {
			continue
		}
		if truthy(cycleID) && reflect.DeepEqual(usage["cycle_id"], cycleID) {
			return true, nil
		}
		if !truthy(cycleID) || !truthy(usage["cycle_id"]) {
			ambiguous = true
		}
	}
	return ambiguous || (!hadLogs && truthy(data["result"])), nil
}

func (data Data) legacySetupCompleted(setup []inputs.Command) bool {
	if len(setup) == 0 {
		return true
	}
	lastAttempt, ok := data["last_attempt"].(string)
	if !ok {
		return false
	}
	steps, err := storage.ReadJSON[[]map[string]any](filepath.Join(lastAttempt, "setup.json"))
	if err != nil || len(steps) != len(setup) {
		return false
	}
	for i, step := range steps {
		exit, validExit := number(step["exit_code"])
		argv, validArgv := step["argv"].([]any)
		if !validExit || exit != 0 || !validArgv || len(argv) != len(setup[i].Argv) || step["name"] != setup[i].Name {
			return false
		}
		for j, value := range argv {
			if value != setup[i].Argv[j] {
				return false
			}
		}
	}
	return true
}
