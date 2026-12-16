package workflow

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/state"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func TestRequirePlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.md")
	plan := "# Accepted plan\n"
	if err := storage.WriteText(path, plan); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		saved state.Data
		want  string
	}{
		{"pending", state.Data{"planning_status": "pending"}, "Planning не завершён"},
		{"skip without reason", state.Data{"planning_status": "skipped"}, "Не сохранена причина"},
		{"explicit skip", state.Data{"planning_status": "skipped", "planning_skip_reason": "--skip-planning"}, ""},
		{"accepted", state.Data{"planning_status": "planned", "plan_path": path, "plan_sha256": storage.TextDigest(plan)}, ""},
		{"modified", state.Data{"planning_status": "planned", "plan_path": path, "plan_sha256": storage.TextDigest("# Old plan\n")}, "plan.md потерян или изменён"},
		{"missing", state.Data{"planning_status": "planned", "plan_path": path + ".missing", "plan_sha256": storage.TextDigest(plan)}, "plan.md потерян или изменён"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := requirePlan(test.saved)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("requirePlan() = %v, want %q", err, test.want)
			}
		})
	}
}
