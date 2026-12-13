package branchreview

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
)

// Preserve the full stdout for the binary patch, including trailing newlines.
func (r *review) capture(ctx context.Context, allowFailure bool, args ...string) (processes.Result, error) {
	return r.git.Runner.Capture(ctx, processes.Command{
		Args: append([]string{"git"}, args...), Dir: r.cfg.Repo, Env: r.git.Env,
	}, allowFailure)
}

func (r *review) write(ctx context.Context, name string, action func(context.Context) error) error {
	_, err := progress.Step(ctx, name, func(ctx context.Context) (bool, error) {
		lock, err := r.git.GitWriteLock(ctx, r.cfg.Repo)
		if err != nil {
			return false, err
		}
		defer lock.Close()
		return true, action(ctx)
	})
	return err
}

func (r *review) fetch(ctx context.Context, branch, base string) (string, string, error) {
	repo := r.cfg.Repo
	err := r.write(ctx, "Получение веток из Git", func(ctx context.Context) error {
		_, err := r.git.Git(ctx, repo, "fetch", "--no-tags", "--no-write-fetch-head", "--refmap=", r.cfg.Remote,
			"+refs/heads/"+branch+":"+r.headRef, "+refs/heads/"+base+":"+r.baseRef)
		return err
	})
	if err != nil {
		return "", "", err
	}
	head, err := r.git.Git(ctx, repo, "rev-parse", r.headRef+"^{commit}")
	if err != nil {
		return "", "", err
	}
	tip, err := r.git.Git(ctx, repo, "rev-parse", r.baseRef+"^{commit}")
	if err != nil {
		return "", "", err
	}
	result, err := r.capture(ctx, true, "merge-base", "--all", head, tip)
	if err != nil {
		return "", "", err
	}
	bases := strings.Fields(result.Stdout)
	if len(bases) != 1 {
		return "", "", errors.New("Нет единственного merge-base между удалёнными ветками.")
	}
	r.saved["head_sha"], r.saved["cycle_base_sha"] = head, head
	r.saved["base_tip_sha"], r.saved["base_sha"] = tip, bases[0]
	return head, bases[0], nil
}

func (r *review) deleteRefs(ctx context.Context) error {
	return r.write(ctx, "Очистка временных ссылок", func(ctx context.Context) error {
		for _, ref := range []string{r.headRef, r.baseRef} {
			if _, err := r.capture(ctx, true, "update-ref", "-d", ref); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *review) createTree(ctx context.Context, head string) error {
	if err := os.MkdirAll(r.cfg.WorktreesRoot, 0777); err != nil {
		return err
	}
	err := r.write(ctx, "Создание worktree", func(ctx context.Context) error {
		_, err := r.git.Git(ctx, r.cfg.Repo, "worktree", "add", "--detach", r.tree, head)
		return err
	})
	if err != nil {
		return err
	}
	status, err := r.git.Git(ctx, r.tree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("Созданный worktree отличается от удалённого commit.")
	}
	return nil
}

func (r *review) cleanupTree(ctx context.Context) error {
	if _, err := os.Stat(r.tree); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	clean, err := r.cleanTree(ctx)
	if err != nil {
		return err
	}
	if !clean {
		r.saved["retained_worktree"] = true
		progress.Emit(ctx, progress.Event{Message: "Сохранён изменённый worktree: " + r.tree})
		return nil
	}
	return r.write(ctx, "Удаление временного worktree", func(ctx context.Context) error {
		_, err := r.git.Git(ctx, r.cfg.Repo, "worktree", "remove", r.tree)
		return err
	})
}

func (r *review) cleanTree(ctx context.Context) (bool, error) {
	head, err := r.git.Git(ctx, r.tree, "rev-parse", "HEAD")
	if err != nil || head != r.saved["head_sha"] {
		return false, err
	}
	branch, err := r.git.Git(ctx, r.tree, "branch", "--show-current")
	if err != nil || branch != "" {
		return false, err
	}
	// Ignored outputs do not invalidate the review, but must not be deleted.
	status, err := r.git.Git(ctx, r.tree, "status", "--porcelain", "--untracked-files=all", "--ignored")
	return status == "", err
}
