package reports

import (
	"encoding/json"
	"math/big"
	"os"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

type tokenUsage struct {
	Input  *big.Int `json:"input_tokens"`
	Output *big.Int `json:"output_tokens"`
	Cached *big.Int `json:"cached_input_tokens"`
	Total  *big.Int `json:"total_tokens"`
	Status string   `json:"status"`
}

func addCount(total **big.Int, count *big.Int) {
	if count == nil {
		return
	}
	if *total == nil {
		*total = new(big.Int)
	}
	(*total).Add(*total, count)
}

func eventUsage(path string, status any) (tokenUsage, any) {
	var tokens tokenUsage
	var sessionID any
	var started, completed, usageTurns int
	var damaged bool
	data, _ := os.ReadFile(path)
	// Python opens the logs with replacement for invalid UTF-8 and uses splitlines.
	log := strings.ToValidUTF8(string(data), "\uFFFD")
	log = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n",
		"\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(log)
	for line := range strings.Lines(log) {
		event, err := storage.DecodeJSON[map[string]any](line)
		if err != nil || event == nil {
			damaged = true
			continue
		}
		switch event["type"] {
		case "thread.started":
			sessionID = event["thread_id"]
		case "turn.started":
			started++
		case "turn.failed":
			damaged = true
		case "turn.completed":
			completed++
			usage, ok := event["usage"].(map[string]any)
			if !ok {
				damaged = true
				continue
			}
			usageTurns++
			for _, field := range []struct {
				name  string
				total **big.Int
			}{
				{"input_tokens", &tokens.Input}, {"output_tokens", &tokens.Output},
				{"cached_input_tokens", &tokens.Cached},
			} {
				number, ok := usage[field.name].(json.Number)
				count, integer := new(big.Int).SetString(string(number), 10)
				if !ok || !integer || count.Sign() < 0 {
					damaged = true
					continue
				}
				addCount(field.total, count)
			}
		}
	}
	addCount(&tokens.Total, tokens.Input)
	addCount(&tokens.Total, tokens.Output)
	switch {
	case completed > 0 && completed == usageTurns && started <= completed && !damaged &&
		status != "running" && status != "interrupted" && status != "timed_out":
		tokens.Status = "complete"
	case tokens.Total != nil:
		tokens.Status = "partial"
	default:
		tokens.Status = "unknown"
	}
	return tokens, sessionID
}

type usageSummary struct {
	SessionCount             int           `json:"session_count"`
	Tokens                   tokenUsage    `json:"tokens"`
	Limits                   []limitWindow `json:"limit_usage"`
	SessionsWithoutLimitData int           `json:"sessions_without_limit_data"`
}

func aggregate(sessions []session) usageSummary {
	summary := usageSummary{
		SessionCount: len(sessions),
		Limits:       []limitWindow{},
		Tokens:       tokenUsage{Status: "complete"},
	}
	if len(sessions) == 0 {
		summary.Tokens = tokenUsage{new(big.Int), new(big.Int), new(big.Int), new(big.Int), "complete"}
		return summary
	}
	windows := make(map[limitKey]int)
	for _, session := range sessions {
		addCount(&summary.Tokens.Input, session.tokens.Input)
		addCount(&summary.Tokens.Output, session.tokens.Output)
		addCount(&summary.Tokens.Cached, session.tokens.Cached)
		addCount(&summary.Tokens.Total, session.tokens.Total)
		if session.tokens.Status != "complete" {
			summary.Tokens.Status = "partial"
		}
		if len(session.limits) == 0 {
			summary.SessionsWithoutLimitData++
		}
		for _, change := range session.limits {
			index, found := windows[change.limitKey]
			if !found {
				index = len(summary.Limits)
				windows[change.limitKey] = index
				summary.Limits = append(summary.Limits, limitWindow{limitKey: change.limitKey})
			}
			window := &summary.Limits[index]
			if change.Consumed == nil {
				window.Unknown++
				continue
			}
			known := *change.Consumed
			if window.Known != nil {
				known += *window.Known
			}
			known = roundLimit(known)
			window.Known = &known
		}
	}
	if summary.Tokens.Total == nil {
		summary.Tokens.Status = "unknown"
	}
	return summary
}
