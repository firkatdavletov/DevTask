// Run one session in an isolated differential fixture, without starting a workflow.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx)
	stop()
	if errors.Is(err, context.Canceled) {
		os.Exit(130)
	}
	if err != nil {
		os.Exit(1)
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func run(ctx context.Context) error {
	root := must(os.Getwd())
	doc := must(inputs.ReadConfig(inputs.Project{Root: filepath.Join(root, "repo"), ConfigPath: filepath.Join(root, "config.json")}, nil))
	cfg := must(doc.Validate(false))
	if cfg.CodexBin != filepath.Join(root, "bin", "codex") {
		panic("expected fixture Codex")
	}
	saved := must(state.Load("saved.json"))
	request := must(storage.ReadJSON[codex.Request]("request.json"))
	client := codex.Client{Runner: processes.Local{}, Env: cfg.Environment(os.Environ()).Environ()}
	var events []progress.Event
	ctx = progress.WithObserver(ctx, "test", func(e progress.Event) { events = append(events, e) })
	result, err := client.Launch(ctx, cfg, saved, request)
	if outputErr := json.NewEncoder(os.Stdout).Encode([]any{events, result, saved}); outputErr != nil {
		panic(outputErr)
	}
	return err
}
