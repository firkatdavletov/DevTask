// Package storage provides the on-disk primitives shared by workflow commands.
package storage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
)

func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// FormatPathError keeps the reference CLI's OS diagnostics and the original cause.
func FormatPathError(err error) error {
	path, ok := err.(*os.PathError)
	if !ok {
		return err
	}
	var errno syscall.Errno
	if !errors.As(path.Err, &errno) {
		return err
	}
	quote := "'"
	if strings.Contains(path.Path, "'") && !strings.Contains(path.Path, `"`) {
		quote = `"`
	}
	escape := strings.NewReplacer("\\", "\\\\", quote, "\\"+quote, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	message := errno.Error()
	return &pathError{err, fmt.Sprintf("[Errno %d] %s%s: %s%s%s",
		errno, strings.ToUpper(message[:1]), message[1:], quote, escape.Replace(path.Path), quote)}
}

type pathError struct {
	cause   error
	message string
}

func (err *pathError) Error() string { return err.message }
func (err *pathError) Unwrap() error { return err.cause }

func expandUser(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}
	first, rest, _ := strings.Cut(path, "/")
	if first == "~" {
		if configured, present := os.LookupEnv("HOME"); present {
			return configured + "/" + rest, nil
		}
	}
	var account *user.User
	if first == "~" {
		account, _ = user.Current()
	} else {
		account, _ = user.Lookup(first[1:])
	}
	if account == nil {
		return "", fmt.Errorf("Could not determine home directory.")
	}
	return account.HomeDir + "/" + rest, nil
}

// ResolvePath follows symlinks before consuming '..', including in paths whose final
// components do not exist yet. The roots for new runs need not exist.
func ResolvePath(value, anchor string) (string, error) {
	path, err := expandUser(value)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		if !filepath.IsAbs(anchor) {
			cwd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			anchor = cwd + "/" + anchor
		}
		path = anchor + "/" + path
	}
	if strings.ContainsRune(path, 0) {
		return "", errors.New("lstat: embedded null character in path")
	}
	result := "/"
	pending := strings.Split(path, "/")
	links := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			result = filepath.Dir(result)
			continue
		}
		next := filepath.Join(result, part)
		target, err := os.Readlink(next)
		if err != nil {
			if errors.Is(err, syscall.ELOOP) {
				return "", fmt.Errorf("Symlink loop from '%s'", next)
			}
			result = next
			continue
		}
		links++
		if links > 255 {
			return "", fmt.Errorf("Symlink loop from '%s'", next)
		}
		if filepath.IsAbs(target) {
			result = "/"
		}
		pending = append(strings.Split(target, "/"), pending...)
	}
	return result, nil
}

// RepoKey hashes the canonical repository root already resolved by the caller.
func RepoKey(repository string) string {
	sum := sha256.Sum256([]byte(repository))
	return fmt.Sprintf("%x", sum[:6])
}

// TaskDir is the default path under a runs or worktrees root. Existing state
// can refer to a worktree elsewhere and its saved path takes precedence.
func TaskDir(root, repository, issue string) string {
	return filepath.Join(root, RepoKey(repository), issue)
}
