package workflow

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type commandResult struct {
	Name     string   `json:"name"`
	Argv     []string `json:"argv"`
	ExitCode int      `json:"exit_code"`
	Seconds  *float64 `json:"seconds,omitempty"`
	Log      string   `json:"log"`
}

func (r taskRun) setup(ctx context.Context, attempt string) error {
	if r.saved["setup_completed"] == true {
		return nil
	}
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return err
	}
	if _, err := r.runCommands(ctx, worktree, attempt, "setup", r.config.Setup); err != nil {
		return err
	}
	r.saved["setup_completed"] = true
	return r.saved.Save(r.statePath)
}

func (r taskRun) runCommands(ctx context.Context, worktree, dir, stage string, commands []inputs.Command) ([]commandResult, error) {
	evidence := make([]commandResult, 0, len(commands))
	for i, command := range commands {
		event := progress.Event{Kind: "check", Stage: stage, Status: "started", Message: "  " + stage + ": " + command.Name,
			Details: map[string]any{"name": command.Name, "iteration": i + 1}}
		progress.Emit(ctx, event)
		log := filepath.Join(dir, fmt.Sprintf("%s-%d.log", stage, i+1))
		started := time.Now()
		timeout := time.Duration(min(command.TimeoutSeconds, math.MaxInt64/int64(time.Second))) * time.Second
		code, err := r.repo.Runner.Execute(ctx, processes.Command{Args: command.Argv, Dir: worktree, Env: r.repo.Env},
			processes.Logs{Stdout: log, Timeout: timeout})
		event.Message = ""
		event.Details = map[string]any{"name": command.Name}
		switch {
		case errors.Is(err, context.Canceled):
			event.Status = "interrupted"
			progress.Emit(ctx, event)
			return nil, err
		case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
			code = 124
		case err != nil:
			event.Status = "failed"
			progress.Emit(ctx, event)
			return nil, err
		}
		seconds := math.RoundToEven(time.Since(started).Seconds()*100) / 100
		evidence = append(evidence, commandResult{command.Name, command.Argv, code, &seconds, log})
		if err := storage.WriteJSON(filepath.Join(dir, stage+".json"), evidence); err != nil {
			return nil, err
		}
		event.Status = "passed"
		if code != 0 {
			event.Status = "failed"
		}
		event.Details = map[string]any{"name": command.Name, "argv": command.Argv, "exit_code": code, "seconds": seconds, "log": log}
		progress.Emit(ctx, event)
		if code != 0 {
			return evidence, &commandFailure{fmt.Sprintf("%s: код %d. Лог: %s", command.Name, code, log)}
		}
	}
	return evidence, nil
}

// commandFailure indicates a completed command with a nonzero exit status.
type commandFailure struct{ message string }

func (err *commandFailure) Error() string { return err.message }
