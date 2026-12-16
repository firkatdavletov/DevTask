package workflow

import (
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/state"
)

func TestReviewReuseRequiresApprovalOfTheCheckedTree(t *testing.T) {
	for _, test := range []struct {
		name     string
		tree     string
		priority string
		commit   string
		want     string
	}{
		{name: "accepted informational finding", tree: "checked", priority: "P3", want: "reviewed"},
		{name: "already committed", tree: "checked", priority: "P3", commit: "commit", want: "committed"},
		{name: "stale tree", tree: "old", priority: "P3"},
		{name: "blocking result", tree: "checked", priority: "P2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := state.Data{
				"phase": "verified", "checked_tree": "checked", "reviewed_tree": test.tree, "commit_sha": test.commit,
				"review_result": map[string]any{
					"status": "reviewed", "findings": []any{map[string]any{"priority": test.priority}},
				},
			}
			r := taskRun{saved: saved}
			err := r.reviewWithFixes(t.Context(), t.TempDir(), false)
			if test.want == "" {
				if err == nil || !strings.Contains(err.Error(), "Нет актуального успешного review") || saved["phase"] != "verified" {
					t.Fatalf("stale or blocking review: phase = %v, error = %v", saved["phase"], err)
				}
				return
			}
			if err != nil || saved["phase"] != test.want {
				t.Fatalf("reusing review: phase = %v, error = %v, want %q", saved["phase"], err, test.want)
			}
		})
	}
}

func TestSkippingReviewCannotBypassAnUnfinishedRepair(t *testing.T) {
	saved := state.Data{"phase": "verified", "checked_tree": "tree", "review_skip_reason": "--skip-review",
		"pending_review_fix": true}
	r := taskRun{saved: saved}
	if err := r.reviewWithFixes(t.Context(), t.TempDir(), true); err == nil || saved["reviewed_tree"] != nil {
		t.Fatalf("unfinished repair: reviewed tree = %v, error = %v", saved["reviewed_tree"], err)
	}
	saved["pending_review_fix"] = false
	if err := r.reviewWithFixes(t.Context(), t.TempDir(), true); err != nil || saved["reviewed_tree"] != "tree" || saved["phase"] != "verified" {
		t.Fatalf("skipped review: reviewed tree = %v, phase = %v, error = %v", saved["reviewed_tree"], saved["phase"], err)
	}
}
