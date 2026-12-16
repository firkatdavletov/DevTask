package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func (r taskRun) github(ctx context.Context, dir string, args ...string) (string, error) {
	argv := append([]string{"gh"}, args...)
	argv = append(argv, "--repo", r.config.GitHubRepo)
	result, err := r.repo.Runner.Capture(ctx, processes.Command{Args: argv, Dir: dir, Env: r.repo.Env}, false)
	return strings.TrimSpace(result.Stdout), err
}

func (r taskRun) hasSavedPR() bool {
	pr, _ := r.saved["pr"].(map[string]any)
	number, _ := pr["number"].(json.Number)
	id, err := number.Int64()
	url, _ := pr["url"].(string)
	return err == nil && id > 0 && strings.TrimSpace(url) != ""
}

func (r taskRun) findPR(ctx context.Context) (map[string]any, error) {
	if r.saved["continuation"] == true && !r.hasSavedPR() {
		return nil, errors.New("В состоянии отсутствуют номер или URL сохранённого PR.")
	}
	branch, _ := r.saved["branch"].(string)
	output, err := r.github(ctx, r.config.Repo, "pr", "list", "--head", branch, "--state", "all",
		"--json", "number,url,baseRefName,headRefName,state,isDraft,isCrossRepository", "--limit", "100")
	if err != nil {
		return nil, err
	}
	value, err := storage.DecodeJSON[any](output)
	if err != nil {
		return nil, storage.JSONError(output, err)
	}
	prs, ok := value.([]any)
	if !ok {
		return nil, errors.New("Некорректный ответ gh pr list.")
	}
	if len(prs) == 0 {
		return nil, nil
	}
	if len(prs) > 1 {
		return nil, errors.New("Найдено несколько PR этой ветки; выберите нужный вручную.")
	}
	pr, _ := prs[0].(map[string]any)
	number, hasNumber := pr["number"].(json.Number)
	url, _ := pr["url"].(string)
	if !hasNumber || url == "" {
		return nil, errors.New("Некорректный ответ gh pr list.")
	}
	if saved, _ := r.saved["pr"].(map[string]any); len(saved) > 0 && (number != saved["number"] || url != saved["url"]) {
		return nil, errors.New("Идентичность сохранённого PR изменилась.")
	}
	if pr["isCrossRepository"] != false {
		return nil, errors.New("Найден PR из fork. Автоматическое продолжение отключено.")
	}
	if base, _ := pr["baseRefName"].(string); base != r.saved["base"] || pr["headRefName"] != branch {
		return nil, errors.New("Существующий PR имеет другие ветки.")
	}
	if pr["state"] != "OPEN" || pr["isDraft"] != true {
		return nil, errors.New("Существующий PR уже закрыт, слит или выведен из Draft.")
	}
	return pr, nil
}
