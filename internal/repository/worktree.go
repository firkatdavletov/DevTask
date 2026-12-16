package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	assets "github.com/firkatdavletov/DevTask/dev_task"
	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func cycleBase(saved state.Data) string {
	base, ok := saved["cycle_base_sha"]
	if !ok {
		base = saved["base_sha"]
	}
	sha, _ := base.(string)
	return sha
}

func (c Client) AssertWorktree(ctx context.Context, saved state.Data) (string, error) {
	dir, _ := saved["worktree"].(string)
	info, err := os.Stat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, syscall.ELOOP) {
		return "", err
	}
	if err != nil || !info.IsDir() {
		return "", &SnapshotMismatch{"Сохранённый worktree не найден; восстановите его вручную."}
	}
	root, err := c.Git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if root != dir {
		return "", &SnapshotMismatch{"Некорректный worktree."}
	}
	branch, err := c.Git(ctx, dir, "branch", "--show-current")
	if err != nil {
		return "", err
	}
	expected, ok := saved["worktree_branch"]
	if !ok {
		expected = saved["branch"]
	}
	if branch != expected {
		return "", &SnapshotMismatch{"В worktree изменилась рабочая ветка."}
	}
	head, err := c.Git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	sha, _ := saved["commit_sha"].(string)
	if sha == "" {
		sha = cycleBase(saved)
	}
	if head != sha {
		return "", &SnapshotMismatch{"HEAD изменился вне dev-task. Проверьте историю вручную."}
	}
	return dir, nil
}

// Prepare runs inside the caller's task lock and repository slot. The caller
// creates the run directory before passing its state.json path.
func (c Client) Prepare(ctx context.Context, cfg inputs.Config, card inputs.Card, statePath string) (state.Data, error) {
	return progress.Step(ctx, "Подготовка worktree", func(ctx context.Context) (state.Data, error) {
		if err := c.validateBase(ctx, cfg, card.Base); err != nil {
			return nil, err
		}
		if err := c.AssertRemote(ctx, cfg); err != nil {
			return nil, err
		}
		sha, err := progress.Step(ctx, "Получение изменений из Git", func(ctx context.Context) (string, error) {
			lock, err := c.GitWriteLock(ctx, cfg.Repo)
			if err != nil {
				return "", err
			}
			defer lock.Close()
			if _, err := c.Git(ctx, cfg.Repo, "fetch", "--prune", cfg.Remote); err != nil {
				return "", err
			}
			ref := "refs/remotes/" + cfg.Remote + "/" + card.Base + "^{commit}"
			return c.Git(ctx, cfg.Repo, "rev-parse", "--verify", ref)
		})
		if err != nil {
			return nil, err
		}

		var saved state.Data
		if _, err = os.Stat(statePath); errors.Is(err, os.ErrNotExist) {
			saved, err = c.create(ctx, cfg, card, sha, statePath)
		} else if err == nil {
			saved, err = c.restore(ctx, cfg, card, statePath)
		}
		if err != nil {
			return nil, err
		}
		return progress.Step(ctx, "Копирование локальных файлов", func(ctx context.Context) (state.Data, error) {
			// Missing flags in legacy checkpoints must not overwrite local edits.
			if saved["local_files_copied"] == false {
				dir, _ := saved["worktree"].(string)
				if err := c.copyLocal(ctx, cfg.Repo, dir); err != nil {
					return nil, err
				}
				saved["local_files_copied"] = true
				if err := saved.Save(statePath); err != nil {
					return nil, err
				}
			}
			return saved, nil
		})
	})
}

func (c Client) validateBase(ctx context.Context, cfg inputs.Config, base string) error {
	root, err := c.Git(ctx, cfg.Repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if root != cfg.Repo {
		return errors.New("config.repo должен быть корнем checkout.")
	}
	invalid := errors.New("Некорректная базовая ветка.")
	if strings.HasPrefix(base, "refs/") || strings.HasPrefix(base, cfg.Remote+"/") {
		return invalid
	}
	result, err := c.capture(ctx, cfg.Repo, true, "git", "check-ref-format", "refs/heads/"+base)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return invalid
	}
	return nil
}

func (c Client) restore(ctx context.Context, cfg inputs.Config, card inputs.Card, path string) (state.Data, error) {
	saved, err := state.Load(path)
	if err != nil {
		return nil, err
	}
	for _, field := range []struct{ key, value string }{
		{"repo", cfg.Repo}, {"base", card.Base}, {"issue", card.Issue},
		{"remote", cfg.Remote}, {"github_repo", cfg.GitHubRepo},
	} {
		if saved[field.key] != field.value {
			return nil, fmt.Errorf("Сохранённая задача имеет другое поле %s.", field.key)
		}
	}
	_, err = progress.Step(ctx, "Восстановление worktree", func(ctx context.Context) (string, error) {
		return c.AssertWorktree(ctx, saved)
	})
	return saved, err
}

func (c Client) create(ctx context.Context, cfg inputs.Config, card inputs.Card, sha, path string) (state.Data, error) {
	branch := "feature/" + card.Issue
	dir := storage.TaskDir(cfg.WorktreesRoot, cfg.Repo, card.Issue)
	if _, err := os.Stat(dir); err == nil {
		return nil, errors.New("Каталог worktree уже существует без state.json. Проверьте его вручную.")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	local, err := c.capture(ctx, cfg.Repo, true, "git", "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return nil, err
	}
	if local.ExitCode == 0 {
		return nil, errors.New("Локальная ветка уже существует без состояния dev-task.")
	}
	remote, err := c.remoteBranch(ctx, cfg, branch)
	if err != nil {
		return nil, err
	}
	if remote != "" {
		return nil, errors.New("Ветка уже существует на remote. Автоматический перехват отключён.")
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0777); err != nil {
		return nil, err
	}
	_, err = progress.Step(ctx, "Создание worktree", func(ctx context.Context) (string, error) {
		lock, err := c.GitWriteLock(ctx, cfg.Repo)
		if err != nil {
			return "", err
		}
		defer lock.Close()
		return c.Git(ctx, cfg.Repo, "worktree", "add", "-b", branch, dir, sha)
	})
	if err != nil {
		return nil, err
	}
	// Checkpoint first so a failed copy can retry without recreating the branch.
	saved := state.Data{
		"issue": card.Issue, "repo": cfg.Repo, "remote": cfg.Remote, "github_repo": cfg.GitHubRepo,
		"base": card.Base, "base_sha": sha, "branch": branch, "worktree": dir,
		"phase": "prepared", "local_files_copied": false,
	}
	return saved, saved.Save(path)
}

func (c Client) copyLocal(ctx context.Context, repo, worktree string) error {
	dir, err := os.MkdirTemp("", "dev-task-copy-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, "copy-worktree-local.sh")
	if err := os.WriteFile(script, []byte(assets.CopyWorktreeLocal), 0600); err != nil {
		return err
	}
	_, err = c.capture(ctx, repo, false, "bash", script, repo, worktree)
	return err
}
