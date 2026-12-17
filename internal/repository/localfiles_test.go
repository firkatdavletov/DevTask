package repository

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/processes"
)

func TestCopyLocalFiles(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "main repo")
	tree := filepath.Join(root, "task worktree")
	client := Client{Runner: processes.Local{}}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) {
		t.Helper()
		if _, err := client.Git(t.Context(), root, args...); err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
	}
	write := func(dir, relative, value string, mode os.FileMode) {
		t.Helper()
		path := filepath.Join(dir, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
	}

	git("init", repo)
	write(repo, ".agents/skills/tracked/SKILL.md", "tracked", 0600)
	git("-C", repo, "add", ".")
	git("-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "Initial")
	git("-C", repo, "worktree", "add", "--detach", tree)
	git("-C", repo, "rm", "--cached", ".agents/skills/tracked/SKILL.md")

	write(repo, ".git/info/exclude", "/.agents/skills/personal skill/\n/.agents/skills/tracked/\n/.agents/skills/incomplete/\n", 0600)
	write(repo, ".gitignore", "/.agents/skills/conflict/\n", 0600)
	write(repo, ".codex/config.toml", "# local settings\n", 0600)
	write(repo, ".agents/skills/personal skill/SKILL.md", "personal", 0600)
	write(repo, ".agents/skills/personal skill/.hidden/helper", "executable", 0700)
	write(repo, ".agents/skills/tracked/SKILL.md", "replacement", 0600)
	write(repo, ".agents/skills/conflict/SKILL.md", "source", 0600)
	write(tree, ".agents/skills/conflict/SKILL.md", "target", 0600)
	write(repo, ".agents/skills/incomplete/other", "no skill file", 0600)
	write(repo, ".agents/skills/not ignored/SKILL.md", "untracked", 0600)

	if err := client.copyLocal(t.Context(), repo, tree); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		".codex/config.toml":                           "# local settings\n",
		".agents/skills/personal skill/SKILL.md":       "personal",
		".agents/skills/personal skill/.hidden/helper": "executable",
		".agents/skills/tracked/SKILL.md":              "tracked",
		".agents/skills/conflict/SKILL.md":             "target",
	} {
		got, err := os.ReadFile(filepath.Join(tree, path))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", path, got, err, want)
		}
	}
	for _, name := range []string{"not ignored", "incomplete"} {
		if _, err := os.Stat(filepath.Join(tree, ".agents", "skills", name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected copy of %s: %v", name, err)
		}
	}
	helper := filepath.Join(tree, ".agents/skills/personal skill/.hidden/helper")
	if info, err := os.Stat(helper); err != nil || info.Mode().Perm()&0100 == 0 {
		t.Errorf("helper is missing or no longer executable: %v", err)
	}
}
