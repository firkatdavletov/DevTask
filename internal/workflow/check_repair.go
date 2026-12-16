package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (r taskRun) assertCheckRepairScope(ctx context.Context, worktree string) error {
	paths, err := r.repo.TaskChangedPaths(ctx, worktree, r.saved)
	if err != nil {
		return err
	}
	return repository.AssertScope(r.config, paths)
}

func (r taskRun) repairCandidateUnchanged(ctx context.Context) (bool, error) {
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return false, err
	}
	if err := r.assertCheckRepairScope(ctx, worktree); err != nil {
		return false, err
	}
	if _, err := r.repo.Git(ctx, worktree, "add", "--all"); err != nil {
		return false, err
	}
	history, _ := r.saved["check_fix_history"].([]any)
	var previous string
	if len(history) > 0 {
		last, _ := history[len(history)-1].(map[string]any)
		dir, _ := last["directory"].(string)
		previous = filepath.Join(dir, "current.diff")
	}
	diff, err := r.checkRepairDiff(ctx, worktree)
	if err != nil || previous == "" || !storage.IsFile(previous) {
		return false, err
	}
	before, err := storage.ReadText(previous)
	return err == nil && before == diff, err
}

func (r taskRun) checkRepairDiff(ctx context.Context, worktree string) (string, error) {
	base, _ := r.saved["base_sha"].(string)
	diff, err := r.repo.CaptureGit(ctx, worktree, false, "diff", "--binary", "--no-renames", base)
	return diff.Stdout, err
}

func (r taskRun) writeCheckFailure(ctx context.Context, worktree, dir string, failure []commandResult) (json.RawMessage, error) {
	diff, err := r.checkRepairDiff(ctx, worktree)
	if err != nil {
		return nil, err
	}
	diffPath := filepath.Join(dir, "current.diff")
	if err := storage.WriteText(diffPath, diff); err != nil {
		return nil, err
	}
	// Keep the field order of the evidence when embedding it in the prompt.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(failure); err != nil {
		return nil, err
	}
	checks := json.RawMessage(bytes.TrimSpace(encoded.Bytes()))
	err = storage.WriteJSON(filepath.Join(dir, "check-failure.json"), map[string]any{
		"checks": checks, "base_sha": r.saved["base_sha"], "card_file": r.card.Path, "diff_file": diffPath,
	})
	return checks, err
}

func (r taskRun) fixChecks(ctx context.Context, attempt string) (err error) {
	if commit, _ := r.saved["commit_sha"].(string); commit != "" {
		return errors.New("После коммита автоисправление checks отключено. Проверьте изменения вручную.")
	}
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return err
	}
	if err := r.assertCheckRepairScope(ctx, worktree); err != nil {
		return err
	}
	count, err := checkRepairCount(r.saved["check_fix_attempts"])
	if err != nil {
		return err
	}
	failure, err := checkFailureEvidence(r.saved["last_check_failure"])
	if err != nil {
		return err
	}
	var failedLogs []string
	for _, command := range failure {
		if command.ExitCode != 0 {
			failedLogs = append(failedLogs, command.Log)
		}
	}
	logs := strings.Join(failedLogs, ", ")
	limit := r.config.MaxCheckFixIterations
	if limit == 0 {
		return errors.New("Автоисправление checks отключено (max_check_fix_iterations=0). Логи: " + logs)
	}
	if count >= limit {
		return fmt.Errorf("Исчерпан лимит автоисправлений checks (%d/%d). Логи: %s. Исправьте код вручную "+
			"либо начните новый цикл через run --rerun.", count, limit, logs)
	}
	iteration := count + 1
	dir := filepath.Join(attempt, fmt.Sprintf("check-fix-%d", iteration))
	if err := os.Mkdir(dir, 0777); err != nil {
		return err
	}
	history, _ := r.saved["check_fix_history"].([]any)
	record := map[string]any{"iteration": iteration, "directory": dir, "status": "running", "failure": r.saved["last_check_failure"]}
	r.saved["check_fix_history"] = append(history, record)
	r.saved["check_fix_attempts"], r.saved["pending_check_fix"] = iteration, true
	// Save the spent attempt before Codex can edit the worktree.
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	started := time.Now()
	defer func() {
		if saveErr := r.saveCheckFix(dir, record, started, err); saveErr != nil {
			err = saveErr
		}
	}()
	progress.Emit(ctx, progress.Event{Kind: "retry", Stage: "check_fix",
		Message: fmt.Sprintf("Автоисправление checks: %d/%d", iteration, limit),
		Details: map[string]any{"iteration": iteration, "limit": limit}})

	// Include untracked edits left by an interrupted repair in the next diff.
	if _, err := r.repo.Git(ctx, worktree, "add", "--all"); err != nil {
		return err
	}
	candidate := r
	candidate.saved = maps.Clone(r.saved)
	result, err := candidate.implement(ctx, dir, failure)
	if result != nil {
		record["result"] = result
	}
	if err != nil {
		return err
	}
	if err := r.assertCheckRepairScope(ctx, worktree); err != nil {
		return err
	}
	original, _ := r.saved["result"].(map[string]any)
	r.saved["result"] = codex.MergeImplementation(original, result, "Исправления checks: ")
	r.saved["phase"], r.saved["pending_check_fix"] = "implemented", false
	if id, _ := candidate.saved["session_id"].(string); id != "" {
		r.saved["session_id"] = id
	}
	record["status"] = "implemented"
	return nil
}

func (r taskRun) saveCheckFix(dir string, record map[string]any, started time.Time, cause error) error {
	if cause != nil {
		status, description := codex.FailureDetails(cause)
		if status != "interrupted" {
			status = "failed"
		}
		record["status"], record["error"] = status, description
	}
	record["seconds"] = math.RoundToEven(time.Since(started).Seconds()*100) / 100
	if _, id := reports.EventUsage(filepath.Join(dir, "events.jsonl"), record["status"]); id != nil {
		record["session_id"] = id
	}
	if err := storage.WriteJSON(filepath.Join(dir, "fix.json"), record); err != nil {
		return err
	}
	return r.saved.Save(r.statePath)
}

func checkRepairCount(value any) (int64, error) {
	switch n := value.(type) {
	case nil:
		return 0, nil
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case json.Number:
		if count, err := n.Int64(); err == nil {
			return count, nil
		}
	}
	return 0, errors.New("Некорректное поле check_fix_attempts.")
}

func checkFailureEvidence(value any) ([]commandResult, error) {
	if rows, ok := value.([]commandResult); ok {
		return rows, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	rows, err := storage.DecodeJSON[[]commandResult](string(data))
	if err != nil || len(rows) == 0 {
		return nil, errors.New("Некорректное поле last_check_failure.")
	}
	return rows, nil
}
