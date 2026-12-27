package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/reading"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func (s *server) handleChoosePath(w http.ResponseWriter, r *http.Request) {
	var req client.ChoosePathRequest
	if !decode(w, r, &req, client.MaxChoosePathBytes) {
		return
	}
	value, err := s.hub.ChoosePath(r.Context(), r.PathValue("id"), req.Decision, req.Path)
	respond(w, wireTask(value), err)
}

func handleTryDecision(w http.ResponseWriter, r *http.Request) {
	var req client.TryDecisionRequest
	if !decode(w, r, &req, client.MaxTryDecisionBytes) {
		return
	}
	value, err := reading.TryDecision(req.Decision, req.Values)
	respond(w, value, err)
}

// decisionOf returns the decision that req asks for. A request that names none
// is an error, never a rejection.
func decisionOf(req client.DecisionRequest) (tasks.Decision, error) {
	var decision tasks.Decision
	switch req.Decision {
	case client.DecisionApprove:
		decision = tasks.Approve
	case client.DecisionReject:
		decision = tasks.Reject
	case client.DecisionRequestChanges:
		decision = tasks.RequestChanges
	case "":
		return "", errors.New("decision is required: approve, reject or request_changes")
	default:
		return "", fmt.Errorf("unknown decision %q", req.Decision)
	}
	if req.Feedback != "" && decision != tasks.RequestChanges {
		return "", errors.New("feedback is only valid with request_changes")
	}
	return decision, nil
}

func (s *server) handleDecide(w http.ResponseWriter, r *http.Request) {
	var req client.DecisionRequest
	if !decode(w, r, &req, client.MaxDecideApprovalBytes) {
		return
	}
	decision, err := decisionOf(req)
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	if decision != tasks.RequestChanges && !allow(w, r, client.ScopeAll) {
		return
	}
	if decision == tasks.RequestChanges {
		_, err = s.hub.RequestChanges(r.Context(), r.PathValue("id"), req.Hash, req.Feedback)
	} else {
		_, err = s.hub.Decide(r.Context(), r.PathValue("id"), req.Hash, decision, req.Reason)
	}
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}
