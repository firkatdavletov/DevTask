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
	Config      inputs.Config
	Card        inputs.Card
	Environment inputs.Environment
	RunDir      string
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
	if args.command == "review" && args.card == "" {
		return invocation{}, fmt.Errorf("review требует ReviewRequest с branch и base.")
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
	call := invocation{Config: config, Environment: config.Environment(os.Environ())}
	if args.command == "review" {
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
	return call, nil
}

func previewPublish(ctx context.Context, runner processes.Runner, call invocation) error {
	client := repository.Client{Runner: runner, Env: call.Environment.Environ()}
	release, err := client.LockRun(ctx, call.Config.Repo, call.Card.Issue)
	if err != nil {
		return err
	}
	defer release()
	if err := validatePublishCycle(call); err != nil {
		return err
	}
	return errPreviewUnavailable
}

// Publication is still a preview. Validate existing cycles without writing them.
func validatePublishCycle(call invocation) error {
	config := call.Config
	statePath := filepath.Join(call.RunDir, "state.json")
	if !storage.IsFile(statePath) {
		return nil
	}
	saved, err := state.Load(statePath)
	if err != nil {
		return err
	}
	if err := saved.Migrate(); err != nil {
		return err
	}
	if saved["phase"] == "published" {
		return nil
	}
	profile, err := config.ResolveProfile(call.Card)
	if err != nil {
		return err
	}
	legacyText, err := config.LegacyTextProfile()
	if err != nil {
		return err
	}
	if err := saved.ConfigureCycle(call.RunDir, state.CycleOptions{
		Profile: profile, LegacyText: &legacyText, Setup: config.Setup,
	}); err != nil {
		return err
	}
	return saved.Migrate()
}
