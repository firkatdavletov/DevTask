package state

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

type CycleOptions struct {
	Profile                         inputs.Profile
	LegacyText                      *inputs.AgentProfile
	Setup                           []inputs.Command
	Rerun, SkipPlanning, SkipReview bool
}

func agentFields(agent *inputs.AgentProfile) any {
	if agent == nil {
		return nil
	}
	return map[string]any{"model": agent.Model, "effort": agent.Effort}
}

func cycleProfile(profile inputs.Profile) map[string]any {
	return map[string]any{
		"complexity": profile.Complexity,
		"planning":   agentFields(profile.Planning),
		"coding":     agentFields(&profile.Coding),
		"review":     agentFields(profile.Review),
		"text":       agentFields(&profile.Text),
	}
}

// BeginContinuation archives the validated published cycle and starts the next
// one at the published commit, keeping the original base and PR identity.
func (data Data) BeginContinuation(runDir string, options CycleOptions) error {
	if err := data.Migrate(); err != nil {
		return err
	}
	previousCard, err := storage.ReadText(filepath.Join(runDir, "task.md"))
	if err != nil {
		return err
	}
	if err := data.ArchiveCycle(runDir); err != nil {
		return err
	}
	data["continuation"], data["cycle_base_sha"], data["previous_card_text"] = true, data["commit_sha"], previousCard
	delete(data, "commit_sha")
	delete(data, "last_staged_tree")
	data.resetCycle(options, cycleProfile(options.Profile))
	return nil
}

// ConfigureCycle recovers the execution settings of a legacy cycle or resets
// an uncommitted cycle on --rerun. Call Migrate afterwards to finalize v4.
func (data Data) ConfigureCycle(runDir string, options CycleOptions) error {
	version, err := data.version()
	if err != nil {
		return err
	}
	profile := cycleProfile(options.Profile)
	if options.Rerun {
		if truthy(data["commit_sha"]) {
			return errors.New("После коммита --rerun отключён. Используйте publish.")
		}
		if err := data.ArchiveCycle(runDir); err != nil {
			return err
		}
		data.resetCycle(options, profile)
		return nil
	}
	if marker := data["requires_rerun"]; truthy(marker) {
		return fmt.Errorf("%v изменил рабочий снимок. Проверьте изменения и выполните run --rerun.", marker)
	}
	var previous map[string]any
	if saved := data["execution_profile"]; truthy(saved) {
		var ok bool
		previous, ok = saved.(map[string]any)
		if !ok {
			return errors.New("Поле execution_profile должно быть JSON-объектом.")
		}
	}
	committed := truthy(data["commit_sha"])
	if committed && previous == nil {
		return errors.New("Старое состояние уже закоммичено без review. Завершите публикацию вручную.")
	}
	if previous != nil {
		if _, present := previous["text"]; !present {
			previous = maps.Clone(previous)
			previous["text"] = agentFields(options.LegacyText)
		}
		compared := maps.Clone(profile)
		if version < 3 {
			delete(compared, "planning")
		}
		if committed {
			compared["text"] = previous["text"]
		}
		if !reflect.DeepEqual(previous, compared) {
			return errors.New("Профиль моделей или сложность изменились. До коммита используйте run --rerun.")
		}
		if options.SkipReview && !truthy(data["review_skip_reason"]) {
			return errors.New("Чтобы изменить режим review, используйте run --rerun --skip-review.")
		}
	}
	if version >= 3 {
		if previous == nil {
			return errors.New("Не сохранён профиль цикла. До коммита используйте run --rerun.")
		}
		if options.SkipPlanning && !truthy(data["planning_skip_reason"]) {
			return errors.New("Чтобы изменить режим planning, используйте run --rerun --skip-planning.")
		}
		data["execution_profile"] = previous
		return nil
	}

	started, err := data.legacyCodingStarted(runDir)
	if err != nil {
		return err
	}
	if previous != nil {
		profile["text"] = previous["text"]
	}
	data["execution_profile"] = profile
	data["workflow_version"] = 3
	setDefault(data, "cycle_id", newCycleID())
	setDefault(data, "review_skip_reason", skipReason("--skip-review", options.SkipReview, options.Profile.Review == nil))
	setDefault(data, "review_fix_attempts", 0)
	setDefault(data, "pending_review_fix", false)
	setDefault(data, "check_fix_attempts", 0)
	data["coding_started"] = started
	data["setup_completed"] = started || data.legacySetupCompleted(options.Setup)
	reason := skipReason("--skip-planning", options.SkipPlanning, options.Profile.Planning == nil)
	if started {
		reason = "цикл начат до добавления planning"
	}
	data.setPlanning(reason)
	for _, key := range []string{"plan_path", "plan_sha256", "planning_result"} {
		delete(data, key)
	}
	return nil
}

func (data Data) resetCycle(options CycleOptions, profile map[string]any) {
	maps.Copy(data, map[string]any{
		"phase": "prepared", "execution_profile": profile, "workflow_version": CurrentVersion,
		"cycle_id": newCycleID(), "setup_completed": false, "coding_started": false,
		"check_fix_attempts": 0, "review_fix_attempts": 0, "pending_check_fix": false, "pending_review_fix": false,
		"review_skip_reason": skipReason("--skip-review", options.SkipReview, options.Profile.Review == nil),
	})
	for _, key := range []string{
		"last_check_failure", "last_error", "requires_rerun", "reviewed_tree", "review_tree", "review_result",
		"plan_path", "plan_sha256", "planning_result", "checked_tree", "checks", "result",
		"session_id", "commit_message", "commit_message_tree", "commit_message_issue", "commit_message_base", "cycle_outcome",
	} {
		delete(data, key)
	}
	data.setPlanning(skipReason("--skip-planning", options.SkipPlanning, options.Profile.Planning == nil))
}

func skipReason(flag string, requested, disabled bool) any {
	if requested {
		return flag
	}
	if disabled {
		return "профиль сложности"
	}
	return nil
}

func (data Data) setPlanning(reason any) {
	data["planning_skip_reason"] = reason
	data["planning_status"] = "pending"
	if reason != nil {
		data["planning_status"] = "skipped"
	}
}

func newCycleID() string { return fmt.Sprintf("cycle-%d", time.Now().UnixNano()) }
