// Package workflow orchestrates task setup, planning, implementation, checks, review, and publication.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type Options struct {
	Rerun, ContinuePR, SkipPlanning, SkipReview, LocalOnly bool
}

type taskRun struct {
	config         inputs.Config
	card           inputs.Card
	repo           repository.Client
	agent          codex.Client
	dir, statePath string
	saved          state.Data
	publishOnly    bool
}

func Run(ctx context.Context, runner codex.Runner, cfg inputs.Config, env inputs.Environment, card inputs.Card, runDir string, options Options) error {
	return runTask(ctx, runner, cfg, env, card, runDir, options, false)
}

func Publish(ctx context.Context, runner codex.Runner, cfg inputs.Config, env inputs.Environment, card inputs.Card, runDir string) error {
	return runTask(ctx, runner, cfg, env, card, runDir, Options{}, true)
}

func runTask(ctx context.Context, runner codex.Runner, cfg inputs.Config, env inputs.Environment, card inputs.Card, runDir string, options Options, publishOnly bool) error {
	environ := env.Environ()
	r := taskRun{
		config: cfg, card: card, dir: runDir, statePath: filepath.Join(runDir, "state.json"), publishOnly: publishOnly,
		repo: repository.Client{Runner: runner, Env: environ}, agent: codex.Client{Runner: runner, Env: environ},
	}
	release, err := r.repo.LockRun(ctx, cfg.Repo, card.Issue)
	if err != nil {
		return err
	}
	defer release()

	var profile inputs.Profile
	if !storage.IsFile(r.statePath) {
		switch {
		case options.ContinuePR:
			return errors.New("Для --continue-pr нужно сохранённое состояние опубликованной задачи.")
		case publishOnly:
			return errors.New("Сначала выполните run.")
		}
		profile, err = cfg.ResolveProfile(card)
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(runDir, 0777); err != nil {
		return err
	}
	r.saved, err = r.repo.Prepare(ctx, cfg, card, r.statePath)
	if err != nil {
		return err
	}

	alreadyPublished := r.saved["phase"] == "published" && !options.ContinuePR
	err = r.runCycle(ctx, profile, options)
	if err != nil {
		_, r.saved["last_error"] = codex.FailureDetails(err)
	}
	// A report failure must still leave the state available for the next run.
	reportCtx := ctx
	if ctx.Err() != nil {
		reportCtx = context.WithoutCancel(ctx)
	}
	reportErr := reports.Announce(reportCtx, runDir, r.saved)
	_, saveErr := progress.Step(ctx, "Сохранение состояния", func(context.Context) (bool, error) {
		return true, r.saved.Save(r.statePath)
	})
	switch {
	case saveErr != nil:
		return storage.FormatPathError(saveErr)
	case reportErr != nil:
		return storage.FormatPathError(reportErr)
	case err != nil:
		return storage.FormatPathError(err)
	case ctx.Err() != nil:
		return ctx.Err()
	case !options.LocalOnly && !alreadyPublished:
		_, err := r.repo.AssertWorktree(ctx, r.saved)
		return storage.FormatPathError(err)
	default:
		return nil
	}
}

func (r taskRun) runCycle(ctx context.Context, profile inputs.Profile, options Options) error {
	published := r.saved["phase"] == "published"
	newContinuation := published && options.ContinuePR
	if options.ContinuePR || (!published && r.saved["continuation"] == true) {
		if err := r.checkContinuation(ctx, newContinuation); err != nil {
			return err
		}
	}
	if !newContinuation {
		if err := r.saved.Migrate(); err != nil {
			return err
		}
	}
	digest := storage.TextDigest(r.card.Text)
	if previous, _ := r.saved["card_sha"].(string); !newContinuation && previous != "" && previous != digest {
		commit, _ := r.saved["commit_sha"].(string)
		if !options.Rerun || commit != "" {
			return errors.New("Карточка изменилась. До коммита используйте run --rerun; для опубликованного Draft PR — run --continue-pr. " +
				"Если новый коммит ещё не опубликован, сначала завершите publish с прежней карточкой.")
		}
	}
	if published && !newContinuation {
		pr, err := r.findPR(ctx)
		if err != nil {
			return err
		}
		if pr == nil {
			return errors.New("Сохранённый PR не найден.")
		}
		delete(r.saved, "last_error")
		progress.Emit(ctx, progress.Event{Message: fmt.Sprintf("Draft PR уже существует: %s", pr["url"])})
		_, err = r.repo.AssertWorktree(ctx, r.saved)
		return err
	}
	// For a new run the profile was validated before creating the worktree.
	if profile.Complexity == "" {
		var err error
		profile, err = r.config.ResolveProfile(r.card)
		if err != nil {
			return err
		}
	}
	cycle := state.CycleOptions{
		Profile: profile, Setup: r.config.Setup,
		Rerun: options.Rerun, SkipPlanning: options.SkipPlanning, SkipReview: options.SkipReview,
	}
	if newContinuation {
		if err := r.saved.BeginContinuation(r.dir, cycle); err != nil {
			return err
		}
	} else {
		legacy, err := r.config.LegacyTextProfile()
		if err != nil {
			return err
		}
		cycle.LegacyText = &legacy
		if err := r.saved.ConfigureCycle(r.dir, cycle); err != nil {
			return err
		}
	}
	if err := r.saved.Migrate(); err != nil {
		return err
	}

	r.saved["card_sha"] = digest
	if err := storage.WriteText(filepath.Join(r.dir, "task.md"), r.card.Text); err != nil {
		return err
	}
	attempt := filepath.Join(r.dir, fmt.Sprintf("attempt-%d", time.Now().UnixNano()))
	if err := os.Mkdir(attempt, 0777); err != nil {
		return err
	}
	r.saved["last_attempt"] = attempt
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	if r.saved["phase"] == "prepared" {
		if r.publishOnly {
			return errors.New("Нет завершённой реализации. Используйте run.")
		}
		if err := r.setup(ctx, attempt); err != nil {
			return err
		}
		if err := r.plan(ctx, attempt); err != nil {
			return err
		}
		if err := requirePlan(r.saved); err != nil {
			return err
		}
		r.saved["coding_started"] = true
		if err := r.saved.Save(r.statePath); err != nil {
			return err
		}
		if _, err := r.implement(ctx, attempt, nil); err != nil {
			return err
		}
		if err := r.saved.Save(r.statePath); err != nil {
			return err
		}
	}
	if err := requirePlan(r.saved); err != nil {
		return err
	}
	if r.saved["pending_review_fix"] == true {
		if r.publishOnly {
			return errors.New("Незавершённое исправление review. Продолжите через run.")
		}
		if err := r.fixReview(ctx, attempt); err != nil {
			return err
		}
	}
	commit, _ := r.saved["commit_sha"].(string)
	allowSessions := !r.publishOnly && commit == ""
	if err := r.verifyWithFixes(ctx, attempt, allowSessions); err != nil {
		return err
	}
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	if err := r.reviewWithFixes(ctx, attempt, allowSessions); err != nil {
		return err
	}
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	if options.LocalOnly {
		progress.Emit(ctx, progress.Event{Message: fmt.Sprintf("Готово локально. Worktree: %s", r.saved["worktree"])})
		progress.Emit(ctx, progress.Event{Message: "Состояние и логи: " + r.dir})
		_, err := r.repo.AssertWorktree(ctx, r.saved)
		return err
	}
	return r.publish(ctx)
}

func (r taskRun) implement(ctx context.Context, dir string, failure []commandResult) (map[string]any, error) {
	return progress.Step(ctx, "Разработка", func(ctx context.Context) (map[string]any, error) {
		worktree, err := r.repo.AssertWorktree(ctx, r.saved)
		if err != nil {
			return nil, err
		}
		if err := requirePlan(r.saved); err != nil {
			return nil, err
		}
		request := codex.Request{Stage: "coding", Directory: dir, CardPath: r.card.Path, TaskText: r.card.Text}
		if failure != nil {
			request.Stage = "check_fix"
			request.CheckFailure, err = r.writeCheckFailure(ctx, worktree, dir, failure)
			if err != nil {
				return nil, err
			}
		}
		result, err := r.agent.Launch(ctx, r.config, r.saved, request)
		if err != nil {
			return nil, err
		}
		if _, err := r.repo.AssertWorktree(ctx, r.saved); err != nil {
			return nil, err
		}
		r.saved["result"] = result
		if result["status"] != "implemented" {
			return result, errors.New("Нужны уточнения или устранение блокеров: " + blockers(result))
		}
		r.saved["phase"] = "implemented"
		return result, nil
	})
}
