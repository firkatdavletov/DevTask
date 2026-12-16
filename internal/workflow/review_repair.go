package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (r taskRun) fixReview(ctx context.Context, attempt string) error {
	_, err := progress.Step(ctx, "Исправление замечаний review", func(ctx context.Context) (bool, error) {
		err := r.launchReviewFix(ctx, attempt)
		return err == nil, err
	})
	return err
}

func (r taskRun) launchReviewFix(ctx context.Context, attempt string) (err error) {
	if commit, _ := r.saved["commit_sha"].(string); commit != "" {
		return errors.New("После коммита исправления review отключены.")
	}
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return err
	}
	if err := r.assertTaskScope(ctx, worktree); err != nil {
		return err
	}
	review, _ := r.saved["review_result"].(map[string]any)
	if err := codex.ValidateReview(review); err != nil {
		return fmt.Errorf("Некорректный сохранённый результат review. Восстановите результат или выполните run --rerun. %w", err)
	}
	findings := codex.BlockingFindings(review)
	if review["status"] != "reviewed" || len(findings) == 0 {
		return errors.New("Нет замечаний P0/P1/P2 для исправления.")
	}
	count, err := repairCount(r.saved, "review_fix_attempts")
	if err != nil {
		return err
	}
	limit := r.config.MaxFixIterations
	if count >= limit {
		history, _ := r.saved["review_history"].([]any)
		var reviewDir any
		if len(history) > 0 {
			record, _ := history[len(history)-1].(map[string]any)
			reviewDir = record["directory"]
		}
		return fmt.Errorf("Исчерпан лимит исправлений review (%d/%d). Замечания: %v. До коммита используйте run --rerun.",
			count, limit, reviewDir)
	}
	iteration := count + 1
	dir := filepath.Join(attempt, fmt.Sprintf("review-fix-%d", iteration))
	if err := os.Mkdir(dir, 0777); err != nil {
		return err
	}
	if _, err := r.repo.Git(ctx, worktree, "add", "--all"); err != nil {
		return err
	}
	diff, err := r.taskDiff(ctx, worktree)
	if err != nil {
		return err
	}
	diffPath := filepath.Join(dir, "current.diff")
	if err := storage.WriteText(diffPath, diff); err != nil {
		return err
	}
	if err := storage.WriteJSON(filepath.Join(dir, "review-failure.json"), map[string]any{
		"findings": findings, "review": review, "card_file": r.card.Path, "diff_file": diffPath, "plan_file": r.saved["plan_path"],
	}); err != nil {
		return err
	}
	record := map[string]any{
		"cycle_id": r.saved["cycle_id"], "iteration": iteration, "directory": dir, "status": "running", "findings": findings,
	}
	history, _ := r.saved["review_fix_history"].([]any)
	r.saved["review_fix_history"] = append(history, record)
	r.saved["review_fix_attempts"], r.saved["pending_review_fix"] = iteration, true
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	progress.Emit(ctx, progress.Event{Kind: "retry", Stage: "review_fix",
		Details: map[string]any{"iteration": iteration, "limit": limit, "directory": dir}})
	started := time.Now()
	defer func() {
		if err != nil {
			record["status"], record["error"] = reviewFailure(err)
		}
		record["seconds"] = math.RoundToEven(time.Since(started).Seconds()*100) / 100
		if saveErr := r.saveReviewRecord(dir, "fix.json", record); saveErr != nil {
			err = saveErr
		}
	}()

	// Keep the accepted implementation and its session intact during the repair.
	candidate := maps.Clone(r.saved)
	result, err := r.agent.Launch(ctx, r.config, candidate, codex.Request{
		Stage: "review_fix", Directory: dir, CardPath: r.card.Path, TaskText: r.card.Text,
	})
	if err != nil {
		return err
	}
	if _, err := r.repo.AssertWorktree(ctx, r.saved); err != nil {
		return err
	}
	if err := r.assertTaskScope(ctx, worktree); err != nil {
		return err
	}
	record["result"] = result
	if result["status"] != "implemented" {
		return errors.New("Исправление review заблокировано: " + blockers(result))
	}

	previous, _ := r.saved["result"].(map[string]any)
	r.saved["result"] = codex.MergeImplementation(previous, result, "Исправления review: ")
	r.saved["phase"], r.saved["pending_review_fix"] = "implemented", false
	for _, key := range []string{"checked_tree", "checks", "reviewed_tree", "review_tree"} {
		delete(r.saved, key)
	}
	record["status"] = "implemented"
	return nil
}
