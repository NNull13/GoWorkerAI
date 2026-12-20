package hub

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
)

type brokerStore struct {
	storage.Store
	events []tasks.Event
}

func (s *brokerStore) RecordAgentEvents(_ context.Context, _, _ string, events []tasks.Event) error {
	s.events = append(s.events, events...)
	return nil
}
func TestCallToolUsesProfileGrantsAndAuditsDenial(t *testing.T) {
	store := &brokerStore{}
	task := tasks.Task{ID: "task", AttemptID: "attempt"}
	catalog := workflows.Catalog{Profiles: map[string]workflows.Profile{"member": {}}, Tools: []workflows.Tool{{Name: "read", Kind: "script"}}}
	b := tools.New(catalog, nil, brokerAuditor{store: store, task: task})
	h := &Hub{broker: &attemptBroker{taskID: task.ID, catalog: catalog, broker: b}}
	_, err := h.CallTool(context.Background(), tools.Request{TaskID: task.ID, Member: "member", Tool: "read", Grants: []string{"read"}, Input: json.RawMessage(`{}`)})
	if !errors.Is(err, tools.ErrNotGranted) || len(store.events) != 1 || store.events[0].Kind != tasks.BrokerCall {
		t.Fatalf("error %v events %+v", err, store.events)
	}
	var call tools.Call
	if err = json.Unmarshal(store.events[0].Data, &call); err != nil || call.Result != "denied" {
		t.Fatalf("audit %+v %v", call, err)
	}
}
