package inputs

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Command struct {
	Name           string
	Argv           []string
	TimeoutSeconds int64
}

type Config struct {
	Repo, GitHubRepo, WorktreesRoot, RunsRoot, TasksRoot, AndroidHome string
	Remote, CodexBin                                                  string
	Env                                                               map[string]string
	CodexArgs, AllowPaths, DenyPaths                                  []string
	StageCodexArgs                                                    map[string][]string
	Setup, Checks                                                     []Command
	CodexTimeoutSeconds, MaxCheckFixIterations, MaxFixIterations      int64

	// These are resolved when a new workflow or branch review needs them.
	raw map[string]any
}

const DeprecatedRepo = "config.repo устарел и игнорируется; используйте cwd или --project."

var githubRepoPattern = regexp.MustCompile(`^[A-Za-z0-9.-]+/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var remotePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

type ConfigDocument struct {
	project Project
	raw     any
}

func ReadConfig(project Project, warn func(string)) (ConfigDocument, error) {
	text, err := readText(project.ConfigPath)
	if err != nil {
		return ConfigDocument{}, err
	}
	var value any
	if err := json.Unmarshal([]byte(text), &json.RawMessage{}); err != nil {
		return ConfigDocument{}, jsonError(text, err)
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return ConfigDocument{}, err
	}
	if raw, ok := value.(map[string]any); ok && warn != nil {
		if _, present := raw["repo"]; present {
			warn(DeprecatedRepo)
		}
	}
	return ConfigDocument{project, value}, nil
}

func (doc ConfigDocument) Validate(reviewOnly bool) (Config, error) {
	raw, ok := doc.raw.(map[string]any)
	if !ok {
		return Config{}, fmt.Errorf("Конфигурация должна быть JSON-объектом.")
	}
	return parseConfig(doc.project, raw, reviewOnly)
}

func (config Config) ValidateLocations() error {
	for _, item := range []struct{ key, value string }{
		{"runs_root", config.RunsRoot}, {"worktrees_root", config.WorktreesRoot},
	} {
		if isWithin(item.value, config.Repo) {
			return fmt.Errorf("%s должен находиться вне checkout.", item.key)
		}
	}
	if isWithin(config.RunsRoot, config.WorktreesRoot) || isWithin(config.WorktreesRoot, config.RunsRoot) {
		return fmt.Errorf("Каталоги runs и worktrees должны быть раздельными.")
	}
	return nil
}

func parseConfig(project Project, raw map[string]any, reviewOnly bool) (Config, error) {
	config := Config{Repo: project.Root, raw: raw, Env: make(map[string]string)}
	env, ok := withDefault(raw, "env", map[string]any{}).(map[string]any)
	if !ok {
		return Config{}, fmt.Errorf("env: объект строковых переменных окружения.")
	}
	for key, value := range env {
		v, ok := value.(string)
		if !ok || key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(v, 0) {
			return Config{}, fmt.Errorf("env: объект строковых переменных окружения.")
		}
		config.Env[key] = v
	}
	paths := []struct {
		key         string
		dest        *string
		required    bool
		description string
	}{
		{"worktrees_root", &config.WorktreesRoot, true, ""},
		{"runs_root", &config.RunsRoot, true, ""},
		{"tasks_root", &config.TasksRoot, false, "tasks_root: непустая строка с путём к каталогу задач."},
		{"android_home", &config.AndroidHome, false, "android_home: непустая строка с путём к Android SDK."},
	}
	config.GitHubRepo, _ = raw["github_repo"].(string)
	if !reviewOnly && config.GitHubRepo == "" {
		return Config{}, fmt.Errorf("Нужен параметр config.github_repo.")
	}
	for _, path := range paths[:2] {
		value, _ := raw[path.key].(string)
		if value == "" {
			return Config{}, fmt.Errorf("Нужен параметр config.%s.", path.key)
		}
	}
	anchor := filepath.Dir(project.ConfigPath)
	for _, path := range paths {
		if path.key == "android_home" && !reviewOnly && !githubRepoPattern.MatchString(config.GitHubRepo) {
			return Config{}, fmt.Errorf("github_repo: HOST/OWNER/REPOSITORY, например github.company/mobile/android.")
		}
		rawValue, present := raw[path.key]
		if !present && !path.required {
			continue
		}
		value, ok := rawValue.(string)
		if !path.required && (!ok || strip(value) == "") {
			return Config{}, fmt.Errorf("%s", path.description)
		}
		var err error
		*path.dest, err = resolvePath(value, anchor)
		if err != nil {
			return Config{}, err
		}
	}
	config.Remote, _ = withDefault(raw, "remote", "origin").(string)
	if !remotePattern.MatchString(config.Remote) {
		return Config{}, fmt.Errorf("Некорректное имя remote.")
	}
	config.CodexBin, _ = withDefault(raw, "codex_bin", "codex").(string)
	for _, field := range []struct {
		key  string
		dest *[]string
		def  []any
	}{
		{"codex_args", &config.CodexArgs, []any{}},
		{"allow_paths", &config.AllowPaths, []any{"**"}},
		{"deny_paths", &config.DenyPaths, []any{}},
	} {
		if *field.dest, ok = stringsFromJSON(withDefault(raw, field.key, field.def), false); !ok {
			return Config{}, fmt.Errorf("%s: массив строк.", field.key)
		}
	}
	checks := raw["checks"]
	if reviewOnly {
		checks = withDefault(raw, "checks", []any{})
	} else if items, ok := checks.([]any); !ok || len(items) == 0 {
		return Config{}, fmt.Errorf("Нужна хотя бы одна обязательная проверка checks.")
	}
	var err error
	if config.Setup, err = parseCommands("setup", withDefault(raw, "setup", []any{})); err != nil {
		return Config{}, err
	}
	if config.Checks, err = parseCommands("checks", checks); err != nil {
		return Config{}, err
	}
	for _, field := range []struct {
		key     string
		dest    *int64
		minimum int64
		def     json.Number
		message string
	}{
		{"codex_timeout_seconds", &config.CodexTimeoutSeconds, 1, "3600", "Неверный codex_timeout_seconds."},
		{"max_check_fix_iterations", &config.MaxCheckFixIterations, 0, "3", "max_check_fix_iterations: целое число >= 0."},
		{"max_fix_iterations", &config.MaxFixIterations, 0, "3", "max_fix_iterations: целое число >= 0."},
	} {
		if *field.dest, ok = integer(withDefault(raw, field.key, field.def), field.minimum); !ok {
			return Config{}, fmt.Errorf("%s", field.message)
		}
	}
	config.StageCodexArgs, err = validateCodexArgs(config.CodexArgs)
	if err != nil {
		return Config{}, err
	}
	agents, ok := withDefault(raw, "agents", map[string]any{}).(map[string]any)
	if !ok {
		return Config{}, fmt.Errorf("agents: нужен объект с профилями ролей.")
	}
	for _, role := range sortedKeys(agents) {
		if !slices.Contains([]string{"planning", "coding", "text", "review"}, role) {
			return Config{}, fmt.Errorf("agents.%s: неизвестная роль.", role)
		}
		if _, err := resolveAgent(agents[role], "agents."+role, nil); err != nil {
			return Config{}, err
		}
	}
	return config, nil
}

func withDefault(values map[string]any, key string, fallback any) any {
	if value, present := values[key]; present {
		return value
	}
	return fallback
}

func stringsFromJSON(value any, nonempty bool) ([]string, bool) {
	seq, ok := value.([]any)
	if !ok || (nonempty && len(seq) == 0) {
		return nil, false
	}
	values := make([]string, len(seq))
	for i, item := range seq {
		values[i], ok = item.(string)
		if !ok || (nonempty && values[i] == "") {
			return nil, false
		}
	}
	return values, true
}

func integer(value any, minimum int64) (int64, bool) {
	if number, ok := value.(json.Number); ok {
		n, err := number.Int64()
		return n, err == nil && n >= minimum
	}
	return 0, false
}

func parseCommands(group string, value any) ([]Command, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: массив команд.", group)
	}
	commands := make([]Command, 0, len(items))
	for _, item := range items {
		object, _ := item.(map[string]any)
		name, _ := object["name"].(string)
		if name == "" {
			return nil, fmt.Errorf("%s: нужно name.", group)
		}
		argv, ok := stringsFromJSON(object["argv"], true)
		if !ok {
			return nil, fmt.Errorf("%s: argv — непустой массив строк.", group)
		}
		timeout, ok := integer(withDefault(object, "timeout_seconds", json.Number("1800")), 1)
		if !ok {
			return nil, fmt.Errorf("timeout_seconds: положительное целое.")
		}
		commands = append(commands, Command{name, argv, timeout})
	}
	return commands, nil
}

func validateCodexArgs(values []string) (map[string][]string, error) {
	args := map[string][]string{"coding": {}, "review": {}}
	for i := 0; i < len(values); i++ {
		start := i
		arg := values[i]
		key, value, attached := strings.Cut(arg, "=")
		withValue := slices.Contains([]string{"--add-dir", "--config", "--enable", "--disable", "--color"}, key)
		switch {
		case withValue && attached:
		case withValue || arg == "-c":
			if i+1 == len(values) {
				return nil, fmt.Errorf("После %s нужно значение в codex_args.", arg)
			}
			i++
			value = values[i]
		case strings.HasPrefix(arg, "-c"):
			key, value = "-c", arg[2:]
		case slices.Contains([]string{"--ephemeral", "--strict-config", "--ignore-user-config", "--ignore-rules"}, arg):
			value = arg
		default:
			return nil, fmt.Errorf("Конфликтующий или неподдерживаемый codex_args: %s. Модель, глубину и sandbox задаёт dev-task.", arg)
		}
		if value == "" {
			return nil, fmt.Errorf("Пустое значение codex_args: %s.", arg)
		}
		if key == "-c" || key == "--config" {
			setting, _, found := strings.Cut(value, "=")
			setting = strings.ToLower(strip(setting))
			if !found || slices.Contains([]string{"model", "sandbox", "approval_policy", "cwd"}, setting) ||
				strings.HasPrefix(setting, "sandbox_") || strings.HasPrefix(setting, "model_") || strings.HasPrefix(setting, "approval_") {
				return nil, fmt.Errorf("codex_args переопределяет модель, глубину или sandbox: %s %s.", arg, value)
			}
		}
		chunk := values[start : i+1]
		args["coding"] = append(args["coding"], chunk...)
		if key != "--add-dir" {
			args["review"] = append(args["review"], chunk...)
		}
	}
	return args, nil
}
