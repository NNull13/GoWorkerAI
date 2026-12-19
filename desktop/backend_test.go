package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func TestFixtureRepresentsOneOccupiedWorkerSlot(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	view, err := fixture.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if view.Mode != "fixture" || view.Hub.Paused || view.Hub.Revision == "" {
		t.Fatalf("unexpected fixture hub state: mode %q, hub %+v", view.Mode, view.Hub)
	}
	if len(view.Approvals) != 1 || len(view.Tasks) == 0 {
		t.Fatalf("fixture has %d approvals and %d tasks", len(view.Approvals), len(view.Tasks))
	}
	ap := view.Approvals[0]
	if ap.State != "pending" || !ap.Expires.After(view.At) {
		t.Fatalf("approval must be pending at capture time: %+v", ap)
	}
	subject, err := json.Marshal(ap.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(subject)); ap.Hash != got {
		t.Fatalf("approval hash = %q, want %q", ap.Hash, got)
	}

	var previousTaskSeq int64
	var active, queued int
	for _, task := range view.Tasks {
		if task.Seq <= previousTaskSeq {
			t.Fatalf("task %s is out of FIFO order", task.ID)
		}
		previousTaskSeq = task.Seq
		events := view.Events[task.ID]
		if len(events) == 0 {
			t.Fatalf("task %s has no events", task.ID)
		}
		var previousEventSeq int64
		for _, event := range events {
			if event.Seq <= previousEventSeq || event.At.After(view.At) {
				t.Fatalf("task %s has an out-of-order event: %+v", task.ID, event)
			}
			previousEventSeq = event.Seq
		}
		latest := events[len(events)-1]
		if latest.Kind != task.Status {
			t.Fatalf("task %s ends with %q but has status %q", task.ID, latest.Kind, task.Status)
		}
		switch task.Status {
		case "queued":
			queued++
		case "running", "cancelling", "ready", "awaiting_approval":
			active++
			if task.Status != "awaiting_approval" || task.ID != ap.TaskID || task.Step != ap.Step || task.AttemptID != "" {
				t.Fatalf("approval does not match the gated task: approval %s, task %+v", ap.ID, task)
			}
			var fields map[string]string
			if err := json.Unmarshal(latest.Data, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["approval_id"] != ap.ID || fields["subject_hash"] != ap.Hash || fields["attempt_id"] != ap.AttemptID {
				t.Fatalf("gate event does not match approval %s: %s", ap.ID, latest.Data)
			}
		}
	}
	if active != 1 || queued != 2 {
		t.Fatalf("fixture has %d active and %d queued tasks, want one active and two queued", active, queued)
	}
}

func TestFixtureAssetHandler(t *testing.T) {
	fixture, err := loadFixture()
	if err != nil {
		t.Fatal(err)
	}
	assets, err := fs.Sub(frontend, "frontend")
	if err != nil {
		t.Fatal(err)
	}
	handler := newAssetHandler(application.AssetFileServerFS(assets), fixture)
	t.Run("Wails serves the frontend", func(t *testing.T) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Fixture mode") {
			t.Fatalf("frontend response status %d, body %q", response.Code, response.Body.String())
		}
	})
	t.Run("snapshot is readable", func(t *testing.T) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/snapshot.json", nil))
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("snapshot response status %d, headers %v", response.Code, response.Header())
		}
		var got snapshot
		if err := json.NewDecoder(response.Body).Decode(&got); err != nil || got.Mode != "fixture" {
			t.Fatalf("snapshot mode %q, error %v", got.Mode, err)
		}
	})
	t.Run("snapshot rejects writes", func(t *testing.T) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/snapshot.json", nil))
		if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
			t.Fatalf("snapshot write response status %d, headers %v", response.Code, response.Header())
		}
	})
	t.Run("snapshot honors cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/snapshot.json", nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("cancelled snapshot response status %d", response.Code)
		}
	})
}
