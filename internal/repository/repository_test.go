package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type captureRunner struct {
	processes.Local
	capture func(processes.Command, bool) (processes.Result, error)
}

func (r captureRunner) Capture(_ context.Context, cmd processes.Command, allowFailure bool) (processes.Result, error) {
	return r.capture(cmd, allowFailure)
}

func TestRemoteIdentity(t *testing.T) {
	for _, remote := range []string{
		"git@GitHub.test:Team/App.git", "github.test:/team/app/",
		"ssh://git@github.test:22/team/app.git", "https://user:private@github.test/team/app.git?x=y",
	} {
		if id, err := remoteIdentity(remote); err != nil || id != "github.test/team/app" {
			t.Errorf("%q: got %q, %v", remote, id, err)
		}
	}
	for _, remote := range []string{"/private/repo", "host:private", "https://host/private/path/extra", "ssh://private@/team/app"} {
		if _, err := remoteIdentity(remote); err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("%q: unexpected diagnostic %v", remote, err)
		}
	}
}

func TestRemoteChecksEveryURLBeforeFetch(t *testing.T) {
	cfg := inputs.Config{Remote: "upstream", GitHubRepo: "Github.test/Team/app"}
	const good = "git@github.test:team/app.git"
	const wrong = "https://private@github.test/team/wrong"
	for _, tc := range []struct {
		fetch, push string
		valid       bool
	}{
		{good, good + "\n" + good, true},
		{good + "\n" + wrong, good, false},
		{good, good + "\n" + wrong, false},
		{good, "", false},
	} {
		var calls []string
		client := Client{Runner: captureRunner{capture: func(cmd processes.Command, allow bool) (processes.Result, error) {
			calls = append(calls, strings.Join(cmd.Args, " "))
			out := tc.fetch
			if slices.Contains(cmd.Args, "--push") {
				out = tc.push
			}
			return processes.Result{Stdout: out}, nil
		}}}
		err := client.AssertRemote(t.Context(), cfg)
		if (err == nil) != tc.valid || (err != nil && strings.Contains(err.Error(), "private")) {
			t.Fatalf("%+v: %v", tc, err)
		}
		if !slices.Equal(calls, []string{"git remote get-url --all upstream", "git remote get-url --push --all upstream"}) {
			t.Fatalf("unexpected commands: %v", calls)
		}
	}
}

func TestPushRemoteChecksAllURLsInWorktree(t *testing.T) {
	cfg := inputs.Config{Repo: "/repo", Remote: "upstream", GitHubRepo: "github.test/team/app"}
	const worktree = "/worktree"
	const expectedURL = "git@github.test:team/app.git"
	const otherURL = "https://private@github.test/team/other.git"
	for _, test := range []struct {
		urls string
		want error
	}{
		{expectedURL + "\nhttps://github.test/team/app", nil},
		{expectedURL + "\n" + otherURL, errRemoteMismatch},
		{"", errRemoteMismatch},
	} {
		client := Client{Runner: captureRunner{capture: func(cmd processes.Command, allowFailure bool) (processes.Result, error) {
			want := []string{"git", "remote", "get-url", "--push", "--all", cfg.Remote}
			if cmd.Dir != worktree || allowFailure || !slices.Equal(cmd.Args, want) {
				t.Fatalf("unexpected command: %+v", cmd)
			}
			return processes.Result{Stdout: test.urls}, nil
		}}}
		if err := client.AssertPushRemote(t.Context(), worktree, cfg); !errors.Is(err, test.want) {
			t.Errorf("AssertPushRemote = %v, want %v", err, test.want)
		}
	}
}

func TestInvalidBaseStopsBeforeRemote(t *testing.T) {
	cfg := inputs.Config{Repo: t.TempDir(), Remote: "upstream"}
	client := Client{Runner: captureRunner{capture: func(cmd processes.Command, allow bool) (processes.Result, error) {
		switch strings.Join(cmd.Args, " ") {
		case "git rev-parse --show-toplevel":
			return processes.Result{Stdout: cfg.Repo}, nil
		case "git check-ref-format refs/heads/bad..name":
			return processes.Result{ExitCode: 1}, nil
		default:
			t.Fatalf("unexpected command %v", cmd.Args)
			return processes.Result{}, nil
		}
	}}}
	for _, base := range []string{"refs/heads/main", "upstream/main", "bad..name"} {
		_, err := client.Prepare(t.Context(), cfg, inputs.Card{Base: base}, "")
		if err == nil || err.Error() != "Некорректная базовая ветка." {
			t.Errorf("%s: got %v", base, err)
		}
	}
}

func TestAssertUnchangedChecksDistinguishesMismatchesFromCaptureErrors(t *testing.T) {
	saved := state.Data{"worktree": t.TempDir(), "branch": "feature/DEMO-1", "base_sha": "base"}
	for _, test := range []struct {
		name, command string
		result        processes.Result
		captureError  error
	}{
		{name: "changed head", command: "git rev-parse HEAD", result: processes.Result{Stdout: "other"}},
		{name: "changed index", command: "git write-tree", result: processes.Result{Stdout: "other"}},
		{name: "worktree probe failed", command: "git rev-parse --show-toplevel",
			captureError: &os.PathError{Op: "fork/exec", Path: "git", Err: os.ErrPermission}},
		{name: "tree probe timed out", command: "git write-tree", captureError: context.DeadlineExceeded},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := Client{Runner: captureRunner{capture: func(cmd processes.Command, _ bool) (processes.Result, error) {
				command := strings.Join(cmd.Args, " ")
				if command == test.command {
					return test.result, test.captureError
				}
				output := map[string]string{
					"git rev-parse --show-toplevel": saved["worktree"].(string),
					"git branch --show-current":     "feature/DEMO-1",
					"git rev-parse HEAD":            "base",
				}
				if value, ok := output[command]; ok {
					return processes.Result{Stdout: value}, nil
				}
				t.Fatalf("unexpected command: %s", command)
				return processes.Result{}, nil
			}}}
			err := client.AssertUnchangedChecks(t.Context(), saved, "checked", "")
			var mismatch *SnapshotMismatch
			if test.captureError == nil {
				if !errors.As(err, &mismatch) {
					t.Fatalf("expected snapshot mismatch, got %v", err)
				}
			} else if errors.As(err, &mismatch) || !errors.Is(err, test.captureError) {
				t.Fatalf("expected capture error %v, got %v", test.captureError, err)
			}
		})
	}
}

func TestPrepareCheckpointsBeforeCopyAndLocksGitWrites(t *testing.T) {
	ctx := t.Context()
	repo := t.TempDir()
	cfg := inputs.Config{Repo: repo, Remote: "origin", GitHubRepo: "github.test/team/app", WorktreesRoot: t.TempDir()}
	card := inputs.Card{Issue: "DEMO-1", Base: "develop"}
	tree := storage.TaskDir(cfg.WorktreesRoot, repo, card.Issue)
	path := filepath.Join(t.TempDir(), "state.json")
	config := filepath.Join(repo, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("# Local Codex settings\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"TEST=value"}
	copyFailure := errors.New("copy failed")
	copies := 0
	client := Client{Env: env, Runner: captureRunner{capture: func(cmd processes.Command, allow bool) (processes.Result, error) {
		if !slices.Equal(cmd.Env, env) {
			t.Fatalf("missing child environment: %v", cmd)
		}
		args := cmd.Args
		if args[0] == "cp" {
			if cmd.Dir != repo || !slices.Equal(args[1:], []string{config, filepath.Join(tree, ".codex", "config.toml")}) {
				t.Fatalf("unexpected copy command: %v", cmd)
			}
			saved, err := state.Load(path)
			if err != nil || saved["local_files_copied"] != false {
				t.Fatalf("checkpoint before copy: %v, %v", saved, err)
			}
			copies++
			if copies == 1 {
				return processes.Result{}, copyFailure
			}
			return processes.Result{}, nil
		}
		switch args[1] {
		case "fetch", "worktree":
			lock, err := storage.LockFile(ctx, filepath.Join(repo, ".git/dev-task-locks/git-write.lock"), false)
			if !errors.Is(err, syscall.EWOULDBLOCK) {
				if lock != nil {
					lock.Close()
				}
				t.Fatalf("command %v ran without the Git write lock: %v", args, err)
			}
			if args[1] == "worktree" {
				if !slices.Equal(args[2:], []string{"add", "-b", "feature/DEMO-1", tree, "base"}) {
					t.Fatalf("unexpected worktree arguments: %v", args)
				}
				return processes.Result{}, os.Mkdir(tree, 0700)
			}
		case "rev-parse":
			switch args[2] {
			case "--show-toplevel":
				return processes.Result{Stdout: cmd.Dir}, nil
			case "--git-common-dir":
				return processes.Result{Stdout: ".git"}, nil
			default:
				return processes.Result{Stdout: "base"}, nil
			}
		case "remote":
			return processes.Result{Stdout: "git@github.test:team/app"}, nil
		case "branch":
			return processes.Result{Stdout: "feature/DEMO-1"}, nil
		case "show-ref":
			return processes.Result{ExitCode: 1}, nil
		case "check-ref-format", "ls-remote":
		default:
			t.Fatalf("unexpected Git command: %v", args)
		}
		return processes.Result{}, nil
	}}}
	if _, err := client.Prepare(ctx, cfg, card, path); !errors.Is(err, copyFailure) {
		t.Fatalf("copy error: %v", err)
	}
	for range 2 {
		saved, err := client.Prepare(ctx, cfg, card, path)
		if err != nil || saved["local_files_copied"] != true {
			t.Fatalf("resume: %v, %v", saved, err)
		}
	}
	if copies != 2 {
		t.Fatalf("copy attempts = %d, want 2", copies)
	}
}

func TestLocksReleaseAndWriterCancellation(t *testing.T) {
	dir := t.TempDir()
	client := Client{Runner: captureRunner{capture: func(cmd processes.Command, _ bool) (processes.Result, error) {
		return processes.Result{Stdout: dir}, nil
	}}}
	ctx := t.Context()
	task, err := client.TaskLock(ctx, dir, "Demo-1")
	if err != nil {
		t.Fatal(err)
	}
	defer task.Close()
	if _, err := client.TaskLock(ctx, dir, "DEMO-1"); err == nil {
		t.Fatal("duplicate task acquired lock")
	}
	for range 3 {
		slot, err := client.RepositorySlot(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer slot.Close()
	}
	if _, err := client.LockRun(ctx, dir, "other"); err == nil {
		t.Fatal("fourth slot acquired")
	}
	other, err := client.TaskLock(ctx, dir, "other")
	if err != nil {
		t.Fatalf("failed slot acquisition leaked the issue lock: %v", err)
	}
	other.Close()
	lock, err := client.GitWriteLock(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	wait, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	if _, err = client.GitWriteLock(wait, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting writer: %v", err)
	}
	lock.Close()
	next, err := client.GitWriteLock(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
}

func TestScopeUsesFnmatchcase(t *testing.T) {
	cfg := inputs.Config{
		AllowPaths: []string{"app/*", "docs?*.md", "[!0-9][a-z]", "[]-]", "[[]", "literal[", `a\b`, "[z-a]"},
		DenyPaths:  []string{"*.jks", "app/[a-z]?.key"},
	}
	for _, name := range []string{"app/.hidden/name\n", "docs/ru/a.md", "Жa", "-", "]", "[", "literal[", `a\b`} {
		if err := AssertScope(cfg, []string{name}); err != nil {
			t.Error(err)
		}
	}
	for _, name := range []string{"App/name", "app/ab.key", "app/sub/file.jks", "1a", "Z", "docs.md", "a"} {
		if err := AssertScope(cfg, []string{name}); err == nil {
			t.Errorf("unexpectedly allowed %q", name)
		}
	}
}

func TestSnapshotWithoutIndexAndWithSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "module"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	client := Client{Runner: captureRunner{capture: func(cmd processes.Command, _ bool) (processes.Result, error) {
		out := map[string]string{
			"ls-files":  "module\x00fifo\x00gone\x00module\x00",
			"rev-parse": "index",
		}[cmd.Args[1]]
		return processes.Result{Stdout: out}, nil
	}}}
	before, err := client.ReadonlySnapshot(t.Context(), dir)
	if err != nil || before.Index != nil || len(before.Files) != 3 || before.Files["module"].Kind != "directory" ||
		before.Files["fifo"].Kind != "special" || before.Files["gone"].Kind != "missing" {
		t.Fatalf("snapshot: %+v, %v", before, err)
	}
	after, err := client.ReadonlySnapshot(t.Context(), dir)
	if err != nil || !before.Equal(after) {
		t.Fatalf("unchanged snapshot differs: %+v, %v", after, err)
	}
	after.Branch = "other"
	if before.Equal(after) {
		t.Fatal("branch change not detected")
	}
}
