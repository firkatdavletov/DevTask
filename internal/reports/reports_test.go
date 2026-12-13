package reports

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/firkatdavletov/DevTask/internal/progress"
)

func TestEventUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log := `{"type":"thread.started","thread_id":"thread"}
{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":18446744073709551616,"output_tokens":10,"cached_input_tokens":5}}
{"type":"turn.started"}
{"type":"turn.completed","usage":{"input_tokens":3,"output_tokens":7,"cached_input_tokens":2}}
`
	writeTestFile(t, path, log)
	for _, test := range []struct{ status, want string }{
		{"implemented", "complete"}, {"timed_out", "partial"}, {"running", "partial"}, {"interrupted", "partial"},
	} {
		got, id := EventUsage(path, test.status)
		if id != "thread" || got.Status != test.want || got.Total.String() != "18446744073709551636" ||
			got.Cached.String() != "7" {
			t.Errorf("EventUsage(%q) = %+v, %v", test.status, got, id)
		}
	}
	writeTestFile(t, path, log+`{"type":"turn.completed","usage":{"input_tokens":9.0,"output_tokens":true,"cached_input_tokens":-1}}
{"type":"turn.started"}
{truncated
`)
	got, _ := EventUsage(path, "implemented")
	if got.Status != "partial" || got.Total.String() != "18446744073709551636" || got.Cached.String() != "7" {
		t.Fatalf("invalid or incomplete events changed known usage: %+v", got)
	}
	got, _ = EventUsage(path+".absent", "implemented")
	if got.Status != "unknown" || got.Total != nil {
		t.Fatalf("missing events have known usage: %+v", got)
	}
}

func TestLimitChangesAndAggregation(t *testing.T) {
	before := decode[snapshot]([]byte(`{"buckets":{"codex":{
		"primary":{"usedPercent":1.000001,"windowDurationMins":5,"resetsAt":300},
		"secondary":{"usedPercent":10,"windowDurationMins":60,"resetsAt":3600}
	}}}`))
	after := decode[snapshot]([]byte(`{"buckets":{"codex":{
		"primary":{"usedPercent":2.000003,"windowDurationMins":5,"resetsAt":300},
		"secondary":{"usedPercent":20,"windowDurationMins":60,"resetsAt":7200}
	}}}`))
	changes := limitChanges(before, after)
	if len(changes) != 2 || changes[0].Consumed == nil || *changes[0].Consumed != 1.000002 ||
		changes[1].Reason == nil || *changes[1].Reason != "Окно лимита изменилось или сбросилось." {
		t.Fatalf("unexpected limit changes: %+v", changes)
	}
	summary := aggregate([]session{{limits: changes}, {limits: changes}, {}})
	if len(summary.Limits) != 2 || summary.Limits[0].Known == nil || *summary.Limits[0].Known != 2.000004 ||
		summary.Limits[1].Unknown != 2 || summary.Limits[1].Known != nil || summary.SessionsWithoutLimitData != 1 {
		t.Fatalf("unexpected usage summary: %+v", summary)
	}
}

func TestRefreshWaitsForUsageLockAndCanBeInterrupted(t *testing.T) {
	runDir := t.TempDir()
	writeTestFile(t, filepath.Join(runDir, "state.json"), `{"issue":"DEMO-1","phase":"verified"}`)
	path := filepath.Join(runDir, "report.md")
	writeTestFile(t, path, "previous report")
	lock, err := usageLock(t.Context(), runDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	ctx = progress.WithObserver(ctx, "report", func(event progress.Event) {
		if event.Kind == "step" && event.Status == "started" {
			close(started)
		}
	})
	result := make(chan error, 1)
	go func() { result <- Refresh(ctx, runDir, true) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("report never reached the lock step")
	}
	select {
	case err := <-result:
		t.Fatalf("report returned while the usage lock was held: %v", err)
	case <-time.After(75 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("report waited for the held lock after cancellation")
	}
	if text, err := os.ReadFile(path); err != nil || string(text) != "previous report" {
		t.Fatalf("canceled report changed Markdown: %q, %v", text, err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "report.json")); !os.IsNotExist(err) {
		t.Fatalf("canceled report created JSON: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Refresh(t.Context(), runDir, false); err != nil {
		t.Fatalf("report did not resume after releasing the usage lock: %v", err)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
