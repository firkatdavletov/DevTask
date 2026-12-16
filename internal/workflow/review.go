package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (r taskRun) reviewWithFixes(ctx context.Context, attempt string, allowSessions bool) error {
	_, err := progress.Step(ctx, "Review", func(ctx context.Context) (bool, error) {
		err := r.review(ctx, attempt, allowSessions)
		return err == nil, err
	})
	return err
}

func (r taskRun) review(ctx context.Context, attempt string, allowSessions bool) error {
	pending := r.saved["pending_review_fix"] == true
	if reason, _ := r.saved["review_skip_reason"].(string); reason != "" {
		if pending {
			return errors.New("Незавершённое исправление review блокирует публикацию.")
		}
		r.saved["reviewed_tree"] = r.saved["checked_tree"]
		progress.Emit(ctx, progress.Event{Kind: "stage", Stage: "review", Status: "skipped",
			Details: map[string]any{"reason": reason}})
		return nil
	}
	if pending {
		return errors.New("Незавершённое исправление review. Продолжите через run.")
	}
	for {
		checkedTree, _ := r.saved["checked_tree"].(string)
		matchesApproval := checkedTree != "" && r.saved["reviewed_tree"] == checkedTree
		matchesReview := checkedTree != "" && r.saved["review_tree"] == checkedTree
		result, _ := r.saved["review_result"].(map[string]any)
		reviewed := (matchesApproval || matchesReview) && result["status"] == "reviewed" && codex.ValidateReview(result) == nil
		blocking := reviewed && len(codex.BlockingFindings(result)) != 0
		if matchesApproval && reviewed && !blocking {
			r.saved["phase"] = "reviewed"
			if commit, _ := r.saved["commit_sha"].(string); commit != "" {
				r.saved["phase"] = "committed"
			}
			return nil
		}
		if !allowSessions {
			return errors.New("Нет актуального успешного review проверенного кода. До коммита выполните run; " +
				"для старого коммита завершите публикацию вручную.")
		}
		if matchesReview && blocking {
			if err := r.fixReview(ctx, attempt); err != nil {
				return err
			}
			dir := filepath.Join(attempt, fmt.Sprintf("after-review-fix-%v", r.saved["review_fix_attempts"]))
			if err := os.Mkdir(dir, 0777); err != nil {
				return err
			}
			if err := r.verifyWithFixes(ctx, dir, true); err != nil {
				return err
			}
			if err := r.saved.Save(r.statePath); err != nil {
				return err
			}
			continue
		}
		result, err := r.reviewOnce(ctx, attempt)
		if err != nil {
			return err
		}
		if len(codex.BlockingFindings(result)) == 0 {
			r.saved["reviewed_tree"], r.saved["phase"] = checkedTree, "reviewed"
			return r.saved.Save(r.statePath)
		}
	}
}

func (r taskRun) reviewOnce(ctx context.Context, attempt string) (_ map[string]any, err error) {
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return nil, err
	}
	checkedTree, _ := r.saved["checked_tree"].(string)
	if checkedTree == "" {
		return nil, errors.New("Перед review нужны успешные checks.")
	}
	if err := r.repo.AssertUnchangedChecks(ctx, r.saved, checkedTree, ""); err != nil {
		return nil, err
	}
	history, _ := r.saved["review_history"].([]any)
	dir := filepath.Join(attempt, fmt.Sprintf("review-%d", len(history)+1))
	if err := os.Mkdir(dir, 0777); err != nil {
		return nil, err
	}
	diff, err := r.taskDiff(ctx, worktree)
	if err != nil {
		return nil, err
	}
	diffPath := filepath.Join(dir, "checked.diff")
	if err := storage.WriteText(diffPath, diff); err != nil {
		return nil, err
	}
	if err := storage.WriteJSON(filepath.Join(dir, "review-context.json"), map[string]any{
		"card_file": r.card.Path, "base_sha": r.saved["base_sha"], "diff_file": diffPath,
		"checked_tree": checkedTree, "checks": r.saved["checks"], "plan_file": r.saved["plan_path"],
	}); err != nil {
		return nil, err
	}
	record := map[string]any{
		"cycle_id": r.saved["cycle_id"], "directory": dir, "checked_tree": checkedTree, "status": "running",
	}
	r.saved["review_history"] = append(history, record)
	if err := r.saved.Save(r.statePath); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			status, description := reviewFailure(err)
			if record["status"] == "running" {
				record["status"] = status
			}
			record["error"] = description
		}
		if saveErr := r.saveReviewRecord(dir, "review.json", record); saveErr != nil {
			err = saveErr
		}
	}()

	result, launchErr := r.agent.Launch(ctx, r.config, r.saved, codex.Request{
		Stage: "review", Directory: dir, CardPath: r.card.Path, TaskText: r.card.Text,
	})
	// Even an interrupted review may have changed the checked snapshot.
	if err := r.repo.AssertUnchangedChecks(context.WithoutCancel(ctx), r.saved, checkedTree,
		"Review изменил исходники или index. Проверьте изменения и выполните run --rerun."); err != nil {
		var mismatch *repository.SnapshotMismatch
		var gitExit *processes.CommandError
		// The Python workflow also requires a rerun when Git returns a nonzero status.
		if errors.As(err, &mismatch) || errors.As(err, &gitExit) {
			r.saved["requires_rerun"] = "Review"
		}
		return nil, err
	}
	if launchErr != nil {
		return nil, launchErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	record["status"], record["result"] = result["status"], result
	r.saved["review_result"] = result
	if result["status"] != "reviewed" {
		delete(r.saved, "review_tree")
		return nil, errors.New("Нужны уточнения или устранение блокеров review: " + blockers(result))
	}
	r.saved["review_tree"] = checkedTree
	return result, nil
}

func reviewFailure(err error) (string, string) {
	status, description := codex.FailureDetails(err)
	if status != "interrupted" {
		status = "failed"
	}
	return status, description
}

func (r taskRun) saveReviewRecord(dir, name string, record map[string]any) error {
	_, record["session_id"] = reports.EventUsage(filepath.Join(dir, "events.jsonl"), record["status"])
	if err := storage.WriteJSON(filepath.Join(dir, name), record); err != nil {
		return err
	}
	return r.saved.Save(r.statePath)
}
