package inputs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type Project struct {
	Root       string
	ConfigPath string
}

func LoadProject(ctx context.Context, runner processes.Runner, cwd string, projectPath, configPath *string, offline bool) (Project, error) {
	directory := cwd
	if projectPath != nil {
		directory = *projectPath
	}
	directory, err := storage.ResolvePath(directory, cwd)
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
		result, err := runner.Capture(ctx, processes.Command{
			Args: []string{"git", "rev-parse", "--show-toplevel"}, Dir: directory,
		}, false)
		if err != nil {
			var pathError *os.PathError
			if errors.As(err, &pathError) && pathError.Path == "git" {
				return Project{}, formatFileError(pathError, "git")
			}
			return Project{}, err
		}
		root, err = storage.ResolvePath(strings.TrimSpace(result.Stdout), cwd)
		if err != nil {
			return Project{}, err
		}
	}
	config := filepath.Join(root, ".dev-task", "config.json")
	if configPath != nil {
		config, err = storage.ResolvePath(*configPath, cwd)
		if err != nil {
			return Project{}, err
		}
	}
	if !storage.IsFile(config) {
		return Project{}, fmt.Errorf("Конфигурация не найдена: %s. Создайте файл или передайте --config.", config)
	}
	return Project{Root: root, ConfigPath: config}, nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isWithin(path, directory string) bool {
	rel, err := filepath.Rel(directory, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func readText(path string) (string, error) {
	text, err := storage.ReadText(path)
	return text, formatFileError(err, path)
}

func formatFileError(err error, path string) error {
	var pathErr *fs.PathError
	var errno syscall.Errno
	if errors.As(err, &pathErr) && errors.As(pathErr.Err, &errno) {
		message := errno.Error()
		message = strings.ToUpper(message[:1]) + message[1:]
		return fmt.Errorf("[Errno %d] %s: %s", errno, message, pathRepr(path))
	}
	return err
}

func pathRepr(path string) string {
	quote := "'"
	if strings.Contains(path, "'") && !strings.Contains(path, `"`) {
		quote = `"`
	}
	replacer := strings.NewReplacer("\\", "\\\\", quote, "\\"+quote, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return quote + replacer.Replace(path) + quote
}
