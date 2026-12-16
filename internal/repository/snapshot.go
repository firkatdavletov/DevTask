package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type Snapshot struct {
	Head   string                `json:"head"`
	Branch string                `json:"branch"`
	Index  *string               `json:"index"`
	Files  map[string]FileRecord `json:"files"`
}

// SnapshotMismatch reports a discrepancy between the worktree and saved state.
type SnapshotMismatch struct{ message string }

func (err *SnapshotMismatch) Error() string { return err.message }

type FileRecord struct {
	Kind   string  `json:"kind"`
	Mode   *uint32 `json:"mode,omitempty"`
	Target string  `json:"target,omitempty"`
	SHA256 string  `json:"sha256,omitempty"`
}

func (s Snapshot) Equal(other Snapshot) bool {
	return reflect.DeepEqual(s, other)
}

func fileRecord(path string) (FileRecord, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return FileRecord{Kind: "missing"}, nil
	}
	if err != nil {
		return FileRecord{}, err
	}
	// stat.S_IMODE includes the sticky, setuid and setgid bits.
	mode := uint32(info.Sys().(*syscall.Stat_t).Mode) & 07777
	record := FileRecord{Mode: &mode}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		record.Kind = "symlink"
		record.Target, err = os.Readlink(path)
	case info.Mode().IsRegular():
		record.Kind = "file"
		record.SHA256, err = storage.FileDigest(path)
	case info.IsDir():
		record.Kind = "directory"
	default:
		record.Kind = "special"
	}
	return record, err
}

// ReadonlySnapshot includes dirty and deleted tracked files and non-ignored
// untracked files. Never stage changes or refresh the index to take a snapshot.
func (c Client) ReadonlySnapshot(ctx context.Context, dir string) (Snapshot, error) {
	result, err := c.capture(ctx, dir, false, "git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return Snapshot{}, err
	}
	s := Snapshot{Files: make(map[string]FileRecord)}
	for _, name := range paths(result.Stdout) {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		record, err := fileRecord(filepath.Join(dir, name))
		if err != nil {
			return Snapshot{}, err
		}
		s.Files[name] = record
	}
	index, err := c.gitPath(ctx, dir, "--git-path", "index")
	if err != nil {
		return Snapshot{}, err
	}
	s.Head, err = c.Git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return Snapshot{}, err
	}
	s.Branch, err = c.Git(ctx, dir, "branch", "--show-current")
	if err != nil {
		return Snapshot{}, err
	}
	digest, err := storage.FileDigest(index)
	if err == nil {
		s.Index = &digest
	} else if !errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, err
	}
	return s, nil
}

func paths(raw string) []string {
	names := strings.Split(raw, "\x00")
	slices.Sort(names)
	return slices.Compact(slices.DeleteFunc(names, func(name string) bool { return name == "" }))
}

func (c Client) ChangedPaths(ctx context.Context, dir, base string) ([]string, error) {
	return c.changedPaths(ctx, dir, base)
}

func (c Client) changedPaths(ctx context.Context, dir string, revisions ...string) ([]string, error) {
	// Check both sides of renames so moving a forbidden file cannot hide it.
	args := []string{"diff", "--no-renames", "--name-only", "-z"}
	tracked, err := c.CaptureGit(ctx, dir, false, append(args, revisions...)...)
	if err != nil {
		return nil, err
	}
	others, err := c.capture(ctx, dir, false, "git", "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return paths(tracked.Stdout + others.Stdout), nil
}

func (c Client) TaskChangedPaths(ctx context.Context, dir string, saved state.Data) ([]string, error) {
	base, _ := saved["base_sha"].(string)
	task, err := c.ChangedPaths(ctx, dir, base)
	if err != nil {
		return nil, err
	}
	cycle, err := c.ChangedPaths(ctx, dir, cycleBase(saved))
	if err != nil {
		return nil, err
	}
	all := append(task, cycle...)
	slices.Sort(all)
	return slices.Compact(all), nil
}

// AssertContinuationIndex checks staged paths independently of the working
// files and protects staged edits that the next git add would overwrite.
func (c Client) AssertContinuationIndex(ctx context.Context, dir string, cfg inputs.Config, previousTree string) error {
	diff := []string{"diff", "--no-renames", "--name-only", "-z"}
	staged, err := c.CaptureGit(ctx, dir, false, append(diff, "--cached", "HEAD")...)
	if err != nil {
		return err
	}
	stagedPaths := paths(staged.Stdout)
	if err := AssertScope(cfg, stagedPaths); err != nil || len(stagedPaths) == 0 {
		return err
	}
	if previousTree != "" {
		// Edits to files previously staged by DevTask are normal on resume.
		manual, err := c.CaptureGit(ctx, dir, false, append(diff, "--cached", previousTree)...)
		if err != nil {
			return err
		}
		manualPaths := paths(manual.Stdout)
		stagedPaths = slices.DeleteFunc(stagedPaths, func(name string) bool {
			_, found := slices.BinarySearch(manualPaths, name)
			return !found
		})
	}
	if len(stagedPaths) == 0 {
		return nil
	}
	// A staged deletion can also conflict with a recreated, untracked file.
	unstaged, err := c.changedPaths(ctx, dir)
	if err != nil {
		return err
	}
	for _, name := range stagedPaths {
		if _, found := slices.BinarySearch(unstaged, name); found {
			return fmt.Errorf("Staged и unstaged изменения различаются: %s. Согласуйте файлы и index перед продолжением.", name)
		}
	}
	return nil
}

func (c Client) AssertUnchangedChecks(ctx context.Context, saved state.Data, expectedTree, message string) error {
	dir, err := c.AssertWorktree(ctx, saved)
	if err != nil {
		return err
	}
	if message == "" {
		message = "Проверки изменили исходники или index. Проверьте diff и повторите запуск."
	}
	return c.AssertCheckedTree(ctx, dir, expectedTree, message, message)
}

// AssertCheckedTree compares the index and working files to the checked tree.
func (c Client) AssertCheckedTree(ctx context.Context, dir, expectedTree, indexMessage, filesMessage string) error {
	tree, err := c.Git(ctx, dir, "write-tree")
	if err != nil {
		return err
	}
	if tree != expectedTree {
		return &SnapshotMismatch{indexMessage}
	}
	diff, err := c.capture(ctx, dir, true, "git", "diff", "--quiet")
	if err != nil {
		return err
	}
	if diff.ExitCode != 0 {
		return &SnapshotMismatch{filesMessage}
	}
	others, err := c.Git(ctx, dir, "ls-files", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	if others != "" {
		return &SnapshotMismatch{filesMessage}
	}
	return nil
}
