// Package api adapts the local control socket HTTP contract to the hub and store.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/NNull13/GoWorkerAI/client"
	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
	"github.com/NNull13/GoWorkerAI/internal/tools"
)

type server struct {
	hub    *hub.Hub
	reader storage.Reader
}

// NewHandler serves the control socket routes using h for mutations and r for queries.
func NewHandler(h *hub.Hub, r storage.Reader) http.Handler {
	s := &server{hub: h, reader: r}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Active(r.Context())
		respond(w, wireRevision(value), err)
	})
	mux.HandleFunc("POST /config", s.handlePublish)
	mux.HandleFunc("GET /events", s.handleEvents)
	mux.HandleFunc("GET /hub", s.handleHub)
	mux.HandleFunc("GET /providers", s.handleProviders)
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.List(r.Context())
		respond(w, wireList(value, wireTask), err)
	})
	mux.HandleFunc("POST /tasks", s.handleSubmit)
	mux.HandleFunc("GET /tasks/{id}", s.handleGetTask)
	mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		value, err := s.reader.Events(r.Context(), id)
		respond(w, wireList(value, func(event tasks.Event) client.Event { return wireEvent(event, &id) }), err)
	})
	mux.HandleFunc("POST /tasks/{id}/cancel", s.handleCancel)
	mux.HandleFunc("POST /tasks/{id}/handle", s.handleHandle)
	mux.HandleFunc("GET /tasks/{id}/recovery", s.handleRecovery)
	mux.HandleFunc("POST /tasks/{id}/recovery/{action}", s.handleRecoverAction)
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Approvals(r.Context())
		respond(w, wireList(value, wireApproval), err)
	})
	mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Approval(r.Context(), r.PathValue("id"))
		respond(w, wireApproval(value), err)
	})
	mux.HandleFunc("POST /approvals/{id}", s.handleDecide)
	mux.HandleFunc("GET /usage", s.handleUsage)
	mux.HandleFunc("GET /team", s.handleTeam)
	mux.HandleFunc("GET /storage", s.handleStorageStats)
	mux.HandleFunc("POST /storage/prune", s.handleStoragePrune)
	mux.HandleFunc("POST /resume", s.handleResume)
	s.registerAgentRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Judge the cleaned path: a raw "/agent/v1/../approvals" must not pass as an agent route.
		if !strings.HasPrefix(path.Clean(r.URL.Path), "/agent/v1/") && hasBearer(r.Header.Values("Authorization")) {
			problem(w, http.StatusForbidden, "FORBIDDEN_AGENT", errors.New("agent credentials cannot access operator routes"))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// hasBearer checks every authorization header before any operator handler runs.
func hasBearer(headers []string) bool {
	for _, header := range headers {
		fields := strings.Fields(header)
		if len(fields) > 0 && strings.EqualFold(fields[0], "bearer") {
			return true
		}
	}
	return false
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
	respond(w, task, nil)
}

func (s *server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var req client.SubmitTaskRequest
	if !decode(w, r, &req, client.MaxSubmitTaskBytes) {
		return
	}
	value, deduplicated, err := s.hub.Submit(r.Context(), storage.Request{
		Workflow: req.Workflow, Project: req.Project, Inputs: req.Inputs, Key: req.Key,
	})
	result := wireTask(value)
	result.Deduplicated = deduplicated
	respond(w, result, err)
}

// decideRequest is the body of POST /approvals/{id}. Older callers send only
// approve; newer ones send decision, and may send both if they agree.
type decideRequest struct {
	Approve  *bool  `json:"approve"`
	Decision string `json:"decision"`
	Hash     string `json:"hash"`
	Reason   string `json:"reason"`
	Feedback string `json:"feedback"`
}

// decision resolves the request into one decision. With neither field the
// request rejects, as it always has.
func (r decideRequest) decision() (tasks.Decision, error) {
	var decision tasks.Decision
	switch client.Decision(r.Decision) {
	case "":
		decision = tasks.Reject
		if r.Approve != nil && *r.Approve {
			decision = tasks.Approve
		}
		if r.Feedback != "" {
			return "", errors.New("feedback is only valid with request_changes")
		}
		return decision, nil
	case client.DecisionApprove:
		decision = tasks.Approve
	case client.DecisionReject:
		decision = tasks.Reject
	case client.DecisionRequestChanges:
		decision = tasks.RequestChanges
	default:
		return "", fmt.Errorf("unknown decision %q", r.Decision)
	}
	// approve: true means approve and approve: false means reject, as before decision existed.
	if r.Approve != nil && (*r.Approve && decision != tasks.Approve || !*r.Approve && decision != tasks.Reject) {
		return "", errors.New("approve and decision disagree")
	}
	if r.Feedback != "" && decision != tasks.RequestChanges {
		return "", errors.New("feedback is only valid with request_changes")
	}
	return decision, nil
}

func (s *server) handleDecide(w http.ResponseWriter, r *http.Request) {
	var req decideRequest
	if !decode(w, r, &req, client.MaxDecideApprovalBytes) {
		return
	}
	decision, err := req.decision()
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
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

func (s *server) handleUsage(w http.ResponseWriter, r *http.Request) {
	days, err := usageDays(r.URL.Query())
	if err != nil {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", err)
		return
	}
	report, err := s.hub.Usage(r.Context(), days)
	respond(w, wireUsage(report), err)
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

func (s *server) handleResume(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force")
	if force != "" && force != "true" {
		problem(w, http.StatusBadRequest, "INVALID_REQUEST", errors.New("force must be true"))
		return
	}
	err := s.hub.ResumeRecovery(r.Context(), force == "true")
	respond(w, client.ResumeResult{Resumed: err == nil}, err)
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
	var failure *hub.Error
	if errors.As(err, &failure) {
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
	default:
		return 0, ""
	}
}

func problem(w http.ResponseWriter, status int, code string, err error) {
	body := client.ErrorResponse{Code: code, Message: err.Error()}
	var failure *hub.Error
	if code == "AUTHORITY_CONFIRMATION" && errors.As(err, &failure) {
		body.Changes = failure.Changes
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
