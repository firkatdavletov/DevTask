package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/codex"
	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

const hookChangedSnapshot = "Git hook изменил проверенный снимок. Публикация остановлена."

func (r taskRun) publish(ctx context.Context) error {
	_, err := progress.Step(ctx, "Публикация", func(ctx context.Context) (bool, error) {
		err := r.publishCheckedTree(ctx)
		return err == nil, err
	})
	return err
}

func (r taskRun) publishCheckedTree(ctx context.Context) error {
	worktree, err := r.repo.AssertWorktree(ctx, r.saved)
	if err != nil {
		return err
	}
	if err := r.repo.AssertRemote(ctx, r.config); err != nil {
		return err
	}
	if err := requirePlan(r.saved); err != nil {
		return err
	}
	tree, _ := r.saved["checked_tree"].(string)
	if tree == "" || r.saved["pending_review_fix"] == true || r.saved["reviewed_tree"] != tree {
		return errors.New("Нет актуального review проверенного кода. Выполните run до публикации.")
	}
	if reason, _ := r.saved["review_skip_reason"].(string); reason == "" {
		review, _ := r.saved["review_result"].(map[string]any)
		if review["status"] != "reviewed" || codex.ValidateReview(review) != nil || len(codex.BlockingFindings(review)) > 0 {
			return errors.New("Есть незакрытые P0/P1/P2 или review не завершено. Выполните run.")
		}
	}
	if err := r.repo.AssertCheckedTree(ctx, worktree, tree,
		"Index изменился после проверок.", "Файлы изменились после проверок."); err != nil {
		return err
	}

	pr, err := progress.Step(ctx, "Поиск Draft PR", r.findPR)
	if err != nil {
		return err
	}
	commit, _ := r.saved["commit_sha"].(string)
	continuation := r.saved["continuation"] == true
	if continuation {
		if pr == nil {
			return errors.New("Сохранённый PR не найден; создание нового PR отключено.")
		}
		if err := r.repo.AssertPublishedRemote(ctx, r.config, r.saved); err != nil {
			return err
		}
		if commit == "" {
			base, _ := r.saved["cycle_base_sha"].(string)
			baseTree, err := r.repo.Git(ctx, worktree, "rev-parse", base+"^{tree}")
			if err != nil {
				return err
			}
			if tree == baseTree {
				r.saved["phase"], r.saved["commit_sha"], r.saved["cycle_outcome"] = "published", base, "no_changes"
				delete(r.saved, "last_staged_tree")
				if err := r.saved.Save(r.statePath); err != nil {
					return err
				}
				progress.Emit(ctx, progress.Event{Message: fmt.Sprintf("Изменений нет. Draft PR: %s", pr["url"])})
				return nil
			}
		}
	}
	result, _ := r.saved["result"].(map[string]any)
	checks, _ := r.saved["checks"].([]commandResult)
	bodyPath := filepath.Join(r.dir, "pr-body.md")
	if err := storage.WriteText(bodyPath, prBody(r.card, result, checks)); err != nil {
		return err
	}
	if commit == "" {
		attempt, _ := r.saved["last_attempt"].(string)
		message, err := r.commitMessage(ctx, attempt, tree)
		if err != nil {
			return err
		}
		progress.Emit(ctx, progress.Event{Message: "Сообщение коммита: " + message})
		if err := r.commitChanges(ctx, worktree, message, filepath.Join(attempt, "commit.log")); err != nil {
			return err
		}
		// Once Git reports success, save the commit even if cancellation comes next.
		commit, err = r.repo.Git(context.WithoutCancel(ctx), worktree, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		r.saved["commit_sha"], r.saved["phase"] = commit, "committed"
		if err := r.saved.Save(r.statePath); err != nil {
			return err
		}
	}

	commitTree, err := r.repo.Git(ctx, worktree, "rev-parse", commit+"^{tree}")
	if err != nil {
		return err
	}
	// Retain the original checked tree across retries of a hook-modified commit,
	// including cycles where a fresh check automatically marks review as skipped.
	if original, _ := r.saved["commit_message_tree"].(string); commitTree != tree || (original != "" && commitTree != original) {
		return errors.New(hookChangedSnapshot)
	}
	status, err := r.repo.Git(ctx, worktree, "status", "--porcelain")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New(hookChangedSnapshot)
	}
	if continuation {
		if err := r.requireSavedPR(ctx); err != nil {
			return err
		}
	}
	base, _ := r.saved["base"].(string)
	branch, _ := r.saved["branch"].(string)
	_, err = progress.Step(ctx, "Отправка ветки в Git", func(ctx context.Context) (bool, error) {
		lock, err := r.repo.GitWriteLock(ctx, worktree)
		if err != nil {
			return false, err
		}
		defer lock.Close()
		if _, err := r.repo.AssertWorktree(ctx, r.saved); err != nil {
			return false, err
		}
		if err := r.repo.AssertPushRemote(ctx, worktree, r.config); err != nil {
			return false, err
		}
		ref := "refs/heads/" + branch
		args := []string{"push"}
		if continuation {
			expected, err := r.repo.PublishedRemoteTip(ctx, r.config, r.saved)
			if err != nil {
				return false, err
			}
			// A lease checks the remote ref but can allow a non-fast-forward.
			result, err := r.repo.CaptureGit(ctx, worktree, true, "merge-base", "--is-ancestor", "--", expected, commit)
			if err != nil {
				return false, err
			}
			if result.ExitCode != 0 {
				return false, errors.New("Коммит не продолжает удалённую ветку. Проверьте историю вручную.")
			}
			args = append(args, "--force-with-lease="+ref+":"+expected)
		}
		// Use revision syntax so Git resolves the SHA even if a ref has the same name.
		if _, err := r.repo.Git(ctx, worktree, append(args, r.config.Remote, commit+"^{commit}:"+ref)...); err != nil {
			return false, err
		}
		// Git only sets the upstream during push -u when the source is a branch.
		if _, err := r.repo.Git(ctx, worktree, "config", "--local", "branch."+branch+".remote", r.config.Remote); err != nil {
			return false, err
		}
		_, err = r.repo.Git(ctx, worktree, "config", "--local", "--replace-all", "branch."+branch+".merge", ref)
		return err == nil, err
	})
	if err != nil {
		return err
	}
	if pr == nil {
		_, err := progress.Step(ctx, "Создание Draft PR", func(ctx context.Context) (string, error) {
			return r.github(ctx, worktree, "pr", "create", "--draft", "--base", base, "--head", branch,
				"--title", r.card.Issue+": "+r.card.Title, "--body-file", bodyPath)
		})
		if err != nil {
			return err
		}
		pr, err = r.findPR(ctx)
		if err != nil {
			return err
		}
		if pr == nil {
			return errors.New("PR создан, но не найден повторным запросом. Повторите publish.")
		}
	}
	r.saved["phase"], r.saved["pr"] = "published", pr
	r.saved["last_published_sha"], r.saved["cycle_outcome"] = commit, "published"
	delete(r.saved, "last_staged_tree")
	if err := r.saved.Save(r.statePath); err != nil {
		return err
	}
	progress.Emit(ctx, progress.Event{Message: fmt.Sprintf("Draft PR: %s", pr["url"])})
	return nil
}

func prBody(card inputs.Card, result map[string]any, checks []commandResult) string {
	jira := card.Jira
	if jira == "" {
		jira = card.Issue
	}
	var body strings.Builder
	fmt.Fprintf(&body, "Задача: %s\n\n%s\n\nПроверки:\n", jira, result["summary"])
	for _, check := range checks {
		fmt.Fprintf(&body, "- ✓ %s: `%s`\n", check.Name, storage.JSONStringList(check.Argv))
	}
	body.WriteString("\nПроверить вручную:\n")
	manual, _ := result["manual_checks"].([]any)
	if len(manual) == 0 {
		body.WriteString("- Проверить критерии приёмки задачи.\n")
	}
	for _, item := range manual {
		fmt.Fprintf(&body, "- %s\n", item)
	}
	if limits, _ := result["verification_limits"].([]any); len(limits) > 0 {
		body.WriteString("\nОграничения проверок агента:\n")
		for _, item := range limits {
			fmt.Fprintf(&body, "- %s\n", item)
		}
	}
	body.WriteString("\nРеализация подготовлена с помощью Codex. PR оставлен в Draft для проверки разработчиком.\n")
	return body.String()
}
