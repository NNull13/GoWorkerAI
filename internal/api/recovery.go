package api

import (
	"net/http"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func (s *server) handleRecovery(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	value, err := s.hub.Recovery(r.Context(), id)
	result := client.Recovery{Workspace: value.Workspace, HasChanges: value.HasChanges, ChangesError: value.ChangesError, ProcessGroup: value.ProcessGroup, Actions: value.Actions, Reconciled: value.Reconciled}
	result.Events = wireList(value.Events, func(event tasks.Event) client.Event { return wireEvent(event, &id) })
	respond(w, result, err)
}

func (s *server) handleRecoverAction(w http.ResponseWriter, r *http.Request) {
	result, err := s.hub.RecoverAction(r.Context(), r.PathValue("id"), r.PathValue("action"))
	respond(w, client.RecoveryResult{Accepted: err == nil, TaskID: result.Task.ID, Branch: result.Branch, Commit: result.Commit}, err)
}
