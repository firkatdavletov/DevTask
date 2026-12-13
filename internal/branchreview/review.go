// Package branchreview reviews two remote snapshots without touching the task workflow.
package branchreview

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type review struct {
	cfg              inputs.Config
	git              repository.Client
	agent            codex.Client
	dir, tree        string
	headRef, baseRef string
	saved            state.Data
}

func Run(ctx context.Context, runner codex.Runner, cfg inputs.Config, env inputs.Environment, branch, base string) error {
	_, err := progress.Step(ctx, "Review удалённой ветки", func(ctx context.Context) (bool, error) {
		profile, err := cfg.ResolveReviewProfile()
		if err != nil {
			return false, err
		}
		if err := env.CheckTools("", "git", cfg.CodexBin); err != nil {
			return false, err
		}
		if err := env.ValidateReviewRefs(ctx, runner, cfg, branch, base); err != nil {
			return false, err
		}

		environ := env.Environ()
		git := repository.Client{Runner: runner, Env: environ}
		slot, err := git.RepositorySlot(ctx, cfg.Repo)
		if err != nil {
			return false, err
		}
		defer slot.Close()

		id := reviewID()
		dir := filepath.Join(cfg.RunsRoot, storage.RepoKey(cfg.Repo), "reviews", id)
		if err := os.MkdirAll(filepath.Dir(dir), 0777); err != nil {
			return false, err
		}
		if err := os.Mkdir(dir, 0777); err != nil {
			return false, err
		}
		tree := filepath.Join(cfg.WorktreesRoot, "review-"+id)
		ref := "refs/dev-task/reviews/" + id
		r := review{
			cfg: cfg, git: git, agent: codex.Client{Runner: runner, Env: environ},
			dir: dir, tree: tree, headRef: ref + "/head", baseRef: ref + "/base",
			saved: state.Data{
				"mode": "branch_review", "repo": cfg.Repo, "remote": cfg.Remote, "branch": branch, "base": base,
				"worktree": tree, "phase": "preparing", "cycle_id": id,
				"execution_profile": map[string]any{"review": map[string]any{"model": profile.Model, "effort": profile.Effort}},
			},
		}
		err = r.execute(ctx, branch, base)
		if finishErr := r.finish(context.WithoutCancel(ctx), err); finishErr != nil {
			return false, finishErr
		}
		return err == nil, err
	})
	return err
}

func reviewID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return hex.EncodeToString(id[:])
}

func (r *review) execute(ctx context.Context, branch, base string) error {
	head, common, err := r.fetch(ctx, branch, base)
	if err != nil {
		return err
	}
	diff, err := progress.Step(ctx, "Подготовка diff", func(ctx context.Context) (string, error) {
		result, err := r.capture(ctx, false, "diff", "--binary", "--no-renames", common, head)
		return result.Stdout, err
	})
	if err != nil {
		return err
	}
	if err := storage.WriteText(filepath.Join(r.dir, "review.diff"), diff); err != nil {
		return err
	}
	if err := r.saved.Save(filepath.Join(r.dir, "review-context.json")); err != nil {
		return err
	}
	if diff == "" {
		r.saved["review_result"] = map[string]any{
			"status": "reviewed", "summary": "Изменений нет.", "findings": []any{}, "blockers": []any{},
		}
		return nil
	}
	if err := r.createTree(ctx, head); err != nil {
		return err
	}
	r.saved["worktree_branch"] = ""
	before, err := r.git.ReadonlySnapshot(ctx, r.tree)
	if err != nil {
		return err
	}
	r.saved["phase"] = "reviewing"
	if err := r.saved.Save(filepath.Join(r.dir, "state.json")); err != nil {
		return err
	}

	result, launchErr := r.agent.Launch(ctx, r.cfg, r.saved, codex.Request{
		Stage: "review", Directory: filepath.Join(r.dir, "attempt-1", "review-1"),
	})
	if launchErr == nil {
		r.saved["review_result"] = result
	}
	// A failed or interrupted session can also have changed the checkout.
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	after, err := r.git.ReadonlySnapshot(ctx, r.tree)
	if err != nil {
		return err
	}
	if !before.Equal(after) {
		return errors.New("Review изменил HEAD, index или исходники worktree.")
	}
	if launchErr != nil {
		return launchErr
	}
	return verdict(result)
}

func verdict(result map[string]any) error {
	if result["status"] != "reviewed" {
		var blockers []string
		for _, reason := range result["blockers"].([]any) {
			blockers = append(blockers, reason.(string))
		}
		return fmt.Errorf("Review не завершён: %s", strings.Join(blockers, "; "))
	}
	if len(codex.BlockingFindings(result)) != 0 {
		return errors.New("Review обнаружил замечания P0/P1/P2. См. отчёт.")
	}
	return nil
}

func (r *review) finish(ctx context.Context, cause error) error {
	switch {
	case cause == nil:
		r.saved["phase"] = "reviewed"
	case errors.Is(cause, context.Canceled):
		r.saved["phase"], r.saved["last_error"] = "interrupted", ""
	default:
		r.saved["phase"], r.saved["last_error"] = "failed", cause.Error()
	}

	if err := r.cleanupTree(ctx); err != nil {
		r.saved["retained_worktree"], r.saved["cleanup_error"] = true, err.Error()
		progress.Emit(ctx, progress.Event{Message: "Worktree сохранён: " + r.tree})
	}
	if err := r.deleteRefs(ctx); err != nil {
		return err
	}
	_, err := progress.Step(ctx, "Сохранение состояния review", func(context.Context) (bool, error) {
		return true, r.saved.Save(filepath.Join(r.dir, "state.json"))
	})
	if err != nil {
		return err
	}
	if err := reports.Update(ctx, r.dir, r.saved); err != nil {
		return err
	}
	progress.Emit(ctx, progress.Event{Message: "Отчёт review: " + filepath.Join(r.dir, "report.md")})
	return nil
}
