package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
)

const previewUnavailable = "Go preview does not implement commands yet"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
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
	renderer := progress.NewRenderer(stdout, progress.TerminalOptions(stdout))
	defer renderer.Close()
	ctx = progress.WithObserver(ctx, args.command, renderer.Handle)
	_, err = prepareInvocation(ctx, processes.Local{}, args)
	renderer.Close()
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
