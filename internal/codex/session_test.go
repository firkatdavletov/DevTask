package codex

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type fakeRunner struct {
	calls  []string
	branch string
	cancel context.CancelFunc
}

func (f *fakeRunner) Capture(_ context.Context, cmd processes.Command, _ bool) (processes.Result, error) {
	switch cmd.Args[2] {
	case "--show-toplevel":
		return processes.Result{Stdout: cmd.Dir}, nil
	case "--show-current":
		return processes.Result{Stdout: f.branch}, nil
	case "HEAD":
		return processes.Result{Stdout: "head"}, nil
	}
	return processes.Result{}, errors.New("unexpected git call")
}

func (f *fakeRunner) Exchange(ctx context.Context, cmd processes.Command, log string, communicate func(io.Reader, io.Writer) error) error {
	f.calls = append(f.calls, cmd.Args[1])
	if f.cancel != nil && len(f.calls) == 1 {
		f.cancel()
		return ctx.Err()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return communicate(strings.NewReader(""), io.Discard)
}

func (f *fakeRunner) Execute(_ context.Context, cmd processes.Command, logs processes.Logs) (int, error) {
	f.calls = append(f.calls, cmd.Args[1])
	if err := os.WriteFile(logs.Stdout, []byte(`{"type":"thread.started","thread_id":"review-id"}`+"\n"), 0600); err != nil {
		return 0, err
	}
	return 0, storage.WriteJSON(cmd.Args[slices.Index(cmd.Args, "-o")+1], object{"status": "reviewed", "summary": "ok", "findings": []any{}, "blockers": []any{}})
}

func TestReviewSessionUsesLiveDetachedState(t *testing.T) {
	run := t.TempDir()
	dir := filepath.Join(run, "attempt-1", "review-1")
	fake := &fakeRunner{}
	client := Client{Runner: fake}
	saved := state.Data{
		"mode": "branch_review", "phase": "reviewing", "cycle_id": "cycle", "worktree": t.TempDir(),
		"branch": "feature", "base": "main", "worktree_branch": "", "head_sha": "head", "cycle_base_sha": "head",
		"base_sha": "common", "base_tip_sha": "tip", "execution_profile": object{"review": object{"model": "reviewer", "effort": "low"}},
	}
	result, err := client.Launch(t.Context(), inputs.Config{CodexBin: "fake"}, saved, Request{Stage: "review", Directory: dir})
	if err != nil || result["status"] != "reviewed" {
		t.Fatal(result, err)
	}
	if !slices.Equal(fake.calls, []string{"app-server", "exec", "app-server"}) {
		t.Fatal(fake.calls)
	}
	prompt, err := storage.ReadText(filepath.Join(dir, "prompt.md"))
	if err != nil || !strings.Contains(prompt, "feature относительно main") || !strings.Contains(prompt, filepath.Join(run, "review.diff")) {
		t.Fatal(prompt, err)
	}
	report, err := storage.ReadJSON[object](filepath.Join(run, "report.json"))
	if err != nil || report["session_id"] != "review-id" || report["phase"] != "reviewing" {
		t.Fatal(report, err)
	}
	if saved["usage"] != nil || storage.IsFile(filepath.Join(run, "state.json")) || storage.IsFile(filepath.Join(run, "usage.lock")) {
		t.Fatal("branch review wrote a task checkpoint or acquired its lock")
	}
}

func TestInterruptedInitialSnapshotStillFinalizes(t *testing.T) {
	run := t.TempDir()
	dir := filepath.Join(run, "attempt-1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fake := &fakeRunner{cancel: cancel, branch: "feature"}
	client := Client{Runner: fake}
	saved := state.Data{"issue": "DEMO-1", "phase": "prepared", "worktree": t.TempDir(), "branch": "feature", "base": "main",
		"base_sha": "head", "execution_profile": object{"coding": object{"model": "coder", "effort": "high"}}}
	_, err := client.Launch(ctx, inputs.Config{CodexBin: "fake"}, saved, Request{Stage: "coding", Directory: dir})
	if !errors.Is(err, context.Canceled) || !slices.Equal(fake.calls, []string{"app-server", "app-server"}) {
		t.Fatal(err, fake.calls)
	}
	usage, err := storage.ReadJSON[object](filepath.Join(dir, "usage.json"))
	if err != nil || usage["status"] != "interrupted" || usage["limits_after"] == nil || usage["exit_code"] != nil ||
		saved["usage"] == nil || !storage.IsFile(filepath.Join(run, "report.md")) {
		t.Fatal(usage, err)
	}
}

func TestRejectInvalidWorktreeAndDirectoryBeforeLaunch(t *testing.T) {
	fake := &fakeRunner{branch: "wrong"}
	saved := state.Data{"worktree": t.TempDir(), "branch": "feature", "base_sha": "head"}
	request := Request{Stage: "planning", Directory: t.TempDir()}
	for _, want := range []string{"ветка", "attempt-*"} {
		_, err := (Client{Runner: fake}).Launch(t.Context(), inputs.Config{}, saved, request)
		if err == nil || !strings.Contains(err.Error(), want) || len(fake.calls) != 0 {
			t.Fatal(err, fake.calls)
		}
		fake.branch = "feature"
	}
}
