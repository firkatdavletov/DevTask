package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/firkatdavletov/DevTask/internal/inputs"
	"github.com/firkatdavletov/DevTask/internal/state"
)

func TestArgumentExitCodes(t *testing.T) {
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"missing command", nil, 2, "the following arguments are required: command, card"},
		{"missing card", []string{"run"}, 2, "the following arguments are required: card"},
		{"missing base", []string{"review", "topic"}, 2, "review требует --base"},
		{"ambiguous", []string{"run", "card.md", "--skip"}, 2, "ambiguous option: --skip"},
		{"run flags", []string{"publish", "card.md", "--skip-review"}, 1, "относятся к run."},
		{"incompatible", []string{"run", "card.md", "--continue-pr", "--rerun"}, 1, "--continue-pr несовместим с --rerun."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(context.Background(), tt.args, &stdout, &stderr); got != tt.code {
				t.Errorf("exit code = %d, want %d", got, tt.code)
			}
			if stdout.Len() != 0 || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stdout = %q, stderr = %q, want error containing %q", &stdout, &stderr, tt.want)
			}
			if strings.HasPrefix(stderr.String(), usage) != (tt.code == 2) {
				t.Errorf("unexpected usage output: %q", &stderr)
			}
		})
	}
}

func TestArgsPreserveValues(t *testing.T) {
	args, _, err := parseArgs([]string{"--proj=../repo", "run", "--skip-p", "--local-only", "--config", "first", "--config=last", "--", "-card.md"})
	if err != nil {
		t.Fatal(err)
	}
	if args.command != "run" || args.card != "-card.md" || *args.project != "../repo" ||
		*args.config != "last" || !args.localOnly || !args.skipPlanning {
		t.Fatalf("unexpected arguments: %+v", args)
	}
}

func TestHelpStopsArgumentParsing(t *testing.T) {
	for _, argv := range [][]string{{"--help", "--skip"}, {"run", "card.md", "-hh"}} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), argv, &stdout, &stderr)
		if code != 0 || stdout.String() != help || stderr.Len() != 0 {
			t.Errorf("%q: exit = %d, stdout = %q, stderr = %q", argv, code, &stdout, &stderr)
		}
	}
}

func TestPreviewMigratesCheckpointWithoutWritingIt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	original := []byte(`{"workflow_version":2,"phase":"verified","base_sha":"base","worktree":"old-path"}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	call, err := prepareCycle(invocation{Args: arguments{command: "run"}, RunDir: dir,
		Card: inputs.Card{Complexity: "medium"}})
	if err != nil {
		t.Fatal(err)
	}
	if call.State["workflow_version"] != state.CurrentVersion || call.State["worktree"] != "old-path" ||
		call.State["planning_status"] != "skipped" {
		t.Fatalf("saved cycle was not recovered: %+v", call.State)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("preview changed checkpoint: %q, %v", got, err)
	}
}
