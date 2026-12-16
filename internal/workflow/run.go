// Package workflow orchestrates task setup, planning, and implementation.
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
	Rerun, ContinuePR, SkipPlanning, SkipReview bool
}

var errChecksPending = errors.New("Реализация сохранена. Обязательные проверки пока недоступны в Go; продолжите через Python dev-task run.")

type taskRun struct {
	config         inputs.Config
	card           inputs.Card
	repo           repository.Client
	agent          codex.Client
	dir, statePath string
	saved          state.Data
}

func Run(ctx context.Context, runner codex.Runner, cfg inputs.Config, env inputs.Environment, card inputs.Card, runDir string, options Options) error {
	environ := env.Environ()
	r := taskRun{
		config: cfg, card: card, dir: runDir, statePath: filepath.Join(runDir, "state.json"),
		repo: repository.Client{Runner: runner, Env: environ}, agent: codex.Client{Runner: runner, Env: environ},
	}
	release, err := r.repo.LockRun(ctx, cfg.Repo, card.Issue)
	if err != nil {
		return err
	}
	defer release()

	var profile inputs.Profile
	switch {
	case storage.IsFile(r.statePath):
		saved, err := state.Load(r.statePath)
		if err != nil {
			return err
		}
		if options.ContinuePR || saved["phase"] == "published" || saved["continuation"] == true {
			return errors.New("Работа с опубликованным Draft PR пока недоступна в Go.")
		}
	case options.ContinuePR:
		return errors.New("Для --continue-pr нужно сохранённое состояние опубликованной задачи.")
	default:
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
	default:
		return errChecksPending
	}
}

func (r taskRun) runCycle(ctx context.Context, profile inputs.Profile, options Options) error {
	if err := r.saved.Migrate(); err != nil {
		return err
	}
	digest := storage.TextDigest(r.card.Text)
	if previous, _ := r.saved["card_sha"].(string); previous != "" && previous != digest {
		commit, _ := r.saved["commit_sha"].(string)
		if !options.Rerun || commit != "" {
			return errors.New("Карточка изменилась. До коммита используйте run --rerun; для опубликованного Draft PR — run --continue-pr. " +
				"Если новый коммит ещё не опубликован, сначала завершите publish с прежней карточкой.")
		}
	}
	// For a new run the profile was validated before creating the worktree.
	if profile.Complexity == "" {
		var err error
		profile, err = r.config.ResolveProfile(r.card)
		if err != nil {
			return err
		}
	}
	legacy, err := r.config.LegacyTextProfile()
	if err != nil {
		return err
	}
	if err := r.saved.ConfigureCycle(r.dir, state.CycleOptions{
		Profile: profile, LegacyText: &legacy, Setup: r.config.Setup,
		Rerun: options.Rerun, SkipPlanning: options.SkipPlanning, SkipReview: options.SkipReview,
	}); err != nil {
		return err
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
	if r.saved["phase"] != "prepared" {
		return requirePlan(r.saved)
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
	if err := r.implement(ctx, attempt); err != nil {
		return err
	}
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	if err := requirePlan(r.saved); err != nil {
		return err
	}
	delete(r.saved, "last_error")
	return nil
}

func (r taskRun) implement(ctx context.Context, attempt string) error {
	_, err := progress.Step(ctx, "Разработка", func(ctx context.Context) (bool, error) {
		if _, err := r.repo.AssertWorktree(ctx, r.saved); err != nil {
			return false, err
		}
		if err := requirePlan(r.saved); err != nil {
			return false, err
		}
		result, err := r.agent.Launch(ctx, r.config, r.saved, codex.Request{
			Stage: "coding", Directory: attempt, CardPath: r.card.Path, TaskText: r.card.Text,
		})
		if err != nil {
			return false, err
		}
		if _, err := r.repo.AssertWorktree(ctx, r.saved); err != nil {
			return false, err
		}
		r.saved["result"] = result
		if result["status"] != "implemented" {
			return false, errors.New("Нужны уточнения или устранение блокеров: " + blockers(result))
		}
		r.saved["phase"] = "implemented"
		return true, nil
	})
	return err
}
