package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

const MaxParallelRuns = 3

// All checkouts of a repository, including detached worktrees, share locks.
func (c Client) lockDir(ctx context.Context, repo string) (string, error) {
	common, err := c.gitPath(ctx, repo, "--git-common-dir")
	if err != nil {
		return "", err
	}
	dir := filepath.Join(common, "dev-task-locks")
	return dir, os.MkdirAll(dir, 0777)
}

// LockRun checks the issue first, even when all slots are occupied. Defer
// the returned release function for the duration of run or publish.
func (c Client) LockRun(ctx context.Context, repo, issue string) (release func(), err error) {
	task, err := c.TaskLock(ctx, repo, issue)
	if err != nil {
		return nil, err
	}
	slot, err := c.RepositorySlot(ctx, repo)
	if err != nil {
		task.Close()
		return nil, err
	}
	return func() {
		slot.Close()
		task.Close()
	}, nil
}

func (c Client) TaskLock(ctx context.Context, repo, issue string) (*os.File, error) {
	dir, err := c.lockDir(ctx, repo)
	if err != nil {
		return nil, err
	}
	// Valid issue identifiers are ASCII, so lowercasing is Python casefold.
	key := storage.TextDigest(strings.ToLower(issue))
	lock, err := storage.LockFile(ctx, filepath.Join(dir, "task-"+key+".lock"), false)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("Задача %s уже выполняется в этом репозитории.", issue)
	}
	return lock, err
}

func (c Client) RepositorySlot(ctx context.Context, repo string) (*os.File, error) {
	dir, err := c.lockDir(ctx, repo)
	if err != nil {
		return nil, err
	}
	for i := 1; i <= MaxParallelRuns; i++ {
		path := filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i))
		lock, err := storage.LockFile(ctx, path, false)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return lock, err
		}
	}
	return nil, fmt.Errorf("В этом репозитории заняты все %d слота DevTask. Повторите запуск после завершения одного из процессов.", MaxParallelRuns)
}

// GitWriteLock waits for the shared Git writer. Close it after the mutation.
func (c Client) GitWriteLock(ctx context.Context, repo string) (*os.File, error) {
	dir, err := c.lockDir(ctx, repo)
	if err != nil {
		return nil, err
	}
	return storage.LockFile(ctx, filepath.Join(dir, "git-write.lock"), true)
}
