package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (r taskRun) verifyWithFixes(ctx context.Context, attempt string, allowFixes bool) error {
	if r.saved["pending_check_fix"] == true {
		if !allowFixes {
			return errors.New("Исправление checks не завершено. Продолжите через run до публикации.")
		}
		unchanged, err := r.repairCandidateUnchanged(ctx)
		if err != nil {
			return err
		}
		if unchanged {
			progress.Emit(ctx, progress.Event{Message: "Повтор обязательных проверок перед продолжением автоисправления checks."})
		} else if err := r.fixChecks(ctx, attempt); err != nil {
			return err
		}
	}
	for round := 0; ; round++ {
		dir := filepath.Join(attempt, fmt.Sprintf("checks-%d", round))
		if err := os.Mkdir(dir, 0777); err != nil {
			return err
		}
		evidence, err := progress.Step(ctx, "Обязательные проверки", func(ctx context.Context) ([]commandResult, error) {
			return r.verify(ctx, dir)
		})
		if err == nil {
			r.saved["pending_check_fix"] = false
			delete(r.saved, "last_check_failure")
			delete(r.saved, "last_error")
			return nil
		}
		var failed *commandFailure
		if !errors.As(err, &failed) {
			return err
		}
		r.saved["last_check_failure"] = evidence
		if err := r.saved.Save(r.statePath); err != nil {
			return err
		}
		if !allowFixes {
			hint := " Автоисправление доступно через run до создания коммита."
			if commit, _ := r.saved["commit_sha"].(string); commit != "" {
				hint = " После коммита автоисправление checks отключено; требуется ручное исправление."
			}
			return errors.New(failed.Error() + hint)
		}
		if err := r.fixChecks(ctx, attempt); err != nil {
			return err
		}
	}
}

func (r taskRun) verify(ctx context.Context, dir string) ([]commandResult, error) {
	delete(r.saved, "checked_tree")
	delete(r.saved, "checks")
	committed, _ := r.saved["commit_sha"].(string)
	r.saved["phase"] = "implemented"
	if committed != "" {
		r.saved["phase"] = "committed"
	}
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return nil, err
	}
	paths, err := r.repo.TaskChangedPaths(ctx, worktree, r.saved)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 && r.saved["continuation"] != true {
		return nil, errors.New("Нет изменений относительно исходной целевой ветки; PR не создан.")
	}
	if err := repository.AssertScope(r.config, paths); err != nil {
		return nil, err
	}
	// Stage the candidate and verify that checks leave it intact.
	tree, err := r.stageWorktree(ctx, worktree, true)
	if err != nil {
		return nil, err
	}
	args := []string{"diff", "--cached", "--check"}
	diff, err := r.repo.CaptureGit(ctx, worktree, true, args...)
	if err != nil {
		return nil, err
	}
	if diff.ExitCode != 0 {
		log := filepath.Join(dir, "diff-check.log")
		if err := storage.WriteText(log, diff.Stdout+diff.Stderr); err != nil {
			return nil, err
		}
		evidence := []commandResult{{
			Name: "git diff --check", Argv: append([]string{"git"}, args...), ExitCode: diff.ExitCode, Log: log,
		}}
		if err := storage.WriteJSON(filepath.Join(dir, "check.json"), evidence); err != nil {
			return nil, err
		}
		return evidence, &commandFailure{"git diff --check обнаружил ошибки пробелов или маркеры конфликта. Лог: " + log}
	}
	evidence, checkErr := r.runCommands(ctx, worktree, dir, "check", r.config.Checks)
	var failed *commandFailure
	if checkErr != nil && !errors.As(checkErr, &failed) {
		return nil, checkErr
	}
	// Only a check failure on the original candidate is eligible for repair.
	if err := r.repo.AssertUnchangedChecks(ctx, r.saved, tree, ""); err != nil {
		return nil, err
	}
	if checkErr != nil {
		return evidence, checkErr
	}
	if committed == "" {
		r.saved["phase"] = "verified"
	}
	r.saved["checks"], r.saved["checked_tree"] = evidence, tree
	return evidence, nil
}

// Record the last index written by DevTask so continuation can distinguish its
// own staged files from changes staged by the user between invocations.
func (r taskRun) stageWorktree(ctx context.Context, worktree string, checks bool) (string, error) {
	if _, err := r.repo.Git(ctx, worktree, "add", "--all"); err != nil {
		return "", err
	}
	continuation := r.saved["continuation"] == true
	if !checks && !continuation {
		return "", nil
	}
	tree, err := r.repo.Git(ctx, worktree, "write-tree")
	if err == nil && continuation {
		r.saved["last_staged_tree"] = tree
	}
	return tree, err
}
