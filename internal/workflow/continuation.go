package workflow

import (
	"context"
	"errors"
	"slices"

	"github.com/firkatdavletov/DevTask/internal/repository"
)

func (r taskRun) requireSavedPR(ctx context.Context) error {
	pr, err := r.findPR(ctx)
	if err == nil && pr == nil {
		return errors.New("Сохранённый PR не найден.")
	}
	return err
}

func (r taskRun) checkContinuation(ctx context.Context, newCycle bool) error {
	commit, _ := r.saved["commit_sha"].(string)
	if newCycle {
		if commit == "" || !r.hasSavedPR() {
			return errors.New("Нет сохранённого опубликованного коммита и PR.")
		}
	} else if r.saved["continuation"] != true {
		return errors.New("--continue-pr требует опубликованный Draft PR.")
	}
	if err := r.requireSavedPR(ctx); err != nil {
		return err
	}
	if last, _ := r.saved["last_published_sha"].(string); newCycle && last != "" && last != commit {
		return errors.New("Сохранённый коммит не совпадает с последним опубликованным.")
	}
	if err := r.repo.AssertPublishedRemote(ctx, r.config, r.saved); err != nil {
		return err
	}
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return err
	}
	var previousTree string
	if !newCycle {
		previousTree, _ = r.saved["last_staged_tree"].(string)
		if previousTree == "" {
			previousTree, _ = r.saved["checked_tree"].(string)
		}
	}
	if err := r.repo.AssertContinuationIndex(ctx, worktree, r.config, previousTree); err != nil || !newCycle {
		return err
	}
	paths, err := r.repo.TaskChangedPaths(ctx, worktree, r.saved)
	if err != nil {
		return err
	}
	// A local edit can undo a published change and disappear from the PR diff.
	edits, err := r.repo.ChangedPaths(ctx, worktree, commit)
	if err != nil {
		return err
	}
	paths = append(paths, edits...)
	slices.Sort(paths)
	return repository.AssertScope(r.config, slices.Compact(paths))
}
