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
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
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
		{"GET /config/doctor", operate, s.handleDoctor},
		{"POST /config", person, patiently(s.handlePublish)}, // compiles the new tools
		{"POST /config/preview", operate, s.handlePreview},   // reads and changes nothing
		{"POST /decisions/try", operate, handleTryDecision},  // reads and changes nothing
		{"GET /events", operate, s.handleEvents},
		{"GET /hub", operate, s.handleHub},
		{"GET /inbox", operate, s.handleInbox},
		{"GET /providers", operate, s.handleProviders},
		{"GET /models", operate, s.handleModels},
		{"GET /models/{provider}", operate, s.handleModels},
		{"GET /limits", operate, s.handleLimits},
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
		{"GET /tasks/{id}/result", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.hub.Result(r.Context(), r.PathValue("id"))
			respond(w, value, err)
		}},
		{"GET /tasks/{id}/report", operate, s.handleReport},
		{"POST /tasks/{id}/cancel", operate, s.handleCancel}, // only a task the token submitted, without its tree
		{"POST /tasks/{id}/handle", operate, s.handleHandle},
		{"POST /tasks/{id}/deliver", person, s.handleDeliver},
		{"POST /tasks/{id}/resolve", person, s.handleResolve},
		{"POST /tasks/{id}/repin", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.hub.Repin(r.Context(), r.PathValue("id"))
			respond(w, wireTask(value), err)
		}},
		{"POST /tasks/{id}/path", person, s.handleChoosePath},
		{"POST /tasks/{id}/answer", operate, s.handleAnswer}, // only a task below one that the token submitted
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
		{"GET /workflows", operate, func(w http.ResponseWriter, r *http.Request) {
			value, err := s.hub.Workflows(r.Context())
			respond(w, value, err)
		}},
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
		{"POST /tools/try", person, patiently(s.handleToolTry)},
		{"GET /functions", operate, s.handleFunctions},
		{"POST /functions/{name}", person, s.handleSaveFunction},
		{"POST /functions/{name}/discard", person, s.handleDiscardFunction},
		{"POST /functions/{name}/check", person, patiently(s.handleCheckFunction)},
		{"POST /functions/{name}/try", person, patiently(s.handleTryFunction)},
		{"POST /functions/{name}/publish", person, patiently(s.handlePublishFunction)},
		{"POST /languages/{name}/install", person, patiently(s.handleInstallLanguage)},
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
	value, err := s.hub.Apply(r.Context(), req.Config, req.Expected, req.Confirm, req.Repin)
	respond(w, wireRevision(value), err)
}

func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var req client.PreviewConfigRequest
	if !decode(w, r, &req, client.MaxPublishConfigBytes) {
		return
	}
	value, err := s.hub.Preview(r.Context(), req.Config)
	respond(w, wirePreview(value), err)
}

func (s *server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	revision, projects, err := s.hub.DoctorConfig(r.Context())
	result := client.ConfigDoctor{Revision: wireRevision(revision), Projects: make([]client.ProjectDoctor, 0, len(projects))}
	for _, project := range projects {
		result.Projects = append(result.Projects, client.ProjectDoctor(project))
	}
	respond(w, result, err)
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
	if task.Resolves, task.ResolvedBy, err = s.hub.ResolutionLinks(r.Context(), value); err != nil {
		respond(w, nil, err)
		return
	}
	if task.Integration, err = s.hub.Integration(r.Context(), value); err != nil {
		respond(w, nil, err)
		return
	}
	if task.Decisions, task.Question, err = s.hub.Decisions(r.Context(), value); err != nil {
		respond(w, nil, err)
		return
	}
	if task.Answers, task.AnswerNeeded, err = s.hub.Answers(r.Context(), value); err != nil {
		respond(w, nil, err)
		return
	}
	respond(w, task, nil)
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

func (s *server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var req client.ResolveConflictRequest
	if !decode(w, r, &req, client.MaxResolveConflictBytes) {
		return
	}
	value, err := s.hub.ReturnConflict(r.Context(), r.PathValue("id"), req.Into, callerOf(r).source())
	if err != nil {
		respond(w, nil, err)
		return
	}
	task := wireTask(value)
	task.Resolves = value.BaseTaskID
	respond(w, task, nil)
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
	if errors.Is(err, storage.ErrDiskFull) {
		writeJSON(w, http.StatusInsufficientStorage, client.ErrorResponse{Code: "DISK_FULL",
			Message: "The disk is full. Nothing already saved was lost. Free up disk space and try again."})
		return
	}
	if failure, ok := errors.AsType[*fault.Error](err); ok {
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
	case errors.Is(err, delivery.ErrWorkNotSaved):
		problem(w, http.StatusConflict, "WORK_NOT_SAVED", err)
	case errors.Is(err, storage.ErrNotFound):
		problem(w, http.StatusNotFound, "NOT_FOUND", err)
	case errors.Is(err, storage.ErrConflict), errors.Is(err, storage.ErrPaused):
		problem(w, http.StatusConflict, "CONFLICT", err)
	default:
		problem(w, http.StatusInternalServerError, "INTERNAL", err)
	}
}

func useCaseProblem(kind fault.ErrorKind) (status int, code string) {
	switch kind {
	case fault.ExpectRequired:
		return http.StatusBadRequest, "EXPECT_REQUIRED"
	case fault.ConfigInvalid:
		return http.StatusBadRequest, "CONFIG_INVALID"
	case fault.RevisionConflict:
		return http.StatusConflict, "REVISION_CONFLICT"
	case fault.AuthorityConfirmation:
		return http.StatusConflict, "AUTHORITY_CONFIRMATION"
	case fault.InputInvalid:
		return http.StatusBadRequest, "INPUT_INVALID"
	case fault.IdempotencyConflict:
		return http.StatusConflict, "IDEMPOTENCY_CONFLICT"
	case fault.NoActiveConfig:
		return http.StatusBadRequest, "NO_ACTIVE_CONFIG"
	case fault.ReasonRequired:
		return http.StatusBadRequest, "REASON_REQUIRED"
	case fault.EvidenceChanged:
		return http.StatusConflict, "EVIDENCE_CHANGED"
	case fault.PolicyChanged:
		return http.StatusConflict, "POLICY_CHANGED"
	case fault.FeedbackInvalid:
		return http.StatusBadRequest, "FEEDBACK_INVALID"
	case fault.NoteInvalid:
		return http.StatusBadRequest, "NOTE_INVALID"
	case fault.RevisionLimit:
		return http.StatusConflict, "REVISION_LIMIT"
	case fault.RailBlocked:
		return http.StatusConflict, "RAIL_BLOCKED"
	case fault.DeliveryFailed:
		return http.StatusConflict, "DELIVERY_FAILED"
	default:
		return 0, ""
	}
}

func problem(w http.ResponseWriter, status int, code string, err error) {
	body := client.ErrorResponse{Code: code, Message: err.Error()}
	var failure *fault.Error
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
