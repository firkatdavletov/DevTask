package inputs

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type Environment map[string]string

func inheritedEnvironment(inherited []string) Environment {
	env := make(Environment, len(inherited))
	for _, entry := range inherited {
		if key, value, found := strings.Cut(entry, "="); found {
			env[key] = value
		}
	}
	return env
}

func (config Config) Environment(inherited []string) Environment {
	env := inheritedEnvironment(inherited)
	if _, present := env["ANDROID_HOME"]; !present && config.AndroidHome != "" {
		env["ANDROID_HOME"] = config.AndroidHome
	}
	maps.Copy(env, config.Env)
	return env
}

func (env Environment) Environ() []string {
	entries := make([]string, 0, len(env))
	for _, key := range slices.Sorted(maps.Keys(env)) {
		entries = append(entries, key+"="+env[key])
	}
	return entries
}

func (env Environment) CheckTools(cwd string, names ...string) error {
	for _, name := range names {
		if env.executable(cwd, name) == "" {
			return fmt.Errorf("Команда не найдена: %s", name)
		}
	}
	return nil
}

func (env Environment) executable(cwd, name string) string {
	executable := func(path string) string {
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && syscall.Access(path, 1) == nil {
			return path
		}
		return ""
	}
	if name == "" {
		return ""
	}
	if strings.ContainsRune(name, '/') {
		return executable(name)
	}
	path, exists := env["PATH"]
	if !exists {
		path = "/bin:/usr/bin"
	}
	for _, dir := range strings.Split(path, string(os.PathListSeparator)) {
		if result := executable(filepath.Join(dir, name)); result != "" {
			return result
		}
	}
	return ""
}

func (env Environment) ValidateReviewRefs(ctx context.Context, config Config, branch, base string) error {
	git, environ := env.executable(config.Repo, "git"), env.Environ()
	root, err := gitOutput(ctx, git, config.Repo, environ, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(root)) != config.Repo {
		return fmt.Errorf("config.repo должен быть корнем checkout.")
	}
	for _, ref := range []string{branch, base} {
		if !strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, config.Remote+"/") {
			_, err := gitOutput(ctx, git, config.Repo, environ, "check-ref-format", "refs/heads/"+ref)
			if err == nil {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
		return fmt.Errorf("Нужно корректное имя ветки без префикса remote: %s", ref)
	}
	return nil
}
