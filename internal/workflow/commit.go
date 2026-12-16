package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

var jiraIssuePrefix = regexp.MustCompile(`^([A-Z][A-Z0-9]*-[1-9][0-9]*)(?:-|$)`)

func (r taskRun) commitMessage(ctx context.Context, attempt, tree string) (string, error) {
	return progress.Step(ctx, "Подготовка сообщения коммита", func(ctx context.Context) (string, error) {
		issue := r.card.Issue
		if match := jiraIssuePrefix.FindStringSubmatch(issue); match != nil {
			issue = match[1]
		}
		base, _ := r.saved["cycle_base_sha"].(string)
		if r.saved["commit_message_tree"] == tree && r.saved["commit_message_issue"] == issue && r.saved["commit_message_base"] == base {
			message, _ := r.saved["commit_message"].(string)
			subject, ok := strings.CutPrefix(message, issue+" ")
			if !ok {
				return "", errors.New("Повреждено сохранённое сообщение коммита.")
			}
			return message, codex.ValidateCommitSubject(subject)
		}
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		if _, err := processes.LookPath(r.config.CodexBin, cwd, r.repo.Env); err != nil {
			return "", fmt.Errorf("Команда не найдена: %s", r.config.CodexBin)
		}
		worktree, err := r.repo.AssertWorktree(ctx, r.saved)
		if err != nil {
			return "", err
		}
		dir := filepath.Join(attempt, fmt.Sprintf("commit-message-%d", time.Now().UnixNano()))
		if err := os.Mkdir(dir, 0777); err != nil {
			return "", err
		}
		diff, err := r.repo.CaptureGit(ctx, worktree, false, "diff", "--cached", "--binary", "--no-renames", base)
		if err != nil {
			return "", err
		}
		if err := storage.WriteText(filepath.Join(dir, "checked.diff"), diff.Stdout); err != nil {
			return "", err
		}
		result, launchErr := r.agent.Launch(ctx, r.config, r.saved, codex.Request{
			Stage: "commit_message", Directory: dir, Title: r.card.Title,
		})
		if err := r.repo.AssertUnchangedChecks(context.WithoutCancel(ctx), r.saved, tree, ""); err != nil {
			return "", err
		}
		if launchErr != nil {
			return "", launchErr
		}
		message := fmt.Sprintf("%s %s", issue, result["subject"])
		r.saved["commit_message"], r.saved["commit_message_tree"] = message, tree
		r.saved["commit_message_issue"], r.saved["commit_message_base"] = issue, base
		return message, r.saved.Save(r.statePath)
	})
}

func (r taskRun) commitChanges(ctx context.Context, worktree, message, log string) error {
	_, err := progress.Step(ctx, "Git commit", func(ctx context.Context) (int, error) {
		hooks, err := r.repo.CaptureGit(ctx, worktree, true, "config", "--path", "--get", "core.hooksPath")
		if err != nil {
			return 0, err
		}
		if hooks.ExitCode != 0 && hooks.ExitCode != 1 {
			return 0, errors.New("Не удалось прочитать core.hooksPath перед коммитом.")
		}
		argv := []string{"git"}
		if configured := strings.TrimSpace(hooks.Stdout); filepath.IsAbs(configured) {
			path, err := storage.ResolvePath(configured, worktree)
			if err != nil {
				return 0, err
			}
			repoHooks, err := storage.ResolvePath(filepath.Join(r.config.Repo, "githooks"), r.config.Repo)
			if err != nil {
				return 0, err
			}
			if path == repoHooks {
				localHooks := filepath.Join(worktree, "githooks")
				if info, err := os.Stat(localHooks); err != nil || !info.IsDir() {
					return 0, fmt.Errorf("В worktree отсутствует директория Git hooks: %s", localHooks)
				}
				argv = append(argv, "-c", "core.hooksPath="+localHooks)
			}
		}
		argv = append(argv, "commit", "-m", message)
		progress.Emit(ctx, progress.Event{Message: "Git commit. Журнал: " + log})
		code, err := r.repo.Runner.Execute(ctx, processes.Command{Args: argv, Dir: worktree, Env: r.repo.Env},
			processes.Logs{Stdout: log, Timeout: 120 * time.Second})
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return code, fmt.Errorf("Git commit превысил таймаут 120 с. Журнал: %s", log)
		}
		if err != nil {
			return code, err
		}
		if code != 0 {
			return code, fmt.Errorf("Команда git commit завершилась с кодом %d. Журнал: %s", code, log)
		}
		return code, nil
	})
	return err
}
