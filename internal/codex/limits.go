package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/storage"
)

func appServerOverrides(args []string) ([]string, bool) {
	var overrides []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case strings.HasPrefix(arg, "-p"), arg == "--profile", strings.HasPrefix(arg, "--profile="):
			return nil, false
		case arg == "-c", arg == "--config", arg == "--enable", arg == "--disable":
			if i+1 < len(args) {
				i++
				overrides = append(overrides, arg, args[i])
			}
		case strings.HasPrefix(arg, "-c"), strings.HasPrefix(arg, "--config="),
			strings.HasPrefix(arg, "--enable="), strings.HasPrefix(arg, "--disable="):
			overrides = append(overrides, arg)
		}
	}
	return overrides, true
}

func normalizeLimits(result object) object {
	buckets, ok := result["rateLimitsByLimitId"].(object)
	if !ok {
		if legacy, ok := result["rateLimits"].(object); ok {
			id, _ := legacy["limitId"].(string)
			if id == "" {
				id = "codex"
			}
			buckets = object{id: legacy}
		}
	}
	normalized := object{}
	for id, entry := range buckets {
		bucket, _ := entry.(object)
		windows := object{}
		for _, name := range []string{"primary", "secondary"} {
			window, _ := bucket[name].(object)
			percent, ok := window["usedPercent"].(json.Number)
			value, err := percent.Float64()
			if !ok || err != nil || value < 0 || value > 100 || !positiveInteger(window["windowDurationMins"]) || !positiveInteger(window["resetsAt"]) {
				continue
			}
			windows[name] = object{"usedPercent": percent, "windowDurationMins": window["windowDurationMins"], "resetsAt": window["resetsAt"]}
		}
		if len(windows) > 0 {
			normalized[id] = windows
		}
	}
	return normalized
}

const (
	noReply   = "app-server завершился без статистики лимитов."
	oversized = "Некорректный ответ app-server: превышен размер сообщения."
	denied    = "app-server не предоставил лимиты текущего аккаунта."
	noLimits  = "У аккаунта нет доступных показателей лимитов подписки."
)

// Read account metadata only. No thread or model turn is created.
func readLimits(reader io.Reader, writer io.Writer) (object, string, error) {
	send := json.NewEncoder(writer).Encode
	if err := send(object{"id": 1, "method": "initialize", "params": object{"clientInfo": object{"name": "dev_task_usage", "version": "1.0"}}}); err != nil {
		return nil, "", err
	}
	input := bufio.NewReaderSize(reader, 64*1024)
	var line []byte
	for {
		fragment, err := input.ReadSlice('\n')
		if len(line)+len(fragment) > 1<<20 {
			return nil, oversized, nil
		}
		line = append(line, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil, noReply, nil
		}
		if err != nil {
			return nil, "", err
		}
		message, err := storage.DecodeJSON[object](string(line))
		line = line[:0]
		if err != nil {
			continue
		}
		id, _ := message["id"].(json.Number)
		if id != "1" && id != "2" {
			continue
		}
		if _, failed := message["error"]; failed {
			return nil, denied, nil
		}
		if id == "1" {
			if err := send(object{"method": "initialized", "params": object{}}); err != nil {
				return nil, "", err
			}
			if err := send(object{"id": 2, "method": "account/rateLimits/read", "params": object{}}); err != nil {
				return nil, "", err
			}
			continue
		}
		result, _ := message["result"].(object)
		buckets := normalizeLimits(result)
		if len(buckets) == 0 {
			return nil, noLimits, nil
		}
		return buckets, "", nil
	}
}

func timestamp() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (c Client) snapshot(ctx context.Context, cfg inputs.Config, worktree, log, when string) (object, error) {
	return progress.Step(ctx, fmt.Sprintf("Получение лимитов %s сессии", when), func(ctx context.Context) (object, error) {
		snapshot := object{"captured_at": timestamp(), "status": "unavailable", "buckets": object{}, "log": log}
		overrides, ok := appServerOverrides(cfg.CodexArgs)
		if !ok {
			snapshot["reason"] = "Профиль exec нельзя безопасно передать app-server этой версии."
			return snapshot, nil
		}
		command := processes.Command{Args: append([]string{cfg.CodexBin, "app-server"}, overrides...), Dir: worktree, Env: c.Env}
		timeout, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var buckets object
		var reason string
		err := c.Runner.Exchange(timeout, command, log, func(r io.Reader, w io.Writer) error {
			var err error
			buckets, reason, err = readLimits(r, w)
			return err
		})
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			snapshot["reason"] = "Таймаут чтения лимитов подписки (10 секунд)."
		case err != nil:
			snapshot["reason"] = "Не удалось прочитать лимиты через app-server."
		case reason != "":
			snapshot["reason"] = reason
		default:
			snapshot["status"] = "available"
			snapshot["buckets"] = buckets
		}
		return snapshot, nil
	})
}
