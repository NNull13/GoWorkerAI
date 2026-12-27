package sessions_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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
	h := hub.New(hub.Deps{BrokerFactory: func(c workflows.Catalog, _ tools.Auditor, task tasks.Task) *tools.Broker {
		return tools.New(c, nil, sessions.Auditor{Store: store, Task: task})
	}})
	sess := hubtest.BindTestSession(t, h, task, catalog)
	_, err := h.CallTool(t.Context(), sess, "read", json.RawMessage(`{}`))
	if !errors.Is(err, tools.ErrNotGranted) || len(store.events) != 1 || store.events[0].Kind != tasks.BrokerCall {
		t.Fatalf("error %v events %+v", err, store.events)
	}
	var call tools.Call
	if err = json.Unmarshal(store.events[0].Data, &call); err != nil || call.Result != "denied" {
		t.Fatalf("audit %+v %v", call, err)
	}
}
