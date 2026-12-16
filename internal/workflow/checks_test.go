package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type checkRunner struct {
	processes.Runner
	execute func(processes.Command, processes.Logs) (int, error)
}

func (r checkRunner) Execute(_ context.Context, command processes.Command, logs processes.Logs) (int, error) {
	return r.execute(command, logs)
}

func TestRunCommandsPersistsEvidenceBeforeStoppingAtTimeout(t *testing.T) {
	worktree, dir := t.TempDir(), t.TempDir()
	commands := []inputs.Command{
		{Name: "first", Argv: []string{"check", "first"}, TimeoutSeconds: 3},
		{Name: "second", Argv: []string{"check", "second"}, TimeoutSeconds: 2},
		{Name: "third", Argv: []string{"check", "third"}, TimeoutSeconds: 1},
	}
	env := []string{"CHECK_ENV=test"}
	runner := checkRunner{execute: func(command processes.Command, logs processes.Logs) (int, error) {
		if command.Dir != worktree || !reflect.DeepEqual(command.Env, env) || logs.Stderr != "" {
			t.Fatalf("unexpected command or logs: %+v, %+v", command, logs)
		}
		switch command.Args[1] {
		case "first":
			if logs.Stdout != filepath.Join(dir, "check-1.log") || logs.Timeout != 3*time.Second {
				t.Fatalf("first check logs: %+v", logs)
			}
			return 0, nil
		case "second":
			if logs.Stdout != filepath.Join(dir, "check-2.log") || logs.Timeout != 2*time.Second {
				t.Fatalf("second check logs: %+v", logs)
			}
			rows, err := storage.ReadJSON[[]commandResult](filepath.Join(dir, "check.json"))
			if err != nil || len(rows) != 1 || rows[0].Name != "first" || rows[0].ExitCode != 0 {
				t.Fatalf("evidence before second command: %+v, %v", rows, err)
			}
			return 0, context.DeadlineExceeded
		default:
			t.Fatalf("unexpected check: %v", command.Args)
			return 0, nil
		}
	}}
	r := taskRun{repo: repository.Client{Env: env, Runner: runner}}
	var statuses []string
	ctx := progress.WithObserver(t.Context(), "run", func(event progress.Event) {
		statuses = append(statuses, event.Status)
	})
	rows, err := r.runCommands(ctx, worktree, dir, "check", commands)
	var failed *commandFailure
	if !errors.As(err, &failed) || len(rows) != 2 || rows[1].ExitCode != 124 || rows[1].Seconds == nil {
		t.Fatalf("runCommands: %+v, %v", rows, err)
	}
	if !reflect.DeepEqual(statuses, []string{"started", "passed", "started", "failed"}) {
		t.Fatalf("progress: %v", statuses)
	}
	saved, err := storage.ReadJSON[[]commandResult](filepath.Join(dir, "check.json"))
	if err != nil || !reflect.DeepEqual(rows, saved) {
		t.Fatalf("saved evidence does not match: %+v, %v", saved, err)
	}
}

func TestCheckRepairEvidenceSurvivesCheckpoint(t *testing.T) {
	dir := t.TempDir()
	count := int64(2)
	failure := []commandResult{{Name: "git diff --check", Argv: []string{"git", "diff", "--cached", "--check"},
		ExitCode: 2, Log: filepath.Join(dir, "diff-check.log")}}
	path := filepath.Join(dir, "state.json")
	saved := state.Data{"check_fix_attempts": count, "last_check_failure": failure}
	if err := saved.Save(path); err != nil {
		t.Fatal(err)
	}
	saved, err := state.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if restored, err := checkRepairCount(saved["check_fix_attempts"]); err != nil || restored != count {
		t.Fatalf("repair count: %d, %v", restored, err)
	}
	if restored, err := checkFailureEvidence(saved["last_check_failure"]); err != nil || !reflect.DeepEqual(restored, failure) {
		t.Fatalf("repair evidence: %+v, %v", restored, err)
	}
}
