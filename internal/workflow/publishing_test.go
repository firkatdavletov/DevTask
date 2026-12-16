package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
)

type prListRunner struct {
	processes.Runner
	capture func(processes.Command, bool) (processes.Result, error)
}

func (r prListRunner) Capture(_ context.Context, command processes.Command, allowFailure bool) (processes.Result, error) {
	return r.capture(command, allowFailure)
}

func TestFindPRValidatesIdentityBeforeReuse(t *testing.T) {
	const draft = `{"number":42,"url":"https://github.test/pull/42","baseRefName":"develop","headRefName":"feature/DEMO-1","state":"OPEN","isDraft":true,"isCrossRepository":false,"extra":"retained"}`
	for _, test := range []struct {
		name, response, want string
		absent               bool
	}{
		{name: "open draft", response: "[" + draft + "]"},
		{name: "no PR", response: "[]", absent: true},
		{name: "invalid response", response: "null", want: "Некорректный ответ"},
		{name: "ambiguous", response: "[" + draft + "," + draft + "]", want: "несколько PR"},
		{name: "different number", response: "[" + strings.Replace(draft, `"number":42`, `"number":43`, 1) + "]", want: "Идентичность"},
		{name: "different URL", response: "[" + strings.Replace(draft, "/pull/42", "/pull/43", 1) + "]", want: "Идентичность"},
		{name: "fork", response: "[" + strings.Replace(draft, `"isCrossRepository":false`, `"isCrossRepository":true`, 1) + "]", want: "из fork"},
		{name: "wrong base", response: "[" + strings.Replace(draft, "develop", "main", 1) + "]", want: "другие ветки"},
		{name: "wrong head", response: "[" + strings.Replace(draft, "feature/DEMO-1", "feature/DEMO-2", 1) + "]", want: "другие ветки"},
		{name: "closed", response: "[" + strings.Replace(draft, "OPEN", "CLOSED", 1) + "]", want: "закрыт"},
		{name: "converted", response: "[" + strings.Replace(draft, `"isDraft":true`, `"isDraft":false`, 1) + "]", want: "выведен из Draft"},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := []string{"GH_HOST=github.test"}
			runner := prListRunner{capture: func(command processes.Command, allowFailure bool) (processes.Result, error) {
				want := []string{"gh", "pr", "list", "--head", "feature/DEMO-1", "--state", "all",
					"--json", "number,url,baseRefName,headRefName,state,isDraft,isCrossRepository", "--limit", "100",
					"--repo", "github.test/team/app"}
				if allowFailure || command.Dir != "/repo" || !slices.Equal(command.Env, env) || !slices.Equal(command.Args, want) {
					t.Fatalf("unexpected command: %+v", command)
				}
				return processes.Result{Stdout: test.response + "\n"}, nil
			}}
			r := taskRun{
				config: inputs.Config{Repo: "/repo", GitHubRepo: "github.test/team/app"},
				repo:   repository.Client{Runner: runner, Env: env},
				saved: state.Data{"branch": "feature/DEMO-1", "base": "develop",
					"pr": map[string]any{"number": json.Number("42"), "url": "https://github.test/pull/42"}},
			}
			pr, err := r.findPR(t.Context())
			switch {
			case test.want != "":
				if err == nil || !strings.Contains(err.Error(), test.want) || pr != nil {
					t.Fatalf("findPR = %v, %v, want error containing %q", pr, err, test.want)
				}
			case test.absent:
				if err != nil || pr != nil {
					t.Fatalf("findPR = %v, %v, want nil PR", pr, err)
				}
			default:
				if err != nil || pr["number"] != json.Number("42") || pr["extra"] != "retained" {
					t.Fatalf("findPR = %v, %v, want the original draft", pr, err)
				}
			}
		})
	}
}

func TestCommitReusesOnlyValidSavedSubject(t *testing.T) {
	const message = "KRMA-10003 Исправил имя"
	r := taskRun{
		card: inputs.Card{Issue: "KRMA-10003-add-username"},
		saved: state.Data{"commit_message": message, "cycle_base_sha": "base", "commit_message_base": "base",
			"commit_message_issue": "KRMA-10003", "commit_message_tree": "tree"},
	}
	if got, err := r.commitMessage(t.Context(), "", "tree"); got != message || err != nil {
		t.Fatalf("commitMessage = %q, %v", got, err)
	}
	for _, test := range []struct{ message, want string }{
		{"Посторонний текст", "Повреждено сохранённое сообщение"},
		{"KRMA-10003 Invalid subject", "Сообщение коммита:"},
		{"KRMA-10003 Исправил имя\nВторая строка", "Сообщение коммита:"},
	} {
		r.saved["commit_message"] = test.message
		if _, err := r.commitMessage(t.Context(), "", "tree"); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("commitMessage accepted %q or returned the wrong error: %v", test.message, err)
		}
	}
}

func TestCommitKeepsTimeoutLogAndPropagatesCancellation(t *testing.T) {
	log := filepath.Join(t.TempDir(), "commit.log")
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		runner := prListRunner{
			capture: func(processes.Command, bool) (processes.Result, error) {
				return processes.Result{ExitCode: 1}, nil
			},
			Runner: checkRunner{execute: func(command processes.Command, logs processes.Logs) (int, error) {
				if !slices.Equal(command.Args, []string{"git", "commit", "-m", "message"}) ||
					logs.Stdout != log || logs.Stderr != "" || logs.Timeout != 120*time.Second {
					t.Fatalf("unexpected command or logs: %+v %+v", command, logs)
				}
				return 0, cause
			}},
		}
		r := taskRun{repo: repository.Client{Runner: runner}}
		err := r.commitChanges(t.Context(), "/worktree", "message", log)
		if cause == context.Canceled && !errors.Is(err, cause) {
			t.Errorf("commitChanges cancellation = %v", err)
		}
		if cause == context.DeadlineExceeded && (err == nil || !strings.Contains(err.Error(), "таймаут 120 с. Журнал: "+log)) {
			t.Errorf("commitChanges timeout = %v", err)
		}
	}
}
