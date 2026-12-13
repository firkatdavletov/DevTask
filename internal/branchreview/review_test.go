package branchreview

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func TestVerdict(t *testing.T) {
	for _, priority := range []string{"P0", "P1", "P2", "P3"} {
		result := map[string]any{"status": "reviewed", "findings": []any{map[string]any{"priority": priority}}}
		if err := verdict(result); (err == nil) != (priority == "P3") {
			t.Errorf("priority %s: %v", priority, err)
		}
	}
	for _, status := range []string{"blocked", "needs_input"} {
		err := verdict(map[string]any{"status": status, "blockers": []any{"first", "second"}})
		if err == nil || err.Error() != "Review не завершён: first; second" {
			t.Errorf("status %s: %v", status, err)
		}
	}
}

type fakeGit struct {
	processes.Runner
	run func(string) (string, error)
}

func (f fakeGit) Capture(ctx context.Context, cmd processes.Command, _ bool) (processes.Result, error) {
	if err := ctx.Err(); err != nil {
		return processes.Result{}, err
	}
	out, err := f.run(strings.Join(cmd.Args, " "))
	return processes.Result{Stdout: out}, err
}

func TestRejectNonUniqueMergeBase(t *testing.T) {
	for _, bases := range []string{"", "one\ntwo\n"} {
		repo := t.TempDir()
		fake := fakeGit{run: func(cmd string) (string, error) {
			switch cmd {
			case "git rev-parse --git-common-dir":
				return repo, nil
			case "git fetch --no-tags --no-write-fetch-head --refmap= upstream +refs/heads/topic:ref1 +refs/heads/main:ref2":
				return "", nil
			case "git rev-parse ref1^{commit}":
				return "head", nil
			case "git rev-parse ref2^{commit}":
				return "tip", nil
			case "git merge-base --all head tip":
				return bases, nil
			default:
				t.Fatalf("unexpected command %s", cmd)
				return "", nil
			}
		}}
		r := review{cfg: inputs.Config{Repo: repo, Remote: "upstream"}, git: repository.Client{Runner: fake},
			headRef: "ref1", baseRef: "ref2", saved: state.Data{}}
		err := r.execute(t.Context(), "topic", "main")
		if err == nil || !strings.Contains(err.Error(), "merge-base") || len(r.saved) != 0 {
			t.Fatalf("bases %q: %v, %v", bases, err, r.saved)
		}
	}
}

func TestCleanupRetainsMovedHeadAndAttachedBranch(t *testing.T) {
	for _, tc := range []struct{ head, branch string }{{"other", ""}, {"head", "topic"}} {
		fake := fakeGit{run: func(cmd string) (string, error) {
			switch cmd {
			case "git rev-parse HEAD":
				return tc.head, nil
			case "git branch --show-current":
				return tc.branch, nil
			default:
				t.Fatalf("unexpected command %s", cmd)
				return "", nil
			}
		}}
		r := review{git: repository.Client{Runner: fake}, tree: t.TempDir(), saved: state.Data{"head_sha": "head"}}
		if err := r.cleanupTree(t.Context()); err != nil || r.saved["retained_worktree"] != true {
			t.Fatalf("%+v: %v, %v", tc, err, r.saved)
		}
	}
}

func TestRemovalFailureStillDeletesRefsAndReportsOriginalError(t *testing.T) {
	repo, tree := t.TempDir(), t.TempDir()
	var deleted []string
	fake := fakeGit{run: func(cmd string) (string, error) {
		switch cmd {
		case "git rev-parse HEAD":
			return "head", nil
		case "git branch --show-current", "git status --porcelain --untracked-files=all --ignored":
			return "", nil
		case "git rev-parse --git-common-dir":
			return repo, nil
		case "git worktree remove " + tree:
			return "", errors.New("removal failed")
		case "git update-ref -d ref1", "git update-ref -d ref2":
			deleted = append(deleted, strings.TrimPrefix(cmd, "git update-ref -d "))
			return "", nil
		default:
			t.Fatalf("unexpected command %s", cmd)
			return "", nil
		}
	}}
	r := review{
		cfg: inputs.Config{Repo: repo}, git: repository.Client{Runner: fake},
		dir: t.TempDir(), tree: tree, headRef: "ref1", baseRef: "ref2",
		saved: state.Data{"mode": "branch_review", "worktree": tree, "head_sha": "head",
			"execution_profile": map[string]any{"review": map[string]any{"model": "test", "effort": "low"}}},
	}
	if err := r.finish(t.Context(), errors.New("review failed")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(deleted, []string{"ref1", "ref2"}) {
		t.Fatal(deleted)
	}
	for _, file := range []string{"state.json", "report.json"} {
		saved, err := storage.ReadJSON[state.Data](filepath.Join(r.dir, file))
		if err != nil || saved["phase"] != "failed" || saved["last_error"] != "review failed" ||
			saved["cleanup_error"] != "removal failed" || saved["retained_worktree"] != true {
			t.Fatalf("%s: %v, %v", file, err, saved)
		}
	}
}
