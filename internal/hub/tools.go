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

// BrokerFactory builds a broker with resources scoped to the supplied attempt.
type BrokerFactory func(workflows.Catalog, tools.Auditor, tasks.Task) *tools.Broker

// attemptBroker pins grants to the revision being executed.
type attemptBroker struct {
	session   AgentSession
	tokenFile string
	catalog   workflows.Catalog
	broker    *tools.Broker
}

// CallTool invokes a tool with the exact live profile's pinned grants.
func (s *Hub) CallTool(ctx context.Context, session AgentSession, tool string, input json.RawMessage) (tools.Result, error) {
	ctx, active, release, err := s.agentOperation(ctx, session)
	if err != nil {
		return tools.Result{}, err
	}
	defer release()
	if active.broker == nil {
		return tools.Result{}, errors.New("task has no active broker")
	}
	return active.broker.Call(ctx, tools.Request{
		TaskID: session.TaskID, Member: session.Profile,
		Grants: active.catalog.Profiles[session.Profile].Tools,
		Tool:   tool, Input: input,
	})
}
