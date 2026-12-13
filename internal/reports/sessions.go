package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/storage"
)

var stages = []struct{ key, label string }{
	{"planning", "Планирование"},
	{"coding", "Разработка"},
	{"check_fix", "Исправления checks"},
	{"review", "Проверка кода"},
	{"review_fix", "Исправления review"},
	{"commit_message", "Сообщение коммита"},
}

type session struct {
	fields object
	tokens tokenUsage
	limits []limitChange
}

func sessionDirectories(ctx context.Context, runDir string) (map[string]struct{}, error) {
	directories := make(map[string]struct{})
	var walk func(string) error
	walk = func(path string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			if os.IsNotExist(err) || os.IsPermission(err) {
				return nil
			}
			return err
		}
		if slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
			return entry.Name() == "events.jsonl" || entry.Name() == "usage.json"
		}) {
			directory, err := storage.ResolvePath(path, runDir)
			if err != nil {
				return err
			}
			directories[directory] = struct{}{}
		}
		for _, entry := range entries {
			// Python's ** glob descends into actual directories.
			if entry.IsDir() {
				if err := walk(filepath.Join(path, entry.Name())); err != nil {
					return err
				}
			}
		}
		return nil
	}
	attempts, err := os.ReadDir(runDir)
	if err != nil {
		return nil, err
	}
	for _, attempt := range attempts {
		if !strings.HasPrefix(attempt.Name(), "attempt-") {
			continue
		}
		path := filepath.Join(runDir, attempt.Name())
		// The initial attempt-* component can refer to a symlink.
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			if err := walk(path); err != nil {
				return nil, err
			}
		}
	}
	return directories, nil
}

func recoverSessions(ctx context.Context, runDir string) ([]session, error) {
	directories, err := sessionDirectories(ctx, runDir)
	if err != nil {
		return nil, err
	}
	type orderedSession struct {
		session
		started   float64
		directory string
	}
	ordered := make([]orderedSession, 0, len(directories))
	for _, directory := range slices.Sorted(maps.Keys(directories)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		record := recoverSession(directory)
		savedDirectory := record.fields.text("directory")
		if savedDirectory == "" {
			return nil, fmt.Errorf("В данных сессии отсутствует directory: %s", directory)
		}
		ordered = append(ordered, orderedSession{record, startTime(record.fields, savedDirectory), savedDirectory})
	}
	slices.SortStableFunc(ordered, func(a, b orderedSession) int {
		if a.started < b.started {
			return -1
		}
		if a.started > b.started {
			return 1
		}
		return strings.Compare(a.directory, b.directory)
	})
	sessions := make([]session, 0, len(ordered))
	for _, item := range ordered {
		sessions = append(sessions, item.session)
	}
	return sessions, nil
}

func recoverSession(directory string) session {
	stage := "coding"
	for _, prefix := range []string{"planning", "commit-message", "review-fix", "review", "check-fix"} {
		if strings.HasPrefix(filepath.Base(directory), prefix+"-") {
			stage = strings.ReplaceAll(prefix, "-", "_")
			break
		}
	}
	record := object{"directory": raw(directory), "stage": raw(stage), "status": raw("unknown"), "recovered": raw(true)}
	metadata, err := storage.ReadJSON[json.RawMessage](filepath.Join(directory, "usage.json"))
	if err == nil {
		for key, value := range decode[object](metadata) {
			record[key] = value
		}
	} else {
		for _, name := range []string{"result.json", "fix.json"} {
			result, err := storage.ReadJSON[object](filepath.Join(directory, name))
			if err == nil && result != nil {
				record["status"] = result.field("status", `"unknown"`)
			}
		}
	}
	events := filepath.Join(directory, "events.jsonl")
	record["events_log"] = raw(events)
	record["stderr_log"] = raw(filepath.Join(directory, "codex.stderr.log"))
	tokens, sessionID := eventUsage(events, decode[any](record["status"]))
	if truthy(sessionID) {
		record["session_id"] = raw(sessionID)
	} else {
		record["session_id"] = record.field("session_id", "null")
	}
	after := decode[snapshot](record["limits_after"])
	limits := limitChanges(decode[snapshot](record["limits_before"]), after)
	if len(limits) == 0 {
		reason := after.Reason
		if reason == "" {
			reason = "Исторические снимки лимитов отсутствуют."
		}
		record["limit_reason"] = raw(reason)
	}
	return session{fields: record, tokens: tokens, limits: limits}
}

func (s session) MarshalJSON() ([]byte, error) {
	fields := make(map[string]any, len(s.fields)+2)
	for key, value := range s.fields {
		fields[key] = value
	}
	fields["tokens"] = s.tokens
	fields["limit_usage"] = s.limits
	return json.Marshal(fields)
}

func startTime(record object, directory string) float64 {
	if number, ok := decode[any](record["started_at"]).(json.Number); ok {
		started, _ := number.Float64()
		return started
	}
	for attempt := directory; ; attempt = filepath.Dir(attempt) {
		if suffix, found := strings.CutPrefix(filepath.Base(attempt), "attempt-"); found {
			if timestamp, ok := new(big.Int).SetString(suffix, 10); ok {
				value, _ := new(big.Rat).SetFrac(timestamp, big.NewInt(1_000_000_000)).Float64()
				return value
			}
			break
		}
		if attempt == filepath.Dir(attempt) {
			break
		}
	}
	return 0
}
