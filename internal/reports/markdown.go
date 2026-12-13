package reports

import (
	"fmt"
	"math/big"
	"path/filepath"
	"strconv"
	"strings"
)

func tokenText(tokens tokenUsage) string {
	if tokens.Total == nil {
		return "неизвестно"
	}
	text := tokens.Total.String()
	if tokens.Status != "complete" {
		text += " (неполные данные)"
	}
	return text
}

func tokenField(count *big.Int, unknown string) string {
	if count == nil {
		return unknown
	}
	return count.String()
}

func (report taskReportData) markdown(state object, runDir string, sessions []session) (string, error) {
	var out strings.Builder
	fmt.Fprintf(&out, "# Расход Codex: %s\n\nСостояние: %s\nТокенов всего: %s\n\n%s\n\n",
		state.text("issue"), state.text("phase"), tokenText(report.total.Tokens), limitNote)
	out.WriteString("Кешированные входные токены уже входят во входные. Итог = входные + выходные.\n\n")
	out.WriteString("| Этап | Сессии | Входные | Выходные | Кешированные входные | Всего |\n")
	out.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, stage := range stages {
		tokenRow(&out, stage.label, report.stages[stage.key])
	}
	tokenRow(&out, "Вся задача", report.total)
	out.WriteString("\n## Лимиты по этапам и задаче\n\n")
	limitSection(&out, "Задача", report.total)
	for _, stage := range stages {
		limitSection(&out, stage.label, report.stages[stage.key])
	}
	if limits := decode[[]string](report.verificationLimits); len(limits) > 0 {
		out.WriteString("## Ограничения проверок агента\n\n")
		for _, limit := range limits {
			fmt.Fprintln(&out, "-", limit)
		}
		out.WriteByte('\n')
	}
	for _, cycle := range decode[[]object](state["cycle_history"]) {
		commit := cycle.text("commit_sha")
		if commit == "" {
			commit = "без коммита"
		}
		fmt.Fprintf(&out, "Завершённый цикл %s: %s.\n\n", cycle.text("cycle_id"), commit)
	}
	out.WriteString("## Сессии\n\n")
	if profile := state["execution_profile"]; truthy(decode[any](profile)) {
		fmt.Fprintf(&out, "Профиль: %s\n\n", inlineJSON(profile))
	}
	if reason := state.text("planning_skip_reason"); reason != "" {
		fmt.Fprintf(&out, "Planning пропущен: %s\n\n", reason)
	}
	if plan := state.text("plan_path"); plan != "" {
		fmt.Fprintf(&out, "Принятый план: [plan.md](%s)\n\n", plan)
	}
	for _, planning := range decode[[]object](state["planning_history"]) {
		fmt.Fprintf(&out, "Planning, цикл %s: %s.\n", planning.text("cycle_id"), planning.text("status"))
		if result := decode[object](planning["result"]); len(result) > 0 {
			fmt.Fprintf(&out, "%s\n\n", result.text("summary"))
			for _, blocker := range decode[[]string](result["blockers"]) {
				fmt.Fprintln(&out, "-", blocker)
			}
		}
		if plan := planning.text("plan_path"); plan != "" {
			fmt.Fprintf(&out, "План цикла: [plan.md](%s)\n", plan)
		}
		if reason := planning.text("error"); reason != "" {
			fmt.Fprintln(&out, "Причина остановки:", reason)
		}
		out.WriteByte('\n')
	}
	if reason := state.text("review_skip_reason"); reason != "" {
		fmt.Fprintf(&out, "Качество не оценивалось: %s\n\n", reason)
	} else if report.qualityStatus == "not_assessed" {
		out.WriteString("Качество не оценивалось: завершённого review нет.\n\n")
	}
	if report.fixesStarted > 0 {
		fmt.Fprintf(&out, "Исправлений после review: начато %d, завершено %d.\n\n", report.fixesStarted, report.fixesCompleted)
	}
	for _, cycle := range report.cycles {
		fmt.Fprintf(&out, "Review, цикл %s: P1/P2 в первом — %s, в последнем — %s.\n",
			display(decode[any](cycle.ID)), optionalInt(cycle.First), optionalInt(cycle.Last))
		for _, review := range cycle.Reviews {
			if result := decode[object](review["result"]); len(result) > 0 {
				fmt.Fprintf(&out, "- %s: %s\n", display(decode[any](review["directory"])), inlineJSON(result.field("findings", "[]")))
			}
		}
		out.WriteByte('\n')
	}
	for _, session := range sessions {
		if err := sessionSection(&out, runDir, session); err != nil {
			return "", err
		}
	}
	if lastError := state.text("last_error"); lastError != "" {
		fmt.Fprintf(&out, "Причина остановки workflow: %s\n\n", lastError)
	}
	return out.String(), nil
}

func optionalInt(value *int) string {
	if value == nil {
		return "None"
	}
	return strconv.Itoa(*value)
}

func tokenRow(out *strings.Builder, label string, summary usageSummary) {
	tokens := summary.Tokens
	fmt.Fprintf(out, "| %s | %d | %s | %s | %s | %s |\n", label, summary.SessionCount,
		tokenField(tokens.Input, "неизвестно"), tokenField(tokens.Output, "неизвестно"),
		tokenField(tokens.Cached, "неизвестно"), tokenText(tokens))
}

func limitSection(out *strings.Builder, label string, summary usageSummary) {
	fmt.Fprintf(out, "**%s**\n\n", label)
	for _, window := range summary.Limits {
		amount := "неизвестен"
		if window.Known != nil {
			amount = fmt.Sprintf("%.6g п.п.", *window.Known)
		}
		fmt.Fprintf(out, "- %s / %s: окно %s мин., сброс Unix %s; известный расход %s; неизвестных интервалов: %d.\n",
			window.ID, window.Window, window.Duration, window.ResetsAt, amount, window.Unknown)
	}
	if summary.SessionsWithoutLimitData > 0 {
		fmt.Fprintf(out, "- Проценты неизвестны для сессий: %d.\n", summary.SessionsWithoutLimitData)
	}
	if summary.SessionCount == 0 {
		out.WriteString("- Вызовов Codex не было: расход 0.\n")
	}
	out.WriteByte('\n')
}

func StageLabel(key string) string {
	for _, stage := range stages {
		if key == stage.key {
			return stage.label
		}
	}
	return ""
}

func sessionSection(out *strings.Builder, runDir string, session session) error {
	record := session.fields
	label := StageLabel(record.text("stage"))
	if label == "" {
		return fmt.Errorf("Неизвестный этап сессии: %s", record.text("stage"))
	}
	directory := record.text("directory")
	relative, err := filepath.Rel(runDir, directory)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return fmt.Errorf("Каталог сессии находится вне каталога отчёта: %s", directory)
	}
	id := "неизвестен"
	if value := decode[any](record["session_id"]); truthy(value) {
		id = display(value)
	}
	fmt.Fprintf(out, "### %s: %s\n\nСтатус: %s; ID: %s.\n",
		label, relative, display(decode[any](record["status"])), id)
	tokens := session.tokens
	fmt.Fprintf(out, "Токены: %s; входные: %s; выходные: %s; кешированные: %s.\n",
		tokenText(tokens), tokenField(tokens.Input, "None"), tokenField(tokens.Output, "None"), tokenField(tokens.Cached, "None"))
	for _, change := range session.limits {
		consumed := ""
		if change.Consumed == nil {
			consumed = "расход неизвестен: " + *change.Reason
		} else {
			consumed = fmt.Sprintf("расход %.6g п.п. лимита.", *change.Consumed)
		}
		before, after := "None", "None"
		if change.Before != nil {
			before = display(*change.Before)
		}
		if change.After != nil {
			after = display(*change.After)
		}
		fmt.Fprintf(out, "- %s / %s: %s%% → %s%%; %s\n", change.ID, change.Window, before, after, consumed)
	}
	if len(session.limits) == 0 {
		fmt.Fprintln(out, "Лимит: неизвестно.", record.text("limit_reason"))
	}
	fmt.Fprintf(out, "Журналы: [events.jsonl](%s), [stderr](%s).\n\n", record.text("events_log"), record.text("stderr_log"))
	if reason := record.text("error"); reason != "" {
		fmt.Fprintf(out, "Причина остановки: %s\n\n", reason)
	}
	return nil
}
