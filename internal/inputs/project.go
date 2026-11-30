package inputs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Project struct {
	Root       string
	ConfigPath string
}

func LoadProject(ctx context.Context, cwd string, projectPath, configPath *string, offline bool) (Project, error) {
	directory := cwd
	if projectPath != nil {
		directory = *projectPath
	}
	directory, err := resolvePath(directory, cwd)
	if err != nil {
		return Project{}, err
	}
	root := directory
	if offline {
		if isDir(directory) {
			for path := directory; ; path = filepath.Dir(path) {
				if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
					root = path
					break
				}
				if path == filepath.Dir(path) {
					break
				}
			}
		}
	} else {
		if !isDir(directory) {
			return Project{}, fmt.Errorf("Каталог проекта не найден: %s", directory)
		}
		git := inheritedEnvironment(os.Environ()).executable(directory, "git")
		if git == "" {
			return Project{}, fmt.Errorf("[Errno 2] No such file or directory: 'git'")
		}
		out, err := gitOutput(ctx, git, directory, nil, "rev-parse", "--show-toplevel")
		if err != nil {
			return Project{}, err
		}
		root, err = resolvePath(strings.TrimSpace(string(out)), cwd)
		if err != nil {
			return Project{}, err
		}
	}
	config := filepath.Join(root, ".dev-task", "config.json")
	if configPath != nil {
		config, err = resolvePath(*configPath, cwd)
		if err != nil {
			return Project{}, err
		}
	}
	if !IsFile(config) {
		return Project{}, fmt.Errorf("Конфигурация не найдена: %s. Создайте файл или передайте --config.", config)
	}
	return Project{Root: root, ConfigPath: config}, nil
}

func gitOutput(ctx context.Context, git, directory string, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, git, args...)
	cmd.Dir, cmd.Env = directory, env
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("Команда git %s завершилась с кодом %d.", args[0], exit.ExitCode())
	}
	return out, err
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isWithin(path, directory string) bool {
	rel, err := filepath.Rel(directory, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func expandUser(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}
	first, rest, _ := strings.Cut(path, "/")
	var home string
	if first == "~" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		var account *user.User
		if first == "~" {
			account, _ = user.Current()
		} else {
			account, _ = user.Lookup(first[1:])
		}
		if account == nil {
			return "", fmt.Errorf("Could not determine home directory.")
		}
		home = account.HomeDir
	}
	return home + "/" + rest, nil
}

// Resolve symlinks before consuming '..', including in paths whose final
// components do not exist yet. The roots for new runs need not exist.
func resolvePath(value, anchor string) (string, error) {
	path, err := expandUser(value)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = anchor + "/" + path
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

func readText(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		var pathErr *fs.PathError
		var errno syscall.Errno
		if errors.As(err, &pathErr) && errors.As(pathErr.Err, &errno) {
			message := errno.Error()
			message = strings.ToUpper(message[:1]) + message[1:]
			return "", fmt.Errorf("[Errno %d] %s: %s", errno, message, pathRepr(path))
		}
		return "", err
	}
	return decodeText(data)
}

func pathRepr(path string) string {
	quote := "'"
	if strings.Contains(path, "'") && !strings.Contains(path, `"`) {
		quote = `"`
	}
	replacer := strings.NewReplacer("\\", "\\\\", quote, "\\"+quote, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return quote + replacer.Replace(path) + quote
}
