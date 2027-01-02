package sessions

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Auditor records the tool calls of an attempt in its task.
type Auditor struct {
	Store storage.Attempts
	Task  tasks.Task
}

func (a Auditor) Record(ctx context.Context, taskID string, call tools.Call) error {
	data, err := json.Marshal(call)
	if err != nil {
		return err
	}
	return a.Store.RecordAgentEvents(ctx, taskID, a.Task.AttemptID, []tasks.Event{{Kind: tasks.BrokerCall, Step: a.Task.Step, Data: data}})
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

// UseTool uses a tool for a step of the workflow itself, which needs no agent
// and no grant: the configuration names the tool in the step.
func (h *Sessions) UseTool(ctx context.Context, task tasks.Task, tool string, input json.RawMessage) (tools.Result, error) {
	broker := h.brokerOf(task)
	if broker == nil {
		return tools.Result{}, errors.New("task has no active broker")
	}
	return broker.Call(ctx, tools.Request{TaskID: task.ID, Grants: []string{tool}, Tool: tool, Input: input})
}

// Destination says where a tool of a step would send input, or nothing when it
// is not known. UseTool with the returned context sends there.
func (h *Sessions) Destination(ctx context.Context, task tasks.Task, tool string, input json.RawMessage) (context.Context, string) {
	broker := h.brokerOf(task)
	if broker == nil {
		return ctx, ""
	}
	return broker.Destination(ctx, tool, input)
}

// brokerOf returns the broker of the running attempt of task, or nil.
func (h *Sessions) brokerOf(task tasks.Task) *tools.Broker {
	h.mu.Lock()
	defer h.mu.Unlock()
	if active := h.brokers[task.AttemptID]; active != nil {
		return active.broker
	}
	return nil
}

// CallTool invokes a tool with the exact live profile's pinned grants.
func (h *Sessions) CallTool(ctx context.Context, session AgentSession, tool string, input json.RawMessage) (tools.Result, error) {
	ctx, active, release, err := h.agentOperation(ctx, session)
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
