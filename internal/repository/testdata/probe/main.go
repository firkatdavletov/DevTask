// Test driver for repository operations that precede the workflow port.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
)

func main() {
	if err := run(context.Background(), os.Args[1], os.Args[2], os.Args[3:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, action, dir string, args []string) error {
	client := repository.Client{Runner: processes.Local{}}
	switch action {
	case "task":
		return hold(client.TaskLock(ctx, dir, args[0]))
	case "slot":
		return hold(client.RepositorySlot(ctx, dir))
	case "write":
		return hold(client.GitWriteLock(ctx, dir))
	case "snapshot":
		return output(client.ReadonlySnapshot(ctx, dir))
	}

	doc, err := inputs.ReadConfig(inputs.Project{Root: filepath.Join(dir, "repo"), ConfigPath: filepath.Join(dir, "config.json")}, nil)
	if err != nil {
		return err
	}
	cfg, err := doc.Validate(false)
	if err != nil {
		return err
	}
	client.Env = cfg.Environment(os.Environ()).Environ()
	path := filepath.Join(dir, "run", "state.json")
	switch action {
	case "prepare":
		card, err := inputs.ReadCard(filepath.Join(dir, "task.md"))
		if err != nil {
			return err
		}
		release, err := client.LockRun(ctx, cfg.Repo, card.Issue)
		if err != nil {
			return err
		}
		defer release()
		ctx = progress.WithObserver(ctx, "run", func(e progress.Event) {
			fmt.Println(e.Status, e.Details["name"])
		})
		_, err = client.Prepare(ctx, cfg, card, path)
		return err
	case "scope":
		return repository.AssertScope(cfg, args)
	}
	saved, err := state.Load(path)
	if err != nil {
		return err
	}
	switch action {
	case "paths":
		return output(client.TaskChangedPaths(ctx, saved["worktree"].(string), saved))
	case "checks":
		return client.AssertUnchangedChecks(ctx, saved, args[0], "")
	case "published":
		return client.AssertPublishedRemote(ctx, cfg, saved)
	default:
		return fmt.Errorf("unknown action %s", action)
	}
}

func output(value any, err error) error {
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(value)
}

func hold(lock *os.File, err error) error {
	if err != nil {
		return err
	}
	defer lock.Close()
	fmt.Println("acquired")
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}
