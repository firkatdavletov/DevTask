// Package repository manages task worktrees and their Git invariants.
package repository

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type Client struct {
	Runner processes.Runner
	Env    []string
}

func (c Client) capture(ctx context.Context, dir string, allowFailure bool, args ...string) (processes.Result, error) {
	return c.Runner.Capture(ctx, processes.Command{Args: args, Dir: dir, Env: c.Env}, allowFailure)
}

func (c Client) Git(ctx context.Context, dir string, args ...string) (string, error) {
	result, err := c.CaptureGit(ctx, dir, false, args...)
	return strings.TrimSpace(result.Stdout), err
}

// CaptureGit preserves both output streams and trailing newlines for artifacts.
func (c Client) CaptureGit(ctx context.Context, dir string, allowFailure bool, args ...string) (processes.Result, error) {
	return c.capture(ctx, dir, allowFailure, append([]string{"git"}, args...)...)
}

func (c Client) gitPath(ctx context.Context, dir string, args ...string) (string, error) {
	path, err := c.Git(ctx, dir, append([]string{"rev-parse"}, args...)...)
	if err != nil {
		return "", err
	}
	return storage.ResolvePath(path, dir)
}

var scpRemote = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+)$`)

// Never include a URL or parser error in diagnostics: it may contain credentials.
func remoteIdentity(raw string) (string, error) {
	var host, path string
	if strings.Contains(raw, "://") {
		if parsed, err := url.Parse(raw); err == nil {
			host = parsed.Hostname()
			// URL.Path decodes escapes, whereas Python's urlsplit preserves them.
			path = parsed.EscapedPath()
		}
	} else {
		match := scpRemote.FindStringSubmatch(raw)
		if match == nil {
			return "", errors.New("remote должен указывать на GitHub через SSH или HTTPS.")
		}
		host, path = match[1], match[2]
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || strings.Count(path, "/") != 1 {
		return "", errors.New("Не удалось определить GitHub-репозиторий remote.")
	}
	return strings.ToLower(host + "/" + path), nil
}

func (c Client) AssertRemote(ctx context.Context, cfg inputs.Config) error {
	_, err := progress.Step(ctx, "Проверка Git remote", func(ctx context.Context) (bool, error) {
		fetch, err := c.Git(ctx, cfg.Repo, "remote", "get-url", "--all", cfg.Remote)
		if err != nil {
			return false, err
		}
		push, err := c.Git(ctx, cfg.Repo, "remote", "get-url", "--push", "--all", cfg.Remote)
		if err != nil {
			return false, err
		}
		mismatch := errors.New("github_repo не совпадает с одним из fetch/push URL Git remote.")
		if fetch == "" || push == "" {
			return false, mismatch
		}
		for _, raw := range strings.Split(fetch+"\n"+push, "\n") {
			id, err := remoteIdentity(raw)
			if err != nil {
				return false, err
			}
			if id != strings.ToLower(cfg.GitHubRepo) {
				return false, mismatch
			}
		}
		return true, nil
	})
	return err
}

func (c Client) remoteBranch(ctx context.Context, cfg inputs.Config, branch string) (string, error) {
	return c.Git(ctx, cfg.Repo, "ls-remote", "--heads", cfg.Remote, "refs/heads/"+branch)
}

func (c Client) AssertPublishedRemote(ctx context.Context, cfg inputs.Config, saved state.Data) error {
	branch, _ := saved["branch"].(string)
	out, err := c.remoteBranch(ctx, cfg, branch)
	if err != nil {
		return err
	}
	fields := strings.Fields(out)
	if len(fields) == 0 || (fields[0] != saved["last_published_sha"] && fields[0] != saved["commit_sha"]) {
		return errors.New("Удалённая ветка изменилась или отсутствует. Проверьте историю вручную.")
	}
	return nil
}
