package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/NNull13/GoWorkerAI/internal/config"
	"github.com/NNull13/GoWorkerAI/internal/runtime"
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

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.db.Active(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("POST /config", s.publish)
	mux.HandleFunc("GET /tasks", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.db.List(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("POST /tasks", s.submit)
	mux.HandleFunc("GET /tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.db.Get(r.Context(), r.PathValue("id"))
		respond(w, value, err)
	})
	mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.db.Events(r.Context(), r.PathValue("id"))
		respond(w, value, err)
	})
	mux.HandleFunc("POST /tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		err := s.db.Cancel(r.Context(), id)
		if err == nil {
			s.stopTask(id)
			s.signal()
		}
		respond(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("GET /approvals", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.db.Approvals(r.Context())
		respond(w, value, err)
	})
	mux.HandleFunc("GET /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		value, err := s.db.Approval(r.Context(), r.PathValue("id"))
		respond(w, value, err)
	})
	mux.HandleFunc("POST /approvals/{id}", s.decide)
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		err := s.db.Resume(r.Context())
		if err == nil {
			s.signal()
		}
		respond(w, map[string]bool{"resumed": err == nil}, err)
	})
	return mux
}

func (s *server) publish(w http.ResponseWriter, r *http.Request) {
	var req publishRequest
	if !decode(w, r, &req, 2<<20) {
		return
	}
	if req.Expected == "" {
		problem(w, http.StatusBadRequest, "EXPECT_REQUIRED", errors.New("provide the expected active revision or none"))
		return
	}
	next, err := config.Parse(req.Config, knownAdapters)
	if err != nil {
		problem(w, http.StatusBadRequest, "CONFIG_INVALID", err)
		return
	}
	s.policy.Lock()
	defer s.policy.Unlock()
	ctx := r.Context()
	active, err := s.db.Active(ctx)
	switch {
	case err == nil:
		if active.ID != req.Expected {
			problem(w, http.StatusConflict, "REVISION_CONFLICT", runtime.ErrConflict)
			return
		}
		prior, err := config.Parse(active.Data, knownAdapters)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if changed := authorityChanges(prior, next); len(changed) > 0 && !req.Confirm {
			problem(w, http.StatusConflict, "AUTHORITY_CONFIRMATION", fmt.Errorf("authority changed in %s; review the manifest and apply with --yes", strings.Join(changed, ", ")))
			return
		}
	case errors.Is(err, runtime.ErrNotFound):
		if req.Expected != "none" {
			problem(w, http.StatusConflict, "REVISION_CONFLICT", runtime.ErrConflict)
			return
		}
	default:
		respond(w, nil, err)
		return
	}
	data, err := next.Canonical(knownAdapters)
	if err != nil {
		problem(w, http.StatusBadRequest, "CONFIG_INVALID", err)
		return
	}
	value, err := s.db.Publish(ctx, req.Expected, data)
	if errors.Is(err, runtime.ErrConflict) {
		problem(w, http.StatusConflict, "REVISION_CONFLICT", err)
		return
	}
	respond(w, value, err)
}

func (s *server) submit(w http.ResponseWriter, r *http.Request) {
	var req submitRequest
	if !decode(w, r, &req, 128<<10) {
		return
	}
	if req.Workflow == "" || req.Project == "" || len(req.Key) > 128 {
		problem(w, http.StatusBadRequest, "INPUT_INVALID", errors.New("workflow and project are required and key must be at most 128 bytes"))
		return
	}
	inputs, err := canonicalInputs(req.Inputs)
	if err != nil {
		problem(w, http.StatusBadRequest, "INPUT_INVALID", err)
		return
	}
	req.Inputs = inputs
	sig := hashJSON([]any{req.Workflow, req.Project, inputs})
	ctx := r.Context()
	if req.Key != "" {
		value, err := s.db.Existing(ctx, req.Key, sig)
		if err == nil {
			respond(w, value, nil)
			return
		}
		if !errors.Is(err, runtime.ErrNotFound) {
			problem(w, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err)
			return
		}
	}
	active, err := s.db.Active(ctx)
	if errors.Is(err, runtime.ErrNotFound) {
		problem(w, http.StatusBadRequest, "NO_ACTIVE_CONFIG", err)
		return
	}
	if err != nil {
		respond(w, nil, err)
		return
	}
	cfg, err := config.Parse(active.Data, knownAdapters)
	if err != nil {
		respond(w, nil, err)
		return
	}
	workflow, ok := cfg.Workflows[req.Workflow]
	if !ok || !contains(workflow.Projects, req.Project) {
		problem(w, http.StatusBadRequest, "INPUT_INVALID", errors.New("workflow or allowed project not found"))
		return
	}
	inputs, err = workflow.ValidateInputs(inputs)
	if err != nil {
		problem(w, http.StatusBadRequest, "INPUT_INVALID", err)
		return
	}
	value, err := s.db.Submit(ctx, active.ID, runtime.Request{
		Workflow: req.Workflow, Project: req.Project, Inputs: inputs, Key: req.Key, Signature: sig,
	})
	if err == nil {
		s.signal()
	}
	respond(w, value, err)
}

func (s *server) decide(w http.ResponseWriter, r *http.Request) {
	var req decisionRequest
	if !decode(w, r, &req, 32<<10) {
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	if !req.Approve && strings.TrimSpace(req.Reason) == "" {
		problem(w, http.StatusBadRequest, "REASON_REQUIRED", errors.New("give a reason to reject an approval"))
		return
	}
	if req.Approve {
		s.policy.Lock()
		defer s.policy.Unlock()
		item, err := s.db.Approval(ctx, id)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if item.Hash != req.Hash {
			problem(w, http.StatusConflict, "EVIDENCE_CHANGED", runtime.ErrConflict)
			return
		}
		var subject approvalSubject
		if err := json.Unmarshal(item.Subject, &subject); err != nil {
			respond(w, nil, err)
			return
		}
		task, err := s.db.Get(ctx, item.TaskID)
		if err != nil {
			respond(w, nil, err)
			return
		}
		ok, err := s.policyMatches(ctx, task, subject.Policy)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if !ok {
			err := s.db.Supersede(ctx, id, item.Hash)
			if err != nil {
				respond(w, nil, err)
				return
			}
			s.signal()
			problem(w, http.StatusConflict, "POLICY_CHANGED", errors.New("approval superseded because authority changed"))
			return
		}
		workspace := filepath.Join(s.dir, "workspaces", task.ID)
		artifacts := filepath.Join(s.dir, "artifacts", task.ID)
		base, err := baseCommit(ctx, workspace, artifacts, false)
		if err != nil {
			respond(w, nil, err)
			return
		}
		snapshot, _, err := workspaceEvidence(ctx, workspace, artifacts, base)
		if err != nil || snapshot != subject.Snapshot {
			problem(w, http.StatusConflict, "EVIDENCE_CHANGED", errors.New("workspace no longer matches the approval evidence; cancel and submit again"))
			return
		}
	}
	err := s.db.Decide(ctx, id, req.Hash, req.Approve, req.Reason)
	if err == nil {
		s.signal()
	}
	respond(w, map[string]bool{"accepted": err == nil}, err)
}

func (s *server) activeConfig(ctx context.Context) (config.Config, error) {
	revision, err := s.db.Active(ctx)
	if err != nil {
		return config.Config{}, err
	}
	return config.Parse(revision.Data, knownAdapters)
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

func canonicalInputs(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage("{}"), nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("inputs must be a JSON object")
	}
	obj := make(map[string]any)
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := k.(string)
		if _, duplicate := obj[key]; duplicate || !ok {
			return nil, fmt.Errorf("invalid or duplicate input key %q", k)
		}
		var value any
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		switch value.(type) {
		case string, bool:
		case json.Number:
			number := value.(json.Number)
			n, err := number.Int64()
			if err != nil {
				return nil, fmt.Errorf("input %q must use an integer", key)
			}
			value = n
		default:
			return nil, fmt.Errorf("input %q must be a string, integer, or boolean", key)
		}
		obj[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	return json.Marshal(obj)
}

func respond(w http.ResponseWriter, value any, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, value)
	case errors.Is(err, runtime.ErrNotFound):
		problem(w, http.StatusNotFound, "NOT_FOUND", err)
	case errors.Is(err, runtime.ErrConflict), errors.Is(err, runtime.ErrPaused):
		problem(w, http.StatusConflict, "CONFLICT", err)
	default:
		problem(w, http.StatusInternalServerError, "INTERNAL", err)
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

func hashJSON(value any) string {
	data, _ := json.Marshal(value)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
