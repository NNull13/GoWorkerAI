package hub

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type tasks struct{}

func (tasks) Submit(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`1`), nil
}

func (tasks) Status(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`2`), nil
}

func (tasks) Note(context.Context, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`3`), nil
}

func TestRunner(t *testing.T) {
	for name, want := range map[string]string{"task.submit": "1", "task.status": "2", "task.note": "3"} {
		out, _, err := (Runner{Tasks: tasks{}}).Run(context.Background(), "", workflows.Tool{Name: name}, "", nil)
		if err != nil || string(out) != want {
			t.Fatalf("%s: %s %v", name, out, err)
		}
	}
}
