// Test driver for the Python/Go storage and state differential tests.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func main() {
	action, root := os.Args[1], os.Args[2]
	if err := run(action, root, os.Args[3:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(action, root string, flags []string) error {
	repo, err := storage.ResolvePath("repo-link", root)
	if err != nil {
		return err
	}
	runDir := storage.TaskDir(filepath.Join(root, "runs"), repo, "DEMO-1")
	if action == "storage" {
		resolved, err := storage.ResolvePath("repo-link/../missing/child", root)
		if err != nil {
			return err
		}
		homePath, err := storage.ResolvePath("~/missing/check", root)
		if err != nil {
			return err
		}
		cardPath := filepath.Join(runDir, "task.md")
		fileDigest, err := storage.FileDigest(cardPath)
		if err != nil {
			return err
		}
		text, err := storage.ReadText(cardPath)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{
			"repo": repo, "repo_key": storage.RepoKey(repo), "run_dir": runDir,
			"resolved": resolved, "home_path": homePath, "file_digest": fileDigest,
			"text_digest": storage.TextDigest(text),
		})
	}
	path := filepath.Join(runDir, "state.json")
	data, err := state.Load(path)
	if err != nil {
		return err
	}
	if err := data.Migrate(); err != nil {
		return err
	}
	switch action {
	case "configure":
		if err := configure(data, root, repo, runDir, flags); err != nil {
			return err
		}
	case "archive":
		if err := data.ArchiveCycle(runDir); err != nil {
			return err
		}
	}
	return data.Save(path)
}

func configure(data state.Data, root, repo, runDir string, flags []string) error {
	doc, err := inputs.ReadConfig(inputs.Project{Root: repo, ConfigPath: filepath.Join(root, "config.json")}, nil)
	if err != nil {
		return err
	}
	config, err := doc.Validate(false)
	if err != nil {
		return err
	}
	card, err := inputs.ReadCard(filepath.Join(root, "new-task.md"))
	if err != nil {
		return err
	}
	profile, err := config.ResolveProfile(card)
	if err != nil {
		return err
	}
	legacy, err := config.LegacyTextProfile()
	if err != nil {
		return err
	}
	if err := data.ConfigureCycle(runDir, state.CycleOptions{
		Profile: profile, Setup: config.Setup, LegacyText: &legacy,
		Rerun: slices.Contains(flags, "--rerun"), SkipPlanning: slices.Contains(flags, "--skip-planning"),
		SkipReview: slices.Contains(flags, "--skip-review"),
	}); err != nil {
		return err
	}
	return data.Migrate()
}
