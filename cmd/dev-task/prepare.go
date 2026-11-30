package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/inputs"
)

type invocation struct {
	Args          arguments
	Config        inputs.Config
	Card          inputs.Card
	Environment   inputs.Environment
	Profile       *inputs.Profile
	ReviewProfile *inputs.AgentProfile
}

func prepareInvocation(ctx context.Context, args arguments, out io.Writer) (invocation, error) {
	var cwd string
	project, err := inputStep(out, "Загрузка проекта", func() (inputs.Project, error) {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return inputs.Project{}, err
		}
		return inputs.LoadProject(ctx, cwd, args.project, args.config, args.command == "report")
	})
	if err != nil {
		return invocation{}, err
	}
	doc, err := inputs.ReadConfig(project, func(message string) { fmt.Fprintln(out, message) })
	if err != nil {
		return invocation{}, err
	}
	config, err := inputStep(out, "Проверка конфигурации", func() (inputs.Config, error) {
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
			err = call.Environment.ValidateReviewRefs(ctx, config, args.card, args.base)
		}
		if err != nil {
			// The complete review step is migrated with branch review.
			_, err = inputStep(out, "Review удалённой ветки", func() (bool, error) { return false, err })
			return invocation{}, err
		}
		call.ReviewProfile = &profile
		return call, nil
	}
	cardPath, err := inputs.ResolveCardPath(cwd, args.card, args.command == "run", config)
	if err != nil {
		return invocation{}, err
	}
	call.Card, err = inputStep(out, "Чтение карточки задачи", func() (inputs.Card, error) {
		return inputs.ReadCard(cardPath)
	})
	if err != nil || args.command == "report" {
		return call, err
	}
	tools := []string{"git", "gh"}
	if args.command == "run" {
		tools = append(tools, config.CodexBin)
	}
	_, err = inputStep(out, "Проверка инструментов", func() (bool, error) {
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
