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
