package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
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

type backend interface {
	Snapshot(context.Context) (snapshot, error)
}

type fixtureBackend struct {
	data snapshot
}

//go:embed testdata/snapshot.json
var fixtureJSON []byte

func loadFixture() (fixtureBackend, error) {
	var data snapshot
	if err := json.Unmarshal(fixtureJSON, &data); err != nil {
		return fixtureBackend{}, fmt.Errorf("decode desktop fixture: %w", err)
	}
	return fixtureBackend{data: data}, nil
}

func (f fixtureBackend) Snapshot(ctx context.Context) (snapshot, error) {
	return f.data, ctx.Err()
}

func newAssetHandler(assets http.Handler, data backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/snapshot.json", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		view, err := data.Snapshot(r.Context())
		if err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
			return
		}
		body, err := json.Marshal(view)
		if err != nil {
			http.Error(w, "invalid snapshot", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	})
	mux.Handle("/", assets)
	return mux
}
