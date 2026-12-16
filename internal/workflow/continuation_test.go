package workflow

import (
	"encoding/json"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/repository"
	"github.com/firkatdavletov/DevTask/internal/state"
)

func TestContinuationRejectsPublishedCommitMismatchBeforeCheckingRemote(t *testing.T) {
	const draft = `{"number":42,"url":"https://github.test/pull/42","baseRefName":"develop","headRefName":"feature/DEMO-1","state":"OPEN","isDraft":true,"isCrossRepository":false}`
	runner := prListRunner{capture: func(command processes.Command, _ bool) (processes.Result, error) {
		if command.Args[0] != "gh" {
			t.Fatalf("unexpected command: %v", command.Args)
		}
		return processes.Result{Stdout: "[" + draft + "]"}, nil
	}}
	r := taskRun{
		config: inputs.Config{Repo: "/repo", GitHubRepo: "github.test/team/app"},
		repo:   repository.Client{Runner: runner},
		saved: state.Data{
			"phase": "published", "branch": "feature/DEMO-1", "base": "develop",
			"commit_sha": "other-head", "last_published_sha": "published-head",
			"pr": map[string]any{"number": json.Number("42"), "url": "https://github.test/pull/42"},
		},
	}
	if err := r.checkContinuation(t.Context(), true); err == nil || err.Error() != "Сохранённый коммит не совпадает с последним опубликованным." {
		t.Fatalf("checkContinuation = %v, want published commit mismatch", err)
	}
}

func TestContinuationRequiresCompleteSavedPRIdentityBeforeLookup(t *testing.T) {
	for name, pr := range map[string]any{
		"missing":     nil,
		"empty":       map[string]any{},
		"missing URL": map[string]any{"number": json.Number("42")},
		"zero number": map[string]any{"number": json.Number("0"), "url": "https://github.test/pull/42"},
	} {
		t.Run(name, func(t *testing.T) {
			r := taskRun{
				repo: repository.Client{Runner: prListRunner{capture: func(command processes.Command, _ bool) (processes.Result, error) {
					t.Fatalf("unexpected command: %v", command.Args)
					return processes.Result{}, nil
				}}},
				saved: state.Data{"continuation": true, "pr": pr},
			}
			if err := r.checkContinuation(t.Context(), false); err == nil || err.Error() != "В состоянии отсутствуют номер или URL сохранённого PR." {
				t.Fatalf("checkContinuation = %v, want missing PR identity error", err)
			}
		})
	}
}
