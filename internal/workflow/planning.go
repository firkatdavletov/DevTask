package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func requirePlan(saved state.Data) error {
	switch saved["planning_status"] {
	case "skipped":
		if reason, _ := saved["planning_skip_reason"].(string); reason == "" {
			return errors.New("Не сохранена причина пропуска planning. Выполните run --rerun.")
		}
	case "planned":
		path, _ := saved["plan_path"].(string)
		if storage.IsFile(path) {
			digest, err := storage.FileDigest(path)
			if err != nil {
				return err
			}
			if digest == saved["plan_sha256"] {
				return nil
			}
		}
		return errors.New("Принятый plan.md потерян или изменён. До коммита начните новый цикл через run --rerun.")
	default:
		return errors.New("Planning не завершён. Выполните run до публикации.")
	}
	return nil
}

func (r taskRun) plan(ctx context.Context, attempt string) error {
	_, err := progress.Step(ctx, "Планирование", func(ctx context.Context) (bool, error) {
		switch r.saved["planning_status"] {
		case "skipped":
			progress.Emit(ctx, progress.Event{Kind: "stage", Stage: "planning", Status: "skipped",
				Details: map[string]any{"reason": r.saved["planning_skip_reason"]}})
		case "planned":
			if err := requirePlan(r.saved); err != nil {
				return false, err
			}
			progress.Emit(ctx, progress.Event{Kind: "stage", Stage: "planning", Status: "reused",
				Details: map[string]any{"plan_path": r.saved["plan_path"]}})
		default:
			if err := r.launchPlanning(ctx, attempt); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	return err
}

func (r taskRun) launchPlanning(ctx context.Context, attempt string) (err error) {
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return err
	}
	before, err := r.repo.ReadonlySnapshot(ctx, worktree)
	if err != nil {
		return err
	}
	history, _ := r.saved["planning_history"].([]any)
	if _, present := r.saved["planning_history"]; present && history == nil {
		return errors.New("Поле planning_history должно быть JSON-массивом.")
	}
	dir := filepath.Join(attempt, fmt.Sprintf("planning-%d", len(history)+1))
	if err := os.Mkdir(dir, 0777); err != nil {
		return err
	}
	if err := storage.WriteJSON(filepath.Join(dir, "snapshot-before.json"), before); err != nil {
		return err
	}
	record := map[string]any{"cycle_id": r.saved["cycle_id"], "directory": dir, "status": "running"}
	r.saved["planning_history"] = append(history, record)
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	defer func() {
		if finishErr := r.savePlanning(dir, record, err); finishErr != nil {
			err = finishErr
		}
	}()

	result, launchErr := r.agent.Launch(ctx, r.config, r.saved, codex.Request{
		Stage: "planning", Directory: dir, CardPath: r.card.Path, TaskText: r.card.Text,
	})
	// Validate the read-only contract even when execution failed or was interrupted.
	afterCtx := context.WithoutCancel(ctx)
	if _, err := r.repo.AssertWorktree(afterCtx, r.saved); err != nil {
		r.saved["requires_rerun"] = "Planning"
		return err
	}
	after, err := r.repo.ReadonlySnapshot(afterCtx, worktree)
	if err != nil {
		var commandErr *processes.CommandError
		if errors.As(err, &commandErr) {
			r.saved["requires_rerun"] = "Planning"
		}
		return err
	}
	if !before.Equal(after) {
		r.saved["requires_rerun"] = "Planning"
		return errors.New("Planning изменил исходники, права доступа или index. Проверьте изменения и выполните run --rerun.")
	}
	if launchErr != nil {
		return launchErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	record["status"], record["result"] = result["status"], result
	if result["status"] != "planned" {
		return errors.New("Нужны уточнения или устранение блокеров planning: " + blockers(result))
	}
	path := filepath.Join(dir, "plan.md")
	plan := strings.TrimRightFunc(result["plan"].(string), func(r rune) bool {
		return unicode.IsSpace(r) || r >= '\x1c' && r <= '\x1f'
	}) + "\n"
	if err := storage.WriteText(path, plan); err != nil {
		return err
	}
	r.saved["planning_status"], r.saved["plan_path"] = "planned", path
	r.saved["plan_sha256"], r.saved["planning_result"] = storage.TextDigest(plan), result
	record["plan_path"] = path
	return nil
}

func (r taskRun) savePlanning(dir string, record map[string]any, cause error) error {
	if cause != nil {
		status, description := codex.FailureDetails(cause)
		if record["status"] != "blocked" && record["status"] != "needs_input" {
			record["status"] = status
		}
		record["error"] = description
	}
	_, record["session_id"] = reports.EventUsage(filepath.Join(dir, "events.jsonl"), record["status"])
	usagePath := filepath.Join(dir, "usage.json")
	if usage, err := storage.ReadJSON[map[string]any](usagePath); err == nil && usage != nil {
		usage["status"] = record["status"]
		for _, key := range []string{"error", "plan_path"} {
			if value, ok := record[key]; ok {
				usage[key] = value
			}
		}
		// The planning record and checkpoint are still saved if usage is unavailable.
		_ = storage.WriteJSON(usagePath, usage)
	}
	if err := storage.WriteJSON(filepath.Join(dir, "planning.json"), record); err != nil {
		return err
	}
	return r.saved.Save(r.statePath)
}

func blockers(result map[string]any) string {
	var reasons []string
	for _, reason := range result["blockers"].([]any) {
		reasons = append(reasons, reason.(string))
	}
	if len(reasons) == 0 {
		return result["summary"].(string)
	}
	return strings.Join(reasons, "; ")
}
