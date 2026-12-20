package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The desktop view uses one coherent snapshot. Its task, event and approval
// resources follow the control socket shapes. Hub state is fixture metadata.
type snapshot struct {
	Mode      string             `json:"mode"`
	At        time.Time          `json:"at"`
	Hub       hub                `json:"hub"`
	Tasks     []task             `json:"tasks"`
	Events    map[string][]event `json:"events"`
	Approvals []approval         `json:"approvals"`
}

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

type fixtureBackend struct {
	mu   sync.Mutex
	data snapshot
}

//go:embed testdata/snapshot.json
var fixtureJSON []byte

func loadFixture() (*fixtureBackend, error) {
	var data snapshot
	if err := json.Unmarshal(fixtureJSON, &data); err != nil {
		return nil, fmt.Errorf("decode desktop fixture: %w", err)
	}
	return &fixtureBackend{data: data}, nil
}

func (f *fixtureBackend) Snapshot(ctx context.Context) (snapshot, error) {
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneSnapshot(f.data)
}

func (f *fixtureBackend) DecideApproval(ctx context.Context, decision approvalDecision) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !decision.Approve && strings.TrimSpace(decision.Reason) == "" {
		return &apiError{
			status:  http.StatusBadRequest,
			Code:    "REASON_REQUIRED",
			Message: "give a reason to reject an approval",
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	apIdx := -1
	for i := range f.data.Approvals {
		if f.data.Approvals[i].ID == decision.ID {
			apIdx = i
			break
		}
	}
	if apIdx < 0 {
		return &apiError{status: http.StatusNotFound, Code: "NOT_FOUND", Message: "approval not found"}
	}
	ap := &f.data.Approvals[apIdx]
	if ap.State != "pending" {
		return &apiError{status: http.StatusConflict, Code: "CONFLICT", Message: "approval is no longer pending"}
	}
	if decision.Hash != ap.Hash {
		return &apiError{
			status:  http.StatusConflict,
			Code:    "EVIDENCE_CHANGED",
			Message: "approval hash does not match the current subject",
		}
	}
	taskIdx := f.findTask(ap.TaskID)
	if taskIdx < 0 {
		return &apiError{status: http.StatusNotFound, Code: "NOT_FOUND", Message: "task not found"}
	}
	t := &f.data.Tasks[taskIdx]
	if t.Status != "awaiting_approval" || t.Step != ap.Step {
		return &apiError{status: http.StatusConflict, Code: "CONFLICT", Message: "task no longer awaits this approval"}
	}

	now := time.Now().UTC()
	if decision.Approve {
		ap.State = "approved"
		f.appendEvent(t.ID, "approval_approved", t.Step, map[string]string{
			"approval_id":  ap.ID,
			"subject_hash": ap.Hash,
			"reason":       decision.Reason,
		}, now)
		t.Status = "ready"
		t.Step++
	} else {
		reason := strings.TrimSpace(decision.Reason)
		ap.State = "rejected"
		f.appendEvent(t.ID, "approval_rejected", t.Step, map[string]string{
			"approval_id":  ap.ID,
			"subject_hash": ap.Hash,
			"reason":       reason,
		}, now)
		t.Status = "failed"
		t.Reason = reason
		f.appendEvent(t.ID, "failed", t.Step, map[string]string{"reason": reason}, now)
	}
	f.data.At = now
	return nil
}

func (f *fixtureBackend) CancelTask(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	idx := f.findTask(id)
	if idx < 0 {
		return &apiError{status: http.StatusNotFound, Code: "NOT_FOUND", Message: "task not found"}
	}
	t := &f.data.Tasks[idx]
	now := time.Now().UTC()
	switch t.Status {
	case "queued", "ready":
		t.Status = "cancelled"
		t.Reason = "cancel_requested"
		f.appendEvent(t.ID, "cancelled", t.Step, map[string]string{"reason": "cancel_requested"}, now)
	case "awaiting_approval":
		for i := range f.data.Approvals {
			if f.data.Approvals[i].TaskID == t.ID && f.data.Approvals[i].State == "pending" {
				ap := &f.data.Approvals[i]
				ap.State = "cancelled"
				f.appendEvent(t.ID, "approval_cancelled", t.Step, map[string]string{
					"approval_id":  ap.ID,
					"subject_hash": ap.Hash,
					"reason":       "cancel_requested",
				}, now)
			}
		}
		t.Status = "cancelled"
		t.Reason = "cancel_requested"
		f.appendEvent(t.ID, "cancelled", t.Step, map[string]string{"reason": "cancel_requested"}, now)
	case "running":
		t.Status = "cancelling"
		f.appendEvent(t.ID, "cancelling", t.Step, map[string]string{"attempt_id": t.AttemptID}, now)
	default:
		return &apiError{
			status:  http.StatusConflict,
			Code:    "CONFLICT",
			Message: fmt.Sprintf("cannot cancel task %s in state %s", t.ID, t.Status),
		}
	}
	f.data.At = now
	return nil
}

func (f *fixtureBackend) ResumeHub(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data.Hub.Paused = false
	f.data.At = time.Now().UTC()
	return nil
}

func (f *fixtureBackend) findTask(id string) int {
	for i := range f.data.Tasks {
		if f.data.Tasks[i].ID == id {
			return i
		}
	}
	return -1
}

func (f *fixtureBackend) appendEvent(taskID, kind string, step int, fields map[string]string, at time.Time) {
	if f.data.Events == nil {
		f.data.Events = make(map[string][]event)
	}
	var seq int64
	for _, evs := range f.data.Events {
		for _, ev := range evs {
			if ev.Seq > seq {
				seq = ev.Seq
			}
		}
	}
	payload, _ := json.Marshal(fields)
	f.data.Events[taskID] = append(f.data.Events[taskID], event{
		Seq:  seq + 1,
		Kind: kind,
		Step: step,
		Data: payload,
		At:   at,
	})
}

func cloneSnapshot(src snapshot) (snapshot, error) {
	raw, err := json.Marshal(src)
	if err != nil {
		return snapshot{}, err
	}
	var copy snapshot
	if err := json.Unmarshal(raw, &copy); err != nil {
		return snapshot{}, err
	}
	return copy, nil
}

func newAssetHandler(assets http.Handler, data backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /snapshot.json", func(w http.ResponseWriter, r *http.Request) {
		view, err := data.Snapshot(r.Context())
		if err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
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
