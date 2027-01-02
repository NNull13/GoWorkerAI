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

// handleAnswer takes the answer to the question of an agent. Whoever requested
// the task knows it, so a scoped token can answer for its own tasks and the ones
// that they launched.
func (s *server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	var req client.AnswerTaskRequest
	if !decode(w, r, &req, client.MaxAnswerTaskBytes) {
		return
	}
	if who := callerOf(r); who.scope != client.ScopeAll {
		own, err := s.hub.RequestedBy(r.Context(), r.PathValue("id"), who.source())
		if err != nil {
			respond(w, nil, err)
			return
		}
		if !own {
			personRequired(w, fmt.Errorf("a person must do this: token %s can only answer for a task it submitted and those below it", who.Name))
			return
		}
	}
	value, err := s.hub.AnswerQuestion(r.Context(), r.PathValue("id"), req.Number, req.Answer)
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
	case client.DecisionApprove, client.DecisionSkip, client.DecisionDone:
		decision = tasks.Approve
	case client.DecisionReject:
		decision = tasks.Reject
	case client.DecisionRequestChanges:
		decision = tasks.RequestChanges
	case "":
		return "", errors.New("decision is required: approve, reject, request_changes, skip or done")
	default:
		return "", fmt.Errorf("unknown decision %q", req.Decision)
	}
	if req.Feedback != "" && decision != tasks.RequestChanges {
		return "", errors.New("feedback is only valid with request_changes")
	}
	if req.Decision != client.DecisionApprove && (len(req.Data) > 0 || req.ConfirmProtected != "") {
		return "", errors.New("data and confirm_protected are only valid with approve")
	}
	return decision, nil
}

// actionAnswer returns what an approval says about its action.
func actionAnswer(req client.DecisionRequest) tasks.ActionAnswer {
	answer := tasks.ActionAnswer{Data: req.Data, ConfirmProtected: req.ConfirmProtected}
	switch req.Decision {
	case client.DecisionSkip:
		answer.Answer = tasks.AnswerSkip
	case client.DecisionDone:
		answer.Answer = tasks.AnswerDone
	}
	return answer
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
	switch decision {
	case tasks.RequestChanges:
		_, err = s.hub.RequestChanges(r.Context(), r.PathValue("id"), req.Hash, req.Feedback)
	case tasks.Approve:
		_, err = s.hub.AnswerAction(r.Context(), r.PathValue("id"), req.Hash, req.Reason, actionAnswer(req))
	default:
		_, err = s.hub.Decide(r.Context(), r.PathValue("id"), req.Hash, decision, req.Reason)
	}
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}
