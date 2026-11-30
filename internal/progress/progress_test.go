package progress

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNestedStepsAndObserverIsolation(t *testing.T) {
	var outer, inner []Event
	savedErr := errors.New("expected")
	ctx := WithObserver(t.Context(), "run", func(event Event) { outer = append(outer, event) })
	_, err := Step(ctx, "outer", func(parent context.Context) (bool, error) {
		nested := WithObserver(parent, "report", func(event Event) { inner = append(inner, event) })
		_, err := Step(nested, "inner", func(context.Context) (bool, error) { return false, savedErr })
		if !errors.Is(err, savedErr) {
			t.Errorf("nested error = %v", err)
		}
		Emit(parent, Event{Message: "outer message"})
		return true, nil
	})
	if err != nil || len(outer) != 3 || len(inner) != 2 {
		t.Fatalf("outer = %+v, inner = %+v, error = %v", outer, inner, err)
	}
	parentID := outer[0].Details["step_id"]
	if outer[0].Status != "started" || outer[2].Status != "completed" || outer[2].Details["step_id"] != parentID ||
		outer[0].Details["parent_id"] != nil || outer[1].Kind != "progress" || outer[1].Operation != "run" ||
		inner[0].Status != "started" || inner[1].Status != "failed" || inner[1].Operation != "report" ||
		inner[0].Details["parent_id"] != parentID || !reflect.DeepEqual(inner[0].Details, inner[1].Details) {
		t.Fatalf("unexpected event pairing: outer = %+v, inner = %+v", outer, inner)
	}
}

func TestRedirectedHistoryHandlesRetryReuseAndInterruption(t *testing.T) {
	var output bytes.Buffer
	now := time.Unix(100, 0)
	renderer := NewRenderer(&output, RenderOptions{Clock: func() time.Time { return now }})
	ctx := WithObserver(t.Context(), "run", renderer.Handle)
	_, _ = Step(ctx, "workflow", func(ctx context.Context) (bool, error) {
		check := Event{Kind: "check", Stage: "check", Status: "started", Details: map[string]any{"name": "build"}}
		Emit(ctx, check)
		now = now.Add(time.Second)
		check.Status = "failed"
		Emit(ctx, check)
		Emit(ctx, Event{Kind: "retry", Stage: "check_fix", Details: map[string]any{"iteration": 1, "limit": 2}})
		Emit(ctx, Event{Kind: "stage", Stage: "planning", Status: "reused", Details: map[string]any{"plan_path": "plan.md"}})
		now = now.Add(time.Second)
		return false, context.Canceled
	})
	renderer.Close()
	want := "[Начато] workflow\n[Начато] build\n[Ошибка] build — 1.0 с\n" +
		"Повтор Исправление проверок: 1/2\n[Использован результат] Планирование: plan.md\n" +
		"[Прервано] workflow — 2.0 с\n"
	if output.String() != want {
		t.Fatalf("history = %q, want %q", output.String(), want)
	}
}

func TestAnimationReturnsToParentAndStops(t *testing.T) {
	var output bytes.Buffer
	renderer := NewRenderer(&output, RenderOptions{
		Animated: true, ASCII: true, Columns: func() int { return 20 },
		Clock: func() time.Time { return time.Unix(100, 0) },
	})
	defer renderer.Close()
	frame := func() string {
		renderer.mu.Lock()
		defer renderer.mu.Unlock()
		frames := strings.Split(output.String(), clearLine)
		return frames[len(frames)-1]
	}
	ctx := WithObserver(t.Context(), "run", renderer.Handle)
	_, _ = Step(ctx, "parent", func(ctx context.Context) (bool, error) {
		_, _ = Step(ctx, "child", func(ctx context.Context) (bool, error) {
			text := frame()
			if !strings.Contains(text, "child") || len(text) > 19 || !strings.ContainsRune("|/-\\", rune(text[0])) {
				t.Errorf("unexpected child frame %q", text)
			}
			return true, nil
		})
		if text := frame(); !strings.Contains(text, "parent") {
			t.Errorf("expected parent frame, got %q", text)
		}
		return true, nil
	})
	renderer.Close()
	select {
	case <-renderer.done:
	default:
		t.Fatal("animation still running")
	}
	if !strings.HasSuffix(output.String(), clearLine) || len(renderer.active) != 0 {
		t.Fatalf("terminal did not clear: %q", output.String())
	}
}
