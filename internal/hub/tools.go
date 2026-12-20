package hub

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

type brokerAuditor struct {
	store storage.Store
	task  tasks.Task
}

func (a brokerAuditor) Record(ctx context.Context, taskID string, call tools.Call) error {
	data, err := json.Marshal(call)
	if err != nil {
		return err
	}
	return a.store.RecordAgentEvents(ctx, taskID, a.task.AttemptID, []tasks.Event{{Kind: tasks.BrokerCall, Step: a.task.Step, Data: data}})
}

// attemptBroker pins grants to the revision being executed.
type attemptBroker struct {
	taskID  string
	catalog workflows.Catalog
	broker  *tools.Broker
}

// CallTool invokes a tool for a profile in the active attempt's revision.
func (s *Hub) CallTool(ctx context.Context, req tools.Request) (tools.Result, error) {
	// Hold the lock only to read the active broker: a tool call can run for
	// minutes and must not block other calls or the end of the attempt.
	s.brokerMu.Lock()
	active := s.broker
	s.brokerMu.Unlock()
	if active == nil || active.taskID != req.TaskID {
		return tools.Result{}, errors.New("task has no active broker")
	}
	req.Grants = active.catalog.Profiles[req.Member].Tools
	return active.broker.Call(ctx, req)
}
