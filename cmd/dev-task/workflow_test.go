package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func TestLocalRunAndResumePublication(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	remote := filepath.Join(root, "remote.git")
	bin := filepath.Join(root, "bin")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("FIXTURE_GIT", realGit)
	t.Setenv("FIXTURE_ROOT", root)

	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), realGit, args...)
		cmd.Dir = root
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(path, contents string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "--bare", remote)
	git("init", "-b", "develop", repo)
	git("-C", repo, "config", "user.name", "Test")
	git("-C", repo, "config", "user.email", "test@example.invalid")
	write(filepath.Join(repo, "tracked.txt"), "base\n", 0600)
	git("-C", repo, "add", "tracked.txt")
	git("-C", repo, "commit", "-m", "Initial")
	git("-C", repo, "remote", "add", "origin", remote)
	git("-C", repo, "push", "origin", "develop")

	write(filepath.Join(bin, "git"), `#!/bin/sh
if [ "${1:-}" = remote ] && [ "${2:-}" = get-url ]; then
    printf '%s\n' 'git@github.test:team/app.git'
else
    exec "$FIXTURE_GIT" "$@"
fi
`, 0700)
	write(filepath.Join(bin, "codex"), `#!/bin/sh
set -eu
[ "$1" != app-server ] || exit 0
while [ "$1" != -o ]; do shift; done
cat >/dev/null
case "$2" in
    */planning-*/result.json)
        result='{"status":"planned","summary":"Plan","plan":"Edit tracked.txt","blockers":[]}' ;;
    */review-*/result.json)
        result='{"status":"reviewed","summary":"Reviewed","findings":[],"blockers":[]}' ;;
    */commit-message-*/result.json)
        result='{"status":"generated","subject":"Обновил тестовый файл"}' ;;
    */attempt-*/result.json)
        printf '%s\n' 'fixture edit' > tracked.txt
        result='{"status":"implemented","summary":"Edited","manual_checks":[],"verification_limits":[],"blockers":[]}' ;;
    *) exit 1 ;;
esac
printf '%s\n' "$result" > "$2"
`, 0700)
	write(filepath.Join(bin, "gh"), `#!/bin/sh
set -eu
[ "$1" = pr ]
case "$2" in
    create)
        [ ! -e "$FIXTURE_ROOT/pr.json" ]
        printf '%s\n' '[{"number":42,"url":"https://github.test/team/app/pull/42","baseRefName":"develop","headRefName":"feature/DEMO-1","state":"OPEN","isDraft":true,"isCrossRepository":false}]' > "$FIXTURE_ROOT/pr.json"
        exit 7 ;;
    list)
        if [ -e "$FIXTURE_ROOT/pr.json" ]; then
            cat "$FIXTURE_ROOT/pr.json"
        else
            printf '[]\n'
        fi ;;
    *) exit 1 ;;
esac
`, 0700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	config := filepath.Join(root, "config.json")
	card := filepath.Join(root, "task.md")
	write(config, `{
  "github_repo": "github.test/team/app",
  "worktrees_root": "worktrees",
  "runs_root": "runs",
  "checks": [{"name": "Check edit", "argv": ["grep", "-qx", "fixture edit", "tracked.txt"]}]
}
`, 0600)
	write(card, "---\nissue: DEMO-1\nbase: develop\ntitle: Fixture\ncomplexity: medium\n---\nEdit tracked.txt.\n", 0600)
	invoke := func(want int, command, target string, flags ...string) string {
		t.Helper()
		args := append([]string{command, target, "--project", repo, "--config", config}, flags...)
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), args, &stdout, &stderr); code != want || (want == 0 && stderr.Len() > 0) {
			t.Fatalf("%q: exit %d, want %d\nstdout: %s\nstderr: %s", args, code, want, &stdout, &stderr)
		}
		return stdout.String()
	}
	runDir := storage.TaskDir(filepath.Join(root, "runs"), repo, "DEMO-1")
	checkpoint := func(phase string) state.Data {
		t.Helper()
		saved, err := state.Load(filepath.Join(runDir, "state.json"))
		if err != nil || saved["phase"] != phase {
			t.Fatalf("checkpoint phase = %v, want %s: %v", saved["phase"], phase, err)
		}
		return saved
	}

	invoke(0, "run", card, "--local-only")
	reviewed := checkpoint("reviewed")
	tree, _ := reviewed["checked_tree"].(string)
	if reviewed["planning_status"] != "planned" || tree == "" || reviewed["reviewed_tree"] != tree {
		t.Fatalf("planning or review result missing: %v", reviewed)
	}
	invoke(1, "publish", card)
	committed := checkpoint("committed")
	invoke(0, "publish", card)
	published := checkpoint("published")
	if commit := git("--git-dir", remote, "rev-parse", "refs/heads/feature/DEMO-1"); commit != committed["commit_sha"] || commit != published["commit_sha"] {
		t.Fatalf("remote commit = %q, first publication = %v, second = %v", commit, committed["commit_sha"], published["commit_sha"])
	}
	invoke(0, "review", "feature/DEMO-1", "--base", "develop")

	t.Setenv("PATH", t.TempDir())
	reportPath := filepath.Join(runDir, "report.md")
	if err := os.Remove(reportPath); err != nil {
		t.Fatal(err)
	}
	stdout := invoke(0, "report", card)
	report, err := os.ReadFile(reportPath)
	if err != nil || len(report) == 0 || !strings.HasSuffix(stdout, string(report)) {
		t.Fatalf("CLI did not rebuild and print the saved report: %v\n%s", err, stdout)
	}
}
