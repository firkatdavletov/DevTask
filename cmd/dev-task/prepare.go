package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
)

type invocation struct {
	Args          arguments
	Config        inputs.Config
	Card          inputs.Card
	Environment   inputs.Environment
	Profile       *inputs.Profile
	ReviewProfile *inputs.AgentProfile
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
	if err != nil || args.command == "report" {
		return call, err
	}
	tools := []string{"git", "gh"}
	if args.command == "run" {
		tools = append(tools, config.CodexBin)
	}
	_, err = progress.Step(ctx, "Проверка инструментов", func(context.Context) (bool, error) {
		return true, call.Environment.CheckTools(cwd, tools...)
	})
	if err != nil || args.command != "run" {
		return call, err
	}
	repoKey := sha256.Sum256([]byte(config.Repo))
	statePath := filepath.Join(config.RunsRoot, fmt.Sprintf("%x", repoKey[:6]), call.Card.Issue, "state.json")
	if inputs.IsFile(statePath) {
		return call, nil
	}
	if args.continuePR {
		return invocation{}, fmt.Errorf("Для --continue-pr нужно сохранённое состояние опубликованной задачи.")
	}
	profile, err := config.ResolveProfile(call.Card)
	if err != nil {
		return invocation{}, err
	}
	call.Profile = &profile
	return call, nil
}
