// Test driver for the Python/Go process differential tests.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/firkatdavletov/DevTask/internal/processes"
)

func main() {
	mode, dir := os.Args[1], os.Args[2]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	command := processes.Command{Args: os.Args[3:], Dir: dir, Env: []string{"PATH=bin:/bin:/usr/bin", "TEST_VALUE=from child"}}
	runner := processes.Local{}
	result := map[string]any{}
	var err error
	if mode == "capture" || mode == "strict" {
		var captured processes.Result
		captured, err = runner.Capture(ctx, command, mode == "capture")
		if err == nil {
			result["exit"], result["stdout"], result["stderr"] = captured.ExitCode, captured.Stdout, captured.Stderr
		}
	} else {
		logs := processes.Logs{Stdout: filepath.Join(dir, "out.log"), Timeout: 10 * time.Second}
		if mode == "split" {
			input := "данные\r\n"
			logs.Input, logs.Stderr = &input, filepath.Join(dir, "err.log")
		} else if mode == "timeout" {
			logs.Timeout = 2 * time.Second
		}
		var code int
		code, err = runner.Execute(ctx, command, logs)
		if err == nil {
			result["exit"] = code
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		result["error"] = "interrupted"
	case errors.Is(err, context.DeadlineExceeded):
		result["error"] = "timeout"
	case err != nil:
		result["error"] = err.Error()
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		panic(err)
	}
}
