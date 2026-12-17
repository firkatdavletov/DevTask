package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (c Client) copyLocal(ctx context.Context, repo, worktree string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	const configPath = ".codex/config.toml"
	if source := filepath.Join(repo, configPath); storage.IsFile(source) {
		target := filepath.Join(worktree, configPath)
		if err := os.MkdirAll(filepath.Dir(target), 0777); err != nil {
			return err
		}
		if _, err := c.capture(ctx, repo, false, "cp", source, target); err != nil {
			return err
		}
	}

	const skillsDir = ".agents/skills"
	entries, err := os.ReadDir(filepath.Join(repo, skillsDir))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		relative := filepath.Join(skillsDir, entry.Name())
		source, target := filepath.Join(repo, relative), filepath.Join(worktree, relative)
		skill := filepath.Join(relative, "SKILL.md")
		if !storage.IsFile(filepath.Join(repo, skill)) {
			continue
		}
		ignored, err := c.skillIgnored(ctx, repo, repo, skill)
		if err != nil {
			return err
		}
		if !ignored {
			continue
		}
		if _, err := os.Stat(target); err == nil {
			ignored, err := c.skillIgnored(ctx, repo, worktree, skill)
			if err != nil {
				return err
			}
			if !ignored {
				continue
			}
		}
		if err := os.MkdirAll(target, 0777); err != nil {
			return err
		}
		if _, err := c.capture(ctx, repo, false, "rsync", "-a", source+"/", target+"/"); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (c Client) skillIgnored(ctx context.Context, repo, checkout, path string) (bool, error) {
	result, err := c.capture(ctx, repo, true, "git", "-C", checkout, "check-ignore", "-q", path)
	return result.ExitCode == 0, err
}
