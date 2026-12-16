// Package codex runs individual structured Codex sessions. Workflow stages
// decide when to launch them and when to checkpoint the returned result.
package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type Runner interface {
	processes.Runner
	Exchange(context.Context, processes.Command, string, func(io.Reader, io.Writer) error) error
}

type Client struct {
	Runner Runner
	Env    []string
}

type session struct {
	stage, dir, runDir string
	model, effort      string
	command            processes.Command
	logs               processes.Logs
	resultPath         string
	validate           func(object) error
}

type stageSpec struct {
	role, sandbox string
	schema        schema
	validate      func(object) error
}

var stages = map[string]stageSpec{
	"planning":       {"planning", "read-only", planningSchema, validatePlanning},
	"coding":         {"coding", "workspace-write", implementationSchema, validateImplementation},
	"check_fix":      {"coding", "workspace-write", implementationSchema, validateImplementation},
	"review":         {"review", "read-only", reviewSchema, ValidateReview},
	"review_fix":     {"coding", "workspace-write", implementationSchema, validateImplementation},
	"commit_message": {"text", "read-only", commitSchema, validateCommit},
}

func runDirectory(dir string) (string, error) {
	for !strings.HasPrefix(filepath.Base(dir), "attempt-") {
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("Каталог сессии должен находиться внутри attempt-*.")
		}
		dir = parent
	}
	return filepath.Dir(dir), nil
}

// Launch updates the live session ID and usage summary. Even an interrupted
// execution publishes its partial usage and refreshes the reports.
func (c Client) Launch(ctx context.Context, cfg inputs.Config, saved state.Data, request Request) (object, error) {
	worktree, err := progress.Step(ctx, "Подготовка сессии агента", func(ctx context.Context) (string, error) {
		repo := repository.Client{Runner: c.Runner, Env: c.Env}
		return repo.AssertWorktree(ctx, saved)
	})
	if err != nil {
		return nil, err
	}
	dir, stage := request.Directory, request.Stage
	runDir, err := runDirectory(dir)
	if err != nil {
		return nil, err
	}
	prompt, err := request.prompt(cfg, saved, runDir)
	if err != nil {
		return nil, err
	}
	spec := stages[stage]
	profiles, _ := saved["execution_profile"].(object)
	profile, _ := profiles[spec.role].(object)
	model, _ := profile["model"].(string)
	effort, _ := profile["effort"].(string)
	if model == "" || effort == "" {
		return nil, fmt.Errorf("Не сохранён профиль Codex для роли %s.", spec.role)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	schemaPath := filepath.Join(dir, "schema.json")
	resultPath := filepath.Join(dir, "result.json")
	if err := storage.WriteJSON(schemaPath, spec.schema); err != nil {
		return nil, err
	}
	if err := storage.WriteText(filepath.Join(dir, "prompt.md"), prompt); err != nil {
		return nil, err
	}

	args := []string{cfg.CodexBin, "exec", "--model", model, "-c", "model_reasoning_effort=" + effort,
		"--sandbox", spec.sandbox, "--json", "--output-schema", schemaPath, "-o", resultPath}
	group := "coding"
	if spec.sandbox == "read-only" {
		group = "review"
	}
	args = append(args, cfg.StageCodexArgs[group]...)
	command := processes.Command{Args: append(args, "-"), Dir: worktree, Env: c.Env}
	logs := processes.Logs{Stdout: filepath.Join(dir, "events.jsonl"), Stderr: filepath.Join(dir, "codex.stderr.log"),
		Input: &prompt, Timeout: time.Duration(cfg.CodexTimeoutSeconds) * time.Second}
	s := session{
		stage: stage, dir: dir, runDir: runDir, model: model, effort: effort,
		command: command, logs: logs, resultPath: resultPath, validate: spec.validate,
	}
	return s.track(ctx, c, cfg, saved)
}

func (s session) track(ctx context.Context, c Client, cfg inputs.Config, saved state.Data) (object, error) {
	progress.Emit(ctx, progress.Event{Kind: "agent", Stage: s.stage, Status: "started",
		Message: fmt.Sprintf("Codex %s. Журнал: %s", reports.StageLabel(s.stage), s.logs.Stdout),
		Details: object{"directory": s.dir, "model": s.model, "effort": s.effort}})
	record := object{"stage": s.stage, "directory": s.dir, "status": "running", "recovered": false, "started_at": timestamp()}
	usagePath := filepath.Join(s.dir, "usage.json")
	if err := storage.WriteJSON(usagePath, record); err != nil {
		return nil, err
	}

	before, err := c.snapshot(ctx, cfg, s.command.Dir, filepath.Join(s.dir, "limits-before.stderr.log"), "до")
	if err == nil {
		record["limits_before"] = before
		err = storage.WriteJSON(usagePath, record)
	}
	var result object
	if err == nil {
		record["model"], record["effort"], record["cycle_id"] = s.model, s.effort, saved["cycle_id"]
		result, err = s.execute(ctx, c.Runner, record, saved)
	}
	if err != nil {
		err = s.recordFailure(record, err)
	} else {
		record["status"] = result["status"]
	}
	if finishErr := s.finish(ctx, c, cfg, saved, record); finishErr != nil {
		return nil, finishErr
	}
	return result, err
}

func (s session) finish(ctx context.Context, c Client, cfg inputs.Config, saved state.Data, record object) error {
	record["finished_at"] = timestamp()
	// A SIGINT already handled by exec must not cancel its own cleanup.
	if ctx.Err() != nil {
		ctx = context.WithoutCancel(ctx)
	}
	after, err := c.snapshot(ctx, cfg, s.command.Dir, filepath.Join(s.dir, "limits-after.stderr.log"), "после")
	if err != nil {
		err = s.recordFailure(record, err)
		ctx = context.WithoutCancel(ctx)
	} else {
		record["limits_after"] = after
	}
	record["tokens"], record["session_id"] = reports.EventUsage(s.logs.Stdout, record["status"])
	if writeErr := storage.WriteJSON(filepath.Join(s.dir, "usage.json"), record); writeErr != nil {
		return writeErr
	}
	if reportErr := reports.Update(ctx, s.runDir, saved); reportErr != nil {
		return reportErr
	}
	progress.Emit(ctx, progress.Event{Kind: "agent", Stage: s.stage, Status: record["status"].(string),
		Details: object{"directory": s.dir, "session_id": record["session_id"], "tokens": record["tokens"]}})
	return err
}

func (s session) execute(ctx context.Context, runner processes.Runner, record object, saved state.Data) (object, error) {
	step := fmt.Sprintf("%s · модель: %s · глубина: %s", reports.StageLabel(s.stage), s.model, s.effort)
	_, err := progress.Step(ctx, step, func(ctx context.Context) (int, error) {
		code, err := runner.Execute(ctx, s.command, s.logs)
		if err != nil {
			return 0, err
		}
		record["exit_code"] = code
		if code != 0 {
			return code, fmt.Errorf("Codex завершился с кодом %d. См. %s", code, s.logs.Stderr)
		}
		return code, nil
	})
	if err != nil {
		return nil, err
	}
	_, id := reports.EventUsage(s.logs.Stdout, "running")
	if sessionID, _ := id.(string); sessionID != "" {
		history, _ := saved["planning_history"].([]any)
		if s.stage == "coding" && saved["planning_status"] == "planned" && len(history) > 0 {
			last, _ := history[len(history)-1].(object)
			if sessionID == last["session_id"] {
				return nil, errors.New("Planning и coding должны выполняться в разных сессиях Codex.")
			}
		}
		saved["session_id"] = sessionID
	}
	return progress.Step(ctx, "Обработка результата агента", func(ctx context.Context) (object, error) {
		text, err := storage.ReadText(s.resultPath)
		if err != nil {
			return nil, err
		}
		value, err := storage.DecodeJSON[any](text)
		if err != nil {
			return nil, &decodeError{storage.JSONError(text, err)}
		}
		result, _ := value.(object)
		if err := s.validate(result); err != nil {
			return nil, err
		}
		return result, nil
	})
}

type decodeError struct{ error }

type sessionError struct {
	cause   error
	message string
}

func (e *sessionError) Error() string { return e.message }
func (e *sessionError) Unwrap() error { return e.cause }

// FailureDetails uses the reference workflow's status and exception names
// in persisted task and session records.
func FailureDetails(err error) (status, description string) {
	kind := "TaskError"
	status = "failed"
	var syntax *decodeError
	var path *os.PathError
	switch {
	case errors.Is(err, context.Canceled):
		return "interrupted", "KeyboardInterrupt: "
	case errors.Is(err, context.DeadlineExceeded):
		status, kind = "timed_out", "TimeoutExpired"
	case errors.As(err, &syntax):
		kind = "JSONDecodeError"
	case errors.As(err, &path):
		kind = "OSError"
		switch {
		case errors.Is(err, os.ErrNotExist):
			kind = "FileNotFoundError"
		case errors.Is(err, os.ErrPermission):
			kind = "PermissionError"
		}
	}
	return status, kind + ": " + storage.FormatPathError(err).Error()
}

// The CLI displays the message, while callers can still inspect the cause.
func (s session) recordFailure(record object, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		parts := make([]string, len(s.command.Args))
		for i, arg := range s.command.Args {
			parts[i] = repr(arg)
		}
		err = &sessionError{err, fmt.Sprintf("Command '[%s]' timed out after %d seconds", strings.Join(parts, ", "), s.logs.Timeout/time.Second)}
	}
	err = storage.FormatPathError(err)
	record["status"], record["error"] = FailureDetails(err)
	return err
}
