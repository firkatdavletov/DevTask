package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"
)

const previewUnavailable = "Go preview does not implement commands yet"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, argv []string, stdout, stderr io.Writer) int {
	args, showHelp, err := parseArgs(argv)
	var usageError argumentError
	switch {
	case errors.As(err, &usageError):
		fmt.Fprint(stderr, usage)
		fmt.Fprintln(stderr, "dev-task: error:", err)
		return 2
	case err != nil:
		fmt.Fprintln(stderr, "dev-task:", err)
		return 1
	case showHelp:
		fmt.Fprint(stdout, help)
		return 0
	}
	_, err = prepareInvocation(ctx, args, stdout)
	if errors.Is(ctx.Err(), context.Canceled) {
		if args.command == "review" {
			fmt.Fprintln(stdout, "Остановлено. Результаты review сохранены.")
		} else {
			fmt.Fprintln(stdout, "Остановлено. Worktree и состояние сохранены.")
		}
		return 130
	}
	if err == nil {
		err = errors.New(previewUnavailable)
	}
	fmt.Fprintln(stderr, "dev-task:", err)
	return 1
}

// Render the redirected CLI's input steps. Terminal animation and the event
// layer are handled in subtask 4.
func inputStep[T any](out io.Writer, name string, action func() (T, error)) (T, error) {
	fmt.Fprintln(out, "[Начато]", name)
	start := time.Now()
	result, err := action()
	label := "Готово"
	if errors.Is(err, context.Canceled) {
		label = "Прервано"
	} else if err != nil {
		label = "Ошибка"
	}
	fmt.Fprintf(out, "[%s] %s — %.1f с\n", label, name, time.Since(start).Seconds())
	return result, err
}
