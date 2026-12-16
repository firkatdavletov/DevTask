// Package reports rebuilds reports from saved run state and session logs.
package reports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

const limitNote = "Оценка изменения общих лимитов аккаунта; параллельные задачи и задержки обновления могут влиять на результат."

// Refresh rebuilds the two reports without updating the saved checkpoint or using
// the workflow's task, repository slot, or Git locks.
func Refresh(ctx context.Context, runDir string, announce bool) error {
	path := filepath.Join(runDir, "state.json")
	if !storage.IsFile(path) {
		return errors.New("Состояние задачи не найдено; сначала выполните run.")
	}
	text, err := storage.ReadText(path)
	if err != nil {
		return err
	}
	state, err := storage.DecodeJSON[object](text)
	if err != nil {
		return storage.JSONError(text, err)
	}
	if state == nil {
		return errors.New("Состояние должно быть JSON-объектом.")
	}
	return update(ctx, state, runDir, announce, nil)
}

// Update uses the live cycle, which can be newer than state.json. The caller
// owns checkpoint writes, including the task usage summary.
func Update(ctx context.Context, runDir string, saved map[string]any) error {
	return updateLive(ctx, runDir, saved, false)
}

// Announce updates the live task report and prints its usage and location.
func Announce(ctx context.Context, runDir string, saved map[string]any) error {
	return updateLive(ctx, runDir, saved, true)
}

func updateLive(ctx context.Context, runDir string, saved map[string]any, announce bool) error {
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	var fields object
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	return update(ctx, fields, runDir, announce, saved)
}

func update(ctx context.Context, state object, runDir string, announce bool, saved map[string]any) error {
	_, err := progress.Step(ctx, "Формирование отчёта", func(ctx context.Context) (bool, error) {
		branchReview := state.text("mode") == "branch_review"
		reportPath := filepath.Join(runDir, "report.md")
		tokens, err := rebuild(ctx, state, runDir, reportPath, branchReview, saved)
		if err != nil {
			return false, err
		}
		progress.Emit(ctx, progress.Event{Kind: "report", Status: "updated",
			Details: map[string]any{"report_path": reportPath, "run_dir": runDir}})
		if announce && !branchReview {
			progress.Emit(ctx, progress.Event{Message: "Токены Codex: " + tokenText(tokens)})
			progress.Emit(ctx, progress.Event{Message: "Отчёт: " + reportPath})
		}
		return true, nil
	})
	return err
}

func rebuild(ctx context.Context, state object, runDir, reportPath string, branchReview bool, saved map[string]any) (tokenUsage, error) {
	if !branchReview {
		lock, err := usageLock(ctx, runDir)
		if err != nil {
			return tokenUsage{}, err
		}
		defer lock.Close()
	}
	sessions, err := recoverSessions(ctx, runDir)
	if err != nil {
		return tokenUsage{}, err
	}
	total := aggregate(sessions)
	var document map[string]any
	var markdown string
	if branchReview {
		document, markdown, err = branchReport(state, sessions, total)
	} else {
		document, markdown, err = taskReport(state, runDir, sessions, total)
	}
	if err != nil {
		return tokenUsage{}, err
	}
	if err := ctx.Err(); err != nil {
		return tokenUsage{}, err
	}
	if err := storage.WriteJSON(filepath.Join(runDir, "report.json"), document); err != nil {
		return tokenUsage{}, err
	}
	if err := storage.WriteText(reportPath, markdown); err != nil {
		return tokenUsage{}, err
	}
	if !branchReview && saved != nil {
		saved["usage"] = map[string]any{"total": total, "stages": document["stages"]}
	}
	return total.Tokens, nil
}

func usageLock(ctx context.Context, runDir string) (*os.File, error) {
	return storage.LockFile(ctx, filepath.Join(runDir, "usage.lock"), true)
}

type reviewCycle struct {
	ID      json.RawMessage `json:"cycle_id"`
	First   *int            `json:"first_p1_p2"`
	Last    *int            `json:"last_p1_p2"`
	Reviews []object        `json:"reviews"`
}

func reviewQuality(state object) ([]reviewCycle, string) {
	cycles := []reviewCycle{}
	indices := make(map[string]int)
	currentID := string(raw(decode[any](state["cycle_id"])))
	status := "not_assessed"
	for _, review := range decode[[]object](state["review_history"]) {
		id := review.field("cycle_id", `"legacy"`)
		key := string(raw(decode[any](id)))
		index, found := indices[key]
		if !found {
			index = len(cycles)
			indices[key] = index
			cycles = append(cycles, reviewCycle{ID: id})
		}
		cycle := &cycles[index]
		cycle.Reviews = append(cycle.Reviews, review)
		result := decode[object](review["result"])
		if result.text("status") != "reviewed" {
			continue
		}
		if string(raw(decode[any](review["cycle_id"]))) == currentID {
			status = "assessed"
		}
		count := 0
		for _, finding := range decode[[]object](result["findings"]) {
			if priority := finding.text("priority"); priority == "P1" || priority == "P2" {
				count++
			}
		}
		if cycle.First == nil {
			cycle.First = &count
		}
		cycle.Last = &count
	}
	return cycles, status
}

type taskReportData struct {
	total                        usageSummary
	stages                       map[string]usageSummary
	cycles                       []reviewCycle
	qualityStatus                string
	fixesStarted, fixesCompleted int
	verificationLimits           json.RawMessage
}

func taskReport(state object, runDir string, sessions []session, total usageSummary) (map[string]any, string, error) {
	for _, key := range []string{"issue", "phase"} {
		if _, ok := state[key]; !ok {
			return nil, "", fmt.Errorf("В состоянии отсутствует поле %s.", key)
		}
	}
	report := taskReportData{total: total, stages: make(map[string]usageSummary, len(stages))}
	for _, stage := range stages {
		var matching []session
		for _, session := range sessions {
			if session.fields.text("stage") == stage.key {
				matching = append(matching, session)
			}
		}
		report.stages[stage.key] = aggregate(matching)
	}
	report.cycles, report.qualityStatus = reviewQuality(state)
	fixes := decode[[]object](state["review_fix_history"])
	report.fixesStarted = len(fixes)
	for _, fix := range fixes {
		if fix.text("status") == "implemented" {
			report.fixesCompleted++
		}
	}
	result := decode[object](state["result"])
	report.verificationLimits = result.field("verification_limits", "[]")
	document := map[string]any{
		"version":              3,
		"issue":                state["issue"],
		"phase":                state["phase"],
		"last_error":           state.field("last_error", "null"),
		"cycle_history":        state.field("cycle_history", "[]"),
		"cycle_base_sha":       state.field("cycle_base_sha", "null"),
		"last_published_sha":   state.field("last_published_sha", "null"),
		"verification_limits":  report.verificationLimits,
		"total":                total,
		"stages":               report.stages,
		"sessions":             sessions,
		"profile":              state.field("execution_profile", "null"),
		"planning_status":      state.field("planning_status", "null"),
		"planning_skip_reason": state.field("planning_skip_reason", "null"),
		"plan_path":            state.field("plan_path", "null"),
		"planning_history":     state.field("planning_history", "[]"),
		"review_skip_reason":   state.field("review_skip_reason", "null"),
		"quality_status":       report.qualityStatus,
		"quality":              report.cycles,
		"limit_note":           limitNote,
		"review_fix_attempts":  state.field("review_fix_attempts", "0"),
		"review_fix_started":   report.fixesStarted,
		"review_fix_completed": report.fixesCompleted,
	}
	markdown, err := report.markdown(state, runDir, sessions)
	return document, markdown, err
}
