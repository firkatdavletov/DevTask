// Package progress emits operation-local events independently of the terminal.
package progress

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
)

type Event struct {
	Kind, Operation, Stage, Status, Message string
	Details                                 map[string]any
}

type Observer func(Event)

type execution struct {
	operation string
	observer  Observer
}

type executionKey struct{}
type stepKey struct{}

func WithObserver(ctx context.Context, operation string, observer Observer) context.Context {
	return context.WithValue(ctx, executionKey{}, execution{operation, observer})
}

func Emit(ctx context.Context, event Event) {
	execution, _ := ctx.Value(executionKey{}).(execution)
	if execution.observer == nil {
		return
	}
	if event.Kind == "" {
		event.Kind = "progress"
	}
	event.Operation = execution.operation
	execution.observer(event)
}

// Step pairs a start with exactly one terminal event and scopes its ID to the
// action's context so nested steps can refer to it.
func Step[T any](ctx context.Context, name string, action func(context.Context) (T, error)) (T, error) {
	var id [16]byte
	rand.Read(id[:])
	id[6] = (id[6] & 0x0f) | 0x40 // UUIDv4
	id[8] = (id[8] & 0x3f) | 0x80
	stepID := hex.EncodeToString(id[:])
	parent := ctx.Value(stepKey{})
	event := func(status string) {
		Emit(ctx, Event{Kind: "step", Status: status, Details: map[string]any{
			"step_id": stepID, "parent_id": parent, "name": name,
		}})
	}
	event("started")
	status := "failed"
	defer func() { event(status) }()
	result, err := action(context.WithValue(ctx, stepKey{}, stepID))
	switch {
	case err == nil:
		status = "completed"
	case errors.Is(err, context.Canceled):
		status = "interrupted"
	}
	return result, err
}
