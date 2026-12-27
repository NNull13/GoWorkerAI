// Package hub adapts built-in task tools to a consumer-owned interface.
package hub

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Tasks provides the operations exposed to built-in tools.
type Tasks interface {
	Submit(context.Context, json.RawMessage) (json.RawMessage, error)
	Status(context.Context, json.RawMessage) (json.RawMessage, error)
	Note(context.Context, json.RawMessage) (json.RawMessage, error)
}

// Runner invokes built-in task operations.
type Runner struct{ Tasks Tasks }

// Run invokes the operation named by the catalog definition.
func (r Runner) Run(ctx context.Context, _ string, def workflows.Tool, _ string, input json.RawMessage) ([]byte, bool, error) {
	if r.Tasks == nil {
		return nil, false, errors.New("task operations unavailable")
	}
	var out json.RawMessage
	var err error
	switch def.Name {
	case "task.submit":
		out, err = r.Tasks.Submit(ctx, input)
	case "task.status":
		out, err = r.Tasks.Status(ctx, input)
	case "task.note":
		out, err = r.Tasks.Note(ctx, input)
	default:
		err = errors.New("unknown task operation")
	}
	return out, false, err
}

// Close implements tools.Runner; built-in tools hold no resources.
func (Runner) Close(string) {}
