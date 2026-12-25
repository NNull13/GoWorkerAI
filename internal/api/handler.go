// Package api adapts the local control socket HTTP contract to the hub and store.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
)

type server struct {
	hub           *hub.Hub
	reader        storage.Reader
	operatorToken []byte
	stop          func()
	webhooks      func(context.Context) (client.Webhooks, error)
}

// Option adjusts a handler built by NewHandler.
type Option func(*server)

// WithShutdown gives POST /shutdown the function that ends the daemon. It must
// be the same path that a stop signal takes. Without it the route is refused.
func WithShutdown(stop func()) Option {
	return func(s *server) { s.stop = stop }
}

// WithWebhooks gives GET /webhooks what the port of the webhooks is doing.
// Without it the route says that nothing listens.
func WithWebhooks(status func(context.Context) (client.Webhooks, error)) Option {
	return func(s *server) { s.webhooks = status }
}

// NewHandler serves the control socket routes using h for mutations and r for queries.
// Every operator route requires operatorToken, or a scoped token that the route
// accepts, as a bearer token. An empty operatorToken matches no request.
// Agent routes under /agent/v1/ authenticate with per-attempt agent tokens instead.
func NewHandler(h *hub.Hub, r storage.Reader, operatorToken string, options ...Option) http.Handler {
	s := &server{hub: h, reader: r, operatorToken: []byte(operatorToken)}
	for _, option := range options {
		option(s)
	}
	mux := http.NewServeMux()
	// The guard wraps each matched operator handler, so authorization follows
	// the route the mux dispatches to, however the request path is encoded.
	for _, route := range s.operatorRoutes() {
		mux.HandleFunc(route.pattern, s.requireOperator(route.scope, route.handler))
	}
	s.registerAgentRoutes(mux)
	return mux
}

// operatorRoute is one operator route with the scope its caller needs.
type operatorRoute struct {
	pattern string
	scope   string
	handler http.HandlerFunc
}

// operatorRoutes lists every operator route. It is the only place that says
// what a scoped token may do: it may read everything, and a route that needs
// client.ScopeAll is for a person. A handler narrows client.ScopeOperate
// further where the table says so.
func (s *server) operatorRoutes() []operatorRoute {
	const (
		operate = client.ScopeOperate
		person  = client.ScopeAll
	)
	return []operatorRoute{
		{"GET /config", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.reader.Active(r.Context())
			respond(w, wireRevision(value), err)
		}},
		{"POST /config", person, s.handlePublish},
		{"POST /decisions/try", operate, handleTryDecision}, // reads and changes nothing
		{"GET /events", operate, s.handleEvents},
		{"GET /hub", operate, s.handleHub},
		{"GET /inbox", operate, s.handleInbox},
		{"GET /providers", operate, s.handleProviders},
		{"GET /tasks", operate, s.handleListTasks},
		{"POST /tasks", operate, s.handleSubmit},
		{"GET /tasks/{id}", operate, s.handleGetTask},
		{"GET /tasks/{id}/events", operate, func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			value, err := s.reader.Events(r.Context(), id)
			events := wireList(value, func(event tasks.Event) client.Event { return wireEvent(event, &id) })
			respond(w, client.EventList{Events: events}, err)
		}},
		{"GET /tasks/{id}/diff", operate, s.handleTaskDiff},
		{"GET /tasks/{id}/logs", operate, s.handleTaskLogs},
		{"GET /tasks/{id}/report", operate, s.handleReport},
		{"POST /tasks/{id}/cancel", operate, s.handleCancel}, // only a task the token submitted, without its tree
		{"POST /tasks/{id}/handle", operate, s.handleHandle},
		{"POST /tasks/{id}/deliver", person, s.handleDeliver},
		{"POST /tasks/{id}/repin", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.hub.Repin(r.Context(), r.PathValue("id"))
			respond(w, wireTask(value), err)
		}},
		{"POST /tasks/{id}/path", person, s.handleChoosePath},
		{"POST /tasks/{id}/start", person, s.handleDecideStart},
		{"GET /tasks/{id}/recovery", operate, s.handleRecovery},
		{"POST /tasks/{id}/recovery/{action}", person, s.handleRecoverAction},
		{"GET /approvals", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.hub.PendingApprovals(r.Context())
			respond(w, client.ApprovalList{Approvals: wireList(value, wireApproval)}, err)
		}},
		{"GET /approvals/{id}", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.reader.Approval(r.Context(), r.PathValue("id"))
			respond(w, wireApproval(value), err)
		}},
		{"POST /approvals/{id}", operate, s.handleDecide}, // only request_changes; approve and reject are for a person
		{"GET /usage", operate, s.handleUsage},
		{"GET /team", operate, s.handleTeam},
		{"GET /team/work", operate, s.handleTeamWork},
		{"GET /storage", operate, s.handleStorageStats},
		{"POST /storage/prune", person, s.handleStoragePrune},
		{"POST /shutdown", person, s.handleShutdown},
		{"POST /pause", person, s.handlePause},
		{"POST /resume", person, s.handleResume},
		{"POST /autonomy/pause", person, s.handleAutonomyPause},
		{"POST /autonomy/resume", person, s.handleAutonomyResume},
		{"POST /start-approval", person, s.handleStartApproval},
		{"GET /triggers", operate, s.handleTriggers},
		{"POST /triggers/try", person, s.handleTriggerTry},
		{"POST /tools/try", person, s.handleToolTry},
		{"GET /secrets", operate, s.handleSecrets},
		{"POST /secrets/{name}", person, s.handleSetSecret},
		{"POST /triggers/{id}/fire", operate, s.handleTriggerFire},
		{"POST /triggers/{id}/start", person, s.handleTriggerStart},
		{"POST /triggers/{id}/password", person, s.handleTriggerPassword},
		{"POST /triggers/{id}/key", person, s.handleTriggerKey},
		{"GET /webhooks", operate, s.handleWebhooks},
		{"POST /triggers/{id}/pause", person, s.handleTriggerPause(true)},
		{"POST /triggers/{id}/resume", person, s.handleTriggerPause(false)},
		{"GET /whoami", operate, s.handleWhoAmI},
		{"GET /tokens", operate, s.handleTokens},
		{"POST /tokens", person, s.handleCreateToken},
		{"POST /tokens/{name}/revoke", person, s.handleRevokeToken},
	}
}

// handleShutdown answers first and then ends the daemon, so the caller gets
// its answer before the server stops taking requests.
func (s *server) handleShutdown(w http.ResponseWriter, _ *http.Request) {
	if s.stop == nil {
		problem(w, http.StatusNotImplemented, "SHUTDOWN_UNAVAILABLE", errors.New("this daemon cannot be stopped from the socket"))
		return
	}
	respond(w, client.Acceptance{Accepted: true}, nil)
	s.stop()
}

func (s *server) handlePublish(w http.ResponseWriter, r *http.Request) {
	var req client.PublishConfigRequest
	if !decode(w, r, &req, client.MaxPublishConfigBytes) {
		return
	}
	value, err := s.hub.Publish(r.Context(), req.Config, req.Expected, req.Confirm)
	respond(w, wireRevision(value), err)
}

func (s *server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	value, err := s.reader.Get(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	steps, err := s.reader.TaskSteps(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	children, err := s.reader.Children(r.Context(), id)
	if err != nil {
		respond(w, nil, err)
		return
	}
	task := wireTask(value)
	task.Steps = wireTaskSteps(steps)
	task.Children = children
	if task.Integration, err = s.hub.Integration(r.Context(), value); err != nil {
		respond(w, nil, err)
		return
	}
	if task.Decisions, task.Question, err = s.hub.Decisions(r.Context(), value); err != nil {
		respond(w, nil, err)
		return
	}
	respond(w, task, nil)
}

func (s *server) handleChoosePath(w http.ResponseWriter, r *http.Request) {
	var req client.ChoosePathRequest
	if !decode(w, r, &req, client.MaxChoosePathBytes) {
		return
	}
	value, err := s.hub.ChoosePath(r.Context(), r.PathValue("id"), req.Decision, req.Path)
	respond(w, wireTask(value), err)
}

func (s *server) handleDecideStart(w http.ResponseWriter, r *http.Request) {
	var req client.StartDecisionRequest
	if !decode(w, r, &req, client.MaxStartDecisionBytes) {
		return
	}
	decision, err := decisionOf(client.DecisionRequest{Decision: req.Decision})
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

func handleTryDecision(w http.ResponseWriter, r *http.Request) {
	var req client.TryDecisionRequest
	if !decode(w, r, &req, client.MaxTryDecisionBytes) {
		return
	}
	value, err := hub.TryDecision(req.Decision, req.Values)
	respond(w, value, err)
}

func (s *server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var req client.SubmitTaskRequest
	if !decode(w, r, &req, client.MaxSubmitTaskBytes) {
		return
	}
	value, deduplicated, err := s.hub.Submit(r.Context(), storage.Request{
		Workflow: req.Workflow, Project: req.Project, Inputs: req.Inputs, Key: req.Key, Source: callerOf(r).source(),
		BaseTaskID: req.BaseTask, Acceptance: req.Acceptance,
	})
	result := wireTask(value)
	result.Deduplicated = deduplicated
	respond(w, result, err)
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

func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	tree := r.URL.Query().Get("tree")
	if tree != "" && tree != "true" {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("tree must be true"))
		return
	}
	if who := callerOf(r); who.scope != client.ScopeAll {
		task, err := s.reader.Get(r.Context(), r.PathValue("id"))
		if err != nil {
			respond(w, nil, err)
			return
		}
		if tree == "true" || task.Source != who.source() {
			personRequired(w, fmt.Errorf("a person must do this: token %s can only cancel a task it submitted, without the tasks below it", who.Name))
			return
		}
	}
	if tree == "true" {
		cancelled, err := s.hub.CancelTree(r.Context(), r.PathValue("id"))
		respond(w, client.Acceptance{Accepted: err == nil, Cancelled: cancelled}, err)
		return
	}
	err := s.hub.Cancel(r.Context(), r.PathValue("id"))
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

func (s *server) handleHandle(w http.ResponseWriter, r *http.Request) {
	var req client.HandleTaskRequest
	if !decode(w, r, &req, client.MaxHandleTaskBytes) {
		return
	}
	err := s.hub.Handle(r.Context(), r.PathValue("id"), req.Note)
	respond(w, client.Acceptance{Accepted: err == nil}, err)
}

func (s *server) handleDeliver(w http.ResponseWriter, r *http.Request) {
	var req client.DeliverTaskRequest
	if !decode(w, r, &req, client.MaxDeliverTaskBytes) {
		return
	}
	// The project check may outlast the server's read deadline, which would
	// cancel the request.
	if err := http.NewResponseController(w).SetReadDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		respond(w, nil, err)
		return
	}
	value, err := s.hub.Deliver(r.Context(), r.PathValue("id"), req)
	respond(w, value, err)
}

func (s *server) handleUsage(w http.ResponseWriter, r *http.Request) {
	days, err := usageDays(r.URL.Query())
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	report, err := s.hub.Usage(r.Context(), days)
	respond(w, wireUsage(report), err)
}

func (s *server) handleTeamWork(w http.ResponseWriter, r *http.Request) {
	days, err := usageDays(r.URL.Query())
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	work, err := s.hub.TeamWork(r.Context(), days)
	respond(w, work, err)
}

// usageDays reads the optional days parameter. Zero means the hub default.
func usageDays(query url.Values) (int, error) {
	for key := range query {
		if key != "days" {
			return 0, fmt.Errorf("unknown query parameter %q", key)
		}
	}
	values := query["days"]
	if len(values) == 0 {
		return 0, nil
	}
	if len(values) != 1 {
		return 0, errors.New(`duplicate query parameter "days"`)
	}
	days, err := strconv.Atoi(values[0])
	if err != nil || days < 1 {
		return 0, errors.New("days must be a positive integer")
	}
	return days, nil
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

func decode(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(dst)
	if err == nil {
		if err = d.Decode(new(any)); errors.Is(err, io.EOF) {
			return true
		}
		err = errors.New("expected a single JSON request")
	}
	problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
	return false
}

func respond(w http.ResponseWriter, value any, err error) {
	if failure, ok := errors.AsType[*hub.Error](err); ok {
		if status, code := useCaseProblem(failure.Kind); code != "" {
			problem(w, status, code, err)
			return
		}
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, value)
	case errors.Is(err, tools.ErrNotGranted), errors.Is(err, tools.ErrNeedsApproval):
		problem(w, http.StatusForbidden, "TOOL_DENIED", err)
	case errors.Is(err, tools.ErrInvalidInput):
		problem(w, http.StatusBadRequest, "TOOL_INVALID_INPUT", err)
	case errors.Is(err, tools.ErrUnknownTool):
		problem(w, http.StatusNotFound, "TOOL_NOT_FOUND", err)
	case errors.Is(err, tools.ErrTimeout):
		problem(w, http.StatusGatewayTimeout, "TOOL_TIMEOUT", err)
	case errors.Is(err, storage.ErrTriggerLimit):
		problem(w, http.StatusTooManyRequests, "TRIGGER_LIMIT", err)
	case errors.Is(err, storage.ErrTriggerPaused):
		problem(w, http.StatusConflict, "TRIGGER_PAUSED", err)
	case errors.Is(err, storage.ErrAutonomyPaused):
		problem(w, http.StatusConflict, "AUTONOMY_PAUSED", err)
	case errors.Is(err, storage.ErrNotFound):
		problem(w, http.StatusNotFound, "NOT_FOUND", err)
	case errors.Is(err, storage.ErrConflict), errors.Is(err, storage.ErrPaused):
		problem(w, http.StatusConflict, "CONFLICT", err)
	default:
		problem(w, http.StatusInternalServerError, "INTERNAL", err)
	}
}

func useCaseProblem(kind hub.ErrorKind) (status int, code string) {
	switch kind {
	case hub.ExpectRequired:
		return http.StatusBadRequest, "EXPECT_REQUIRED"
	case hub.ConfigInvalid:
		return http.StatusBadRequest, "CONFIG_INVALID"
	case hub.RevisionConflict:
		return http.StatusConflict, "REVISION_CONFLICT"
	case hub.AuthorityConfirmation:
		return http.StatusConflict, "AUTHORITY_CONFIRMATION"
	case hub.InputInvalid:
		return http.StatusBadRequest, "INPUT_INVALID"
	case hub.IdempotencyConflict:
		return http.StatusConflict, "IDEMPOTENCY_CONFLICT"
	case hub.NoActiveConfig:
		return http.StatusBadRequest, "NO_ACTIVE_CONFIG"
	case hub.ReasonRequired:
		return http.StatusBadRequest, "REASON_REQUIRED"
	case hub.EvidenceChanged:
		return http.StatusConflict, "EVIDENCE_CHANGED"
	case hub.PolicyChanged:
		return http.StatusConflict, "POLICY_CHANGED"
	case hub.FeedbackInvalid:
		return http.StatusBadRequest, "FEEDBACK_INVALID"
	case hub.NoteInvalid:
		return http.StatusBadRequest, "NOTE_INVALID"
	case hub.RevisionLimit:
		return http.StatusConflict, "REVISION_LIMIT"
	case hub.RailBlocked:
		return http.StatusConflict, "RAIL_BLOCKED"
	case hub.DeliveryFailed:
		return http.StatusConflict, "DELIVERY_FAILED"
	default:
		return 0, ""
	}
}

func problem(w http.ResponseWriter, status int, code string, err error) {
	body := client.ErrorResponse{Code: code, Message: err.Error()}
	var failure *hub.Error
	if code == "AUTHORITY_CONFIRMATION" && errors.As(err, &failure) {
		body.Changes, body.Stops = failure.Changes, failure.Stops
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (s *server) handleReport(w http.ResponseWriter, r *http.Request) {
	report, err := s.hub.Report(r.Context(), r.PathValue("id"))
	respond(w, report, err)
}
