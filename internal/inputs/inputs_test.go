package inputs

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestProfileAndEnvironmentPrecedence(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := Project{filepath.Join(root, "repo"), filepath.Join(root, "settings", "config.json")}
	if err := os.Mkdir(filepath.Dir(project.ConfigPath), 0700); err != nil {
		t.Fatal(err)
	}
	configJSON := `{
		"repo": "ignored", "github_repo": "github.test/team/app",
		"worktrees_root": "../worktrees", "runs_root": "../runs", "tasks_root": "../repo/tasks",
		"android_home": "../sdk", "env": {"EXPLICIT": "config"},
		"checks": [{"name": "check", "argv": ["true"]}],
		"codex_args": ["--add-dir", "data", "-ctrace=true", "--disable=unused"],
		"models": {"luna": "luna-override", "custom": "custom-model"},
		"agents": {
			"planning": {"model": "ignored-when-disabled", "effort": "max"},
			"coding": {"model": "custom", "effort": "high"},
			"review": {"model": "role-review", "effort": "xhigh"}
		},
		"complexity_profiles": {
			"simple": {"coding": {"model": "luna", "effort": "ultra"}, "review": null}
		},
		"review_profile": {"model": "custom", "effort": "medium"}
	}`
	if err := os.WriteFile(project.ConfigPath, []byte(configJSON), 0600); err != nil {
		t.Fatal(err)
	}
	var warning string
	doc, err := ReadConfig(project, func(message string) { warning = message })
	if err != nil {
		t.Fatal(err)
	}
	config, err := doc.Validate(false)
	if err != nil {
		t.Fatal(err)
	}
	if warning != DeprecatedRepo || config.Repo != project.Root ||
		config.WorktreesRoot != filepath.Join(root, "worktrees") || config.RunsRoot != filepath.Join(root, "runs") ||
		config.TasksRoot != filepath.Join(project.Root, "tasks") {
		t.Fatalf("wrong config paths or warning: %+v, %q", config, warning)
	}
	if config.Checks[0].TimeoutSeconds != 1800 || config.CodexTimeoutSeconds != 3600 ||
		!reflect.DeepEqual(config.StageCodexArgs["review"], []string{"-ctrace=true", "--disable=unused"}) ||
		!reflect.DeepEqual(config.StageCodexArgs["coding"], config.CodexArgs) {
		t.Fatalf("wrong defaults or stage flags: %+v", config)
	}
	profile, err := config.ResolveProfile(Card{Complexity: " SiMpLe "})
	want := Profile{Complexity: "simple", Coding: AgentProfile{"luna-override", "ultra"}, Text: AgentProfile{"luna-override", "low"}}
	if err != nil || profile != want {
		t.Fatalf("profile = %+v, %v; want %+v", profile, err, want)
	}
	profile, err = config.ResolveProfile(Card{Complexity: "medium"})
	if err != nil || profile.Planning == nil || profile.Planning.Model != "ignored-when-disabled" ||
		profile.Review == nil || profile.Review.Model != "role-review" || profile.Coding.Model != "custom-model" {
		t.Fatalf("role precedence: %+v, %v", profile, err)
	}
	review, err := config.ResolveReviewProfile()
	if err != nil || review != (AgentProfile{"custom-model", "medium"}) {
		t.Fatalf("review profile = %+v, %v", review, err)
	}
	inherited := []string{"ANDROID_HOME=/existing", "EXPLICIT=parent", "INHERITED=value"}
	env := config.Environment(inherited)
	if !maps.Equal(env, Environment{"ANDROID_HOME": "/existing", "EXPLICIT": "config", "INHERITED": "value"}) {
		t.Fatalf("environment = %v", env)
	}
	if got := config.Environment(nil)["ANDROID_HOME"]; got != filepath.Join(root, "sdk") {
		t.Fatalf("fallback ANDROID_HOME = %q", got)
	}
	config.Env["ANDROID_HOME"] = "/explicit"
	if got := config.Environment(inherited)["ANDROID_HOME"]; got != "/explicit" {
		t.Fatalf("explicit ANDROID_HOME = %q", got)
	}
	if inherited[0] != "ANDROID_HOME=/existing" {
		t.Fatalf("modified caller's environment: %v", inherited)
	}
}

func TestResolvePathFollowsLinkBeforeParent(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("deeper/target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := resolvePath("link/../new", root)
	if want := filepath.Join(root, "deeper", "new"); err != nil || got != want {
		t.Fatalf("resolved %q, %v; want %q", got, err, want)
	}
}

func TestCardPreservesFrontMatterSemantics(t *testing.T) {
	text := "---\ndefaults: &card {issue: '123', base: main, title: fallback}\n<<: *card\nissue: !!str 0123\ntitle: old\ntitle: >-\n  This is\n  a title\njira: 0x00\ncomplexity: SIMPLE\n---\nОписание\n"
	card, err := parseCard(text)
	if err != nil || card.Issue != "0123" || card.Base != "main" || card.Title != "This is a title" ||
		card.Complexity != "SIMPLE" || card.Jira != "" || card.Text != text {
		t.Fatalf("card = %+v, %v", card, err)
	}
	for _, scalar := range []string{"on", "OFF", "2000-01-01", "123", "1:02", "0xFF"} {
		_, err := parseCard("---\nissue: " + scalar + "\nbase: main\ntitle: Card\n---\nBody\n")
		if err == nil || !strings.Contains(err.Error(), "Нужно строковое поле issue") {
			t.Errorf("issue %s: %v", scalar, err)
		}
	}
}
