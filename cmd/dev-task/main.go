package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/firkatdavletov/DevTask/internal/branchreview"
	"github.com/firkatdavletov/DevTask/internal/processes"
	"github.com/firkatdavletov/DevTask/internal/progress"
	"github.com/firkatdavletov/DevTask/internal/reports"
	"github.com/firkatdavletov/DevTask/internal/workflow"
)

var errPreviewUnavailable = errors.New("Go preview does not implement commands yet")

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
	var reportPath string
	ctx = progress.WithObserver(ctx, args.command, func(event progress.Event) {
		if event.Kind == "report" && event.Status == "updated" {
			reportPath, _ = event.Details["report_path"].(string)
		}
		renderer.Handle(event)
	})
	defer func() {
		renderer.Close()
		if reportPath == "" {
			return
		}
		report, err := os.ReadFile(reportPath)
		if err != nil {
			fmt.Fprintf(stderr, "dev-task: Не удалось прочитать отчёт %s: %s\n", reportPath, err)
			return
		}
		_, _ = stdout.Write(report)
	}()
	runner := processes.Local{}
	call, err := prepareInvocation(ctx, runner, args)
	if err == nil {
		switch args.command {
		case "report":
			err = reports.Refresh(ctx, call.RunDir, true)
		case "review":
			err = branchreview.Run(ctx, runner, call.Config, call.Environment, args.card, args.base)
		case "run":
			err = workflow.Run(ctx, runner, call.Config, call.Environment, call.Card, call.RunDir, workflow.Options{
				Rerun: args.rerun, ContinuePR: args.continuePR,
				SkipPlanning: args.skipPlanning, SkipReview: args.skipReview, LocalOnly: args.localOnly,
			})
		case "publish":
			err = previewPublish(ctx, runner, call)
		}
	}
	renderer.Close()
	interrupted := errors.Is(ctx.Err(), context.Canceled)
	if (args.command == "review" || args.command == "run") && err != nil {
		// The final snapshot can reveal a worktree mutation even after SIGINT.
		interrupted = errors.Is(err, context.Canceled)
	}
	if interrupted {
		if args.command == "review" {
			fmt.Fprintln(stdout, "Остановлено. Результаты review сохранены.")
		} else {
			fmt.Fprintln(stdout, "Остановлено. Worktree и состояние сохранены.")
		}
		return 130
	}
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "dev-task:", err)
	return 1
}
