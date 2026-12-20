package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/NNull13/GoWorkerAI/internal/hub"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

type publishRequest struct {
	Expected string          `json:"expected"`
	Config   json.RawMessage `json:"config"`
	Confirm  bool            `json:"confirm"`
}

type submitRequest struct {
	Workflow string          `json:"workflow"`
	Project  string          `json:"project"`
	Inputs   json.RawMessage `json:"inputs"`
	Key      string          `json:"key,omitempty"`
}

type decisionRequest struct {
	Approve bool   `json:"approve"`
	Hash    string `json:"hash"`
	Reason  string `json:"reason"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type server struct {
	hub    *hub.Hub
	reader storage.Reader
}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Active(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("POST /config", s.handlePublish)
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.List(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("POST /tasks", s.handleSubmit)
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Get(r.Context(), r.PathValue("id"))
		respond(w, value, err)
	})
	mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Events(r.Context(), r.PathValue("id"))
		respond(w, value, err)
	})
	mux.HandleFunc("POST /tasks/{id}/cancel", s.handleCancel)
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Approvals(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.reader.Approval(r.Context(), r.PathValue("id"))
		respond(w, value, err)
	})
	mux.HandleFunc("POST /approvals/{id}", s.handleDecide)
	mux.HandleFunc("POST /resume", s.handleResume)
	return mux
}

func (s *server) handlePublish(w http.ResponseWriter, r *http.Request) {
	var req publishRequest
	if !decode(w, r, &req, 2<<20) {
		return
	}
	value, err := s.hub.Publish(r.Context(), req.Config, req.Expected, req.Confirm)
	respond(w, value, err)
}

func (s *server) handleSubmit(w http.ResponseWriter, r *http.Request) {
	var req submitRequest
	if !decode(w, r, &req, 128<<10) {
		return
	}
	value, deduplicated, err := s.hub.Submit(r.Context(), storage.Request{
		Workflow: req.Workflow, Project: req.Project, Inputs: req.Inputs, Key: req.Key,
	})
	value.Deduplicated = deduplicated
	respond(w, value, err)
}

func (s *server) handleDecide(w http.ResponseWriter, r *http.Request) {
	var req decisionRequest
	if !decode(w, r, &req, 32<<10) {
		return
	}
	decision := tasks.Reject
	if req.Approve {
		decision = tasks.Approve
	}
	_, err := s.hub.Decide(r.Context(), r.PathValue("id"), req.Hash, decision, req.Reason)
	respond(w, map[string]bool{"accepted": err == nil}, err)
}

func (s *server) handleCancel(w http.ResponseWriter, r *http.Request) {
	err := s.hub.Cancel(r.Context(), r.PathValue("id"))
	respond(w, map[string]bool{"accepted": err == nil}, err)
}

func (s *server) handleResume(w http.ResponseWriter, r *http.Request) {
	err := s.hub.Resume(r.Context())
	respond(w, map[string]bool{"resumed": err == nil}, err)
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
	default:
		return 0, ""
	}
}

func problem(w http.ResponseWriter, status int, code string, err error) {
	writeJSON(w, status, apiError{Code: code, Message: err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
