package inputs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/processes"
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
	environ := env.Environ()
	for _, name := range names {
		if _, err := processes.LookPath(name, cwd, environ); err != nil {
			return fmt.Errorf("Команда не найдена: %s", name)
		}
	}
	return nil
}

func (env Environment) ValidateReviewRefs(ctx context.Context, runner processes.Runner, config Config, branch, base string) error {
	command := processes.Command{
		Args: []string{"git", "rev-parse", "--show-toplevel"}, Dir: config.Repo, Env: env.Environ(),
	}
	root, err := runner.Capture(ctx, command, false)
	if err != nil {
		return err
	}
	if strings.TrimSpace(root.Stdout) != config.Repo {
		return fmt.Errorf("config.repo должен быть корнем checkout.")
	}
	for _, ref := range []string{branch, base} {
		if !strings.HasPrefix(ref, "refs/") && !strings.HasPrefix(ref, config.Remote+"/") {
			command.Args = []string{"git", "check-ref-format", "refs/heads/" + ref}
			result, err := runner.Capture(ctx, command, true)
			if err != nil {
				return err
			}
			if result.ExitCode == 0 {
				continue
			}
		}
		return fmt.Errorf("Нужно корректное имя ветки без префикса remote: %s", ref)
	}
	return nil
}
