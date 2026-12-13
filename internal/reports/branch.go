package reports

import (
	"fmt"
	"strconv"
	"strings"
)

func branchReport(state object, sessions []session, total usageSummary) (map[string]any, string, error) {
	profile := decode[object](decode[object](state["execution_profile"])["review"])
	if profile == nil {
		return nil, "", fmt.Errorf("В состоянии review отсутствует execution_profile.review.")
	}
	report := make(map[string]any, len(state)+2)
	for key, value := range state {
		report[key] = value
	}
	report["sessions"] = sessions
	report["total"] = total

	var out strings.Builder
	fmt.Fprintf(&out, "# Review: %s → %s\n\nСостояние: %s\nChecks не запускались.\n\n",
		state.text("branch"), state.text("base"), state.text("phase"))
	for _, key := range []string{"head_sha", "base_tip_sha", "base_sha"} {
		fmt.Fprintf(&out, "%s: %s\n", key, display(decode[any](state.field(key, `"не определён"`))))
	}
	result := decode[object](state["review_result"])
	fmt.Fprintf(&out, "\n%s\n\n", result.text("summary"))
	for _, finding := range decode[[]object](result["findings"]) {
		fmt.Fprintf(&out, "- %s %s:%s: %s\n", finding.text("priority"), finding.text("file"),
			display(decode[any](finding["line"])), finding.text("explanation"))
	}
	for _, blocker := range decode[[]string](result["blockers"]) {
		fmt.Fprintln(&out, blocker)
	}
	if reason := state.text("last_error"); reason != "" {
		fmt.Fprintln(&out, reason)
	}
	if truthy(decode[any](state["retained_worktree"])) {
		fmt.Fprintln(&out, "Сохранён worktree:", state.text("worktree"))
	}
	fmt.Fprintf(&out, "\nТокенов: %s\nМодель: %s; глубина: %s\n",
		tokenText(total.Tokens), profile.text("model"), profile.text("effort"))
	for _, session := range sessions {
		fmt.Fprintf(&out, "Сессия: %s; журналы: %s\n",
			display(decode[any](session.fields["status"])), session.fields.text("directory"))
		for _, change := range session.limits {
			consumed := "None"
			if change.Consumed != nil {
				consumed = strconv.FormatFloat(*change.Consumed, 'f', -1, 64)
				if strings.ContainsAny(string(*change.Before)+string(*change.After), ".eE") {
					consumed = floatText(*change.Consumed)
				}
			}
			fmt.Fprintf(&out, "Лимит %s: %s п.п.\n", change.ID, consumed)
		}
	}
	return report, out.String(), nil
}
