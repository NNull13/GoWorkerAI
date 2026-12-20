package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// The desktop view uses one coherent snapshot. Its task, event and approval
// resources follow the control socket shapes.
type snapshot struct {
	Mode      string             `json:"mode"`
	At        time.Time          `json:"at"`
	Hub       hub                `json:"hub"`
	Tasks     []task             `json:"tasks"`
	Events    map[string][]event `json:"events"`
	Approvals []approval         `json:"approvals"`
}

// hub is daemon-wide state. The control socket does not report the pause flag,
// so Paused is inferred from interrupted tasks (see clientBackend.Snapshot).
type hub struct {
	Paused   bool   `json:"paused"`
	Revision string `json:"revision"`
}

type task struct {
	ID           string          `json:"id"`
	Seq          int64           `json:"seq"`
	Revision     string          `json:"revision"`
	Workflow     string          `json:"workflow"`
	Project      string          `json:"project"`
	Inputs       json.RawMessage `json:"inputs"`
	Status       string          `json:"status"`
	Step         int             `json:"step"`
	AttemptID    string          `json:"attempt_id,omitempty"`
	Reason       string          `json:"reason,omitempty"`
	Deduplicated bool            `json:"deduplicated"`
}

type event struct {
	Seq  int64           `json:"seq"`
	Kind string          `json:"kind"`
	Step int             `json:"step"`
	Data json.RawMessage `json:"data"`
	At   time.Time       `json:"at"`
}

type approval struct {
	ID        string          `json:"id"`
	TaskID    string          `json:"task_id"`
	AttemptID string          `json:"attempt_id"`
	Step      int             `json:"step"`
	Hash      string          `json:"hash"`
	Subject   json.RawMessage `json:"subject"`
	State     string          `json:"state"`
	Expires   time.Time       `json:"expires"`
}

type approvalDecision struct {
	ID      string `json:"-"`
	Approve bool   `json:"approve"`
	Hash    string `json:"hash"`
	Reason  string `json:"reason,omitempty"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	status  int
}

func (e *apiError) Error() string {
	return e.Code + ": " + e.Message
}

type backend interface {
	Snapshot(context.Context) (snapshot, error)
	DecideApproval(context.Context, approvalDecision) error
	CancelTask(context.Context, string) error
	ResumeHub(context.Context) error
}

func newAssetHandler(assets http.Handler, data backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /snapshot.json", func(w http.ResponseWriter, r *http.Request) {
		view, err := data.Snapshot(r.Context())
		if err != nil {
			writeResult(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("/snapshot.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("POST /approvals/{id}", func(w http.ResponseWriter, r *http.Request) {
		var decision approvalDecision
		if !decodeJSON(w, r, &decision, 32<<10) {
			return
		}
		decision.ID = r.PathValue("id")
		err := data.DecideApproval(r.Context(), decision)
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /tasks/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		err := data.CancelTask(r.Context(), r.PathValue("id"))
		writeResult(w, map[string]bool{"accepted": err == nil}, err)
	})
	mux.HandleFunc("POST /resume", func(w http.ResponseWriter, r *http.Request) {
		err := data.ResumeHub(r.Context())
		writeResult(w, map[string]bool{"resumed": err == nil}, err)
	})
	mux.Handle("/", assets)
	return mux
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		if err = dec.Decode(new(any)); errors.Is(err, io.EOF) {
			return true
		}
		err = errors.New("expected a single JSON request")
	}
	writeJSON(w, http.StatusBadRequest, apiError{Code: "INVALID_REQUEST", Message: err.Error()})
	return false
}

func writeResult(w http.ResponseWriter, value any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, value)
		return
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		status := apiErr.status
		if status == 0 {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, apiErr)
		return
	}
	writeJSON(w, http.StatusInternalServerError, apiError{Code: "INTERNAL", Message: err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(w, "invalid json", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
