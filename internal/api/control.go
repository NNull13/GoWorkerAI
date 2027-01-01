package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func (s *server) handleDecideStart(w http.ResponseWriter, r *http.Request) {
	var req client.StartDecisionRequest
	if !decode(w, r, &req, client.MaxStartDecisionBytes) {
		return
	}
	decision, err := decisionOf(client.DecisionRequest{Decision: req.Decision})
	if err == nil && (req.Decision == client.DecisionSkip || req.Decision == client.DecisionDone) {
		err = fmt.Errorf("unknown decision %q", req.Decision)
	}
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	value, err := s.hub.DecideStart(r.Context(), r.PathValue("id"), decision, req.Reason)
	respond(w, wireTask(value), err)
}

func (s *server) handleStartApproval(w http.ResponseWriter, r *http.Request) {
	var req client.StartApproval
	if !decode(w, r, &req, client.MaxStartDecisionBytes) {
		return
	}
	respond(w, req, s.hub.SetStartApproval(r.Context(), req.On))
}

func (s *server) handlePause(w http.ResponseWriter, r *http.Request) {
	err := s.hub.Pause(r.Context(), r.URL.Query().Get("reason"))
	respond(w, client.PauseResult{Paused: err == nil}, err)
}

func (s *server) handleResume(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force")
	if force != "" && force != "true" {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("force must be true"))
		return
	}
	err := s.hub.ResumeRecovery(r.Context(), force == "true")
	result := client.ResumeResult{Resumed: err == nil}
	if err == nil {
		var status storage.HubStatus
		status, err = s.reader.HubStatus(r.Context())
		result.Held = wireHeld(status.Held)
	}
	respond(w, result, err)
}

func (s *server) handleAutonomyPause(w http.ResponseWriter, r *http.Request) {
	err := s.hub.PauseAutonomy(r.Context(), r.URL.Query().Get("reason"))
	respond(w, client.AutonomyResult{Paused: true}, err)
}

func (s *server) handleAutonomyResume(w http.ResponseWriter, r *http.Request) {
	respond(w, client.AutonomyResult{}, s.hub.ResumeAutonomy(r.Context()))
}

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
