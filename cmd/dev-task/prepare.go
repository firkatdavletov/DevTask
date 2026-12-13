package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type invocation struct {
	Args          arguments
	Config        inputs.Config
	Card          inputs.Card
	Environment   inputs.Environment
	Profile       *inputs.Profile
	ReviewProfile *inputs.AgentProfile
	RunDir        string
	State         state.Data
}

func prepareInvocation(ctx context.Context, runner processes.Runner, args arguments) (invocation, error) {
	var cwd string
	project, err := progress.Step(ctx, "Загрузка проекта", func(ctx context.Context) (inputs.Project, error) {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return inputs.Project{}, err
		}
		return inputs.LoadProject(ctx, runner, cwd, args.project, args.config, args.command == "report")
	})
	if err != nil {
		return invocation{}, err
	}
	doc, err := inputs.ReadConfig(project, func(message string) {
		progress.Emit(ctx, progress.Event{Kind: "warning", Message: message, Details: map[string]any{"field": "repo"}})
	})
	if err != nil {
		return invocation{}, err
	}
	config, err := progress.Step(ctx, "Проверка конфигурации", func(ctx context.Context) (inputs.Config, error) {
		return doc.Validate(args.command == "review")
	})
	if err != nil {
		return invocation{}, err
	}
	if err := config.ValidateLocations(); err != nil {
		return invocation{}, err
	}
	call := invocation{Args: args, Config: config, Environment: config.Environment(os.Environ())}
	if args.command == "review" {
		profile, err := config.ResolveReviewProfile()
		if err == nil {
			err = call.Environment.CheckTools(cwd, "git", config.CodexBin)
		}
		if err == nil {
			err = call.Environment.ValidateReviewRefs(ctx, runner, config, args.card, args.base)
		}
		if err != nil {
			// The complete review step is migrated with branch review.
			_, err = progress.Step(ctx, "Review удалённой ветки", func(context.Context) (bool, error) { return false, err })
			return invocation{}, err
		}
		call.ReviewProfile = &profile
		return call, nil
	}
	cardPath, err := inputs.ResolveCardPath(cwd, args.card, args.command == "run", config)
	if err != nil {
		return invocation{}, err
	}
	call.Card, err = progress.Step(ctx, "Чтение карточки задачи", func(ctx context.Context) (inputs.Card, error) {
		return inputs.ReadCard(cardPath)
	})
	if err != nil {
		return invocation{}, err
	}
	call.RunDir = storage.TaskDir(config.RunsRoot, config.Repo, call.Card.Issue)
	if args.command == "report" {
		return call, nil
	}
	tools := []string{"git", "gh"}
	if args.command == "run" {
		tools = append(tools, config.CodexBin)
	}
	_, err = progress.Step(ctx, "Проверка инструментов", func(context.Context) (bool, error) {
		return true, call.Environment.CheckTools(cwd, tools...)
	})
	if err != nil {
		return invocation{}, err
	}
	// The preview only reads the checkpoint, but must not race a Python
	// workflow preparing the same task in another checkout.
	client := repository.Client{Runner: runner, Env: call.Environment.Environ()}
	release, err := client.LockRun(ctx, config.Repo, call.Card.Issue)
	if err != nil {
		return invocation{}, err
	}
	defer release()
	return prepareCycle(call)
}

// The preview reads existing checkpoints and prepares their cycle in memory.
func prepareCycle(call invocation) (invocation, error) {
	args, config := call.Args, call.Config
	statePath := filepath.Join(call.RunDir, "state.json")
	if storage.IsFile(statePath) {
		saved, err := state.Load(statePath)
		if err != nil {
			return invocation{}, err
		}
		if err := saved.Migrate(); err != nil {
			return invocation{}, err
		}
		call.State = saved
		// Publication and continuation require remote and worktree validation
		// before opening a new cycle.
		if saved["phase"] == "published" || args.continuePR {
			return call, nil
		}
	} else {
		if args.command != "run" {
			return call, nil
		}
		if args.continuePR {
			return invocation{}, fmt.Errorf("Для --continue-pr нужно сохранённое состояние опубликованной задачи.")
		}
	}

	profile, err := config.ResolveProfile(call.Card)
	if err != nil {
		return invocation{}, err
	}
	call.Profile = &profile
	if call.State != nil {
		legacyText, err := config.LegacyTextProfile()
		if err != nil {
			return invocation{}, err
		}
		options := state.CycleOptions{
			Profile: profile, LegacyText: &legacyText, Setup: config.Setup,
			Rerun: args.rerun, SkipPlanning: args.skipPlanning, SkipReview: args.skipReview,
		}
		if err := call.State.ConfigureCycle(call.RunDir, options); err != nil {
			return invocation{}, err
		}
		if err := call.State.Migrate(); err != nil {
			return invocation{}, err
		}
	}
	return call, nil
}
