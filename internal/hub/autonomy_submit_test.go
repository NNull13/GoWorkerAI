package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

const autonomySubmitConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"}},
	"profiles":{"agent":{"adapter":"fake","access":"edit"}},
	"workflows":{"demo":{"projects":["repo"],"inputs":{"n":{"type":"string","max_bytes":20}},"steps":[
		{"id":"implement","type":"agent","profile":"agent","context":{"touches_input":"n"}}
	]}}
}`

func autonomySubmitHub(t *testing.T) (*Hub, storage.Store, tasks.Task) {
	t.Helper()
	db := openTestStore(t)
	h := New(Deps{Store: db, Specs: testAdapters()})
	if _, err := h.Publish(t.Context(), []byte(autonomySubmitConfig), "none", true); err != nil {
		t.Fatal(err)
	}
	parent, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
	if err != nil {
		t.Fatal(err)
	}
	return h, db, parent
}

func childRequest(parent tasks.Task, n int) storage.Request {
	return storage.Request{Workflow: "demo", Project: "repo", Source: "agent", ParentTaskID: parent.ID,
		Inputs: json.RawMessage(fmt.Sprintf(`{"n":"%d"}`, n))}
}

func TestAutonomyPauseGatesSubmissions(t *testing.T) {
	operator := func(tasks.Task) storage.Request {
		return storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"n":"1"}`)}
	}
	agent := func(p tasks.Task) storage.Request { return childRequest(p, 1) }
	tests := []struct {
		name       string
		request    func(parent tasks.Task) storage.Request
		early      bool
		paused     bool
		wantReason string
	}{
		{name: "agent while running", request: agent},
		{name: "agent while paused", request: agent, paused: true, wantReason: workflows.CodeAutonomyPaused},
		{name: "operator while paused", request: operator, paused: true},
		{name: "agent retry of an admitted child while paused", request: agent, early: true, paused: true},
		{name: "rails refusal wins over the pause", paused: true, wantReason: reasonPathsDeny,
			request: func(p tasks.Task) storage.Request {
				req := childRequest(p, 1)
				req.Inputs = json.RawMessage(`{"n":".env"}`)
				return req
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			h, db, parent := autonomySubmitHub(t)
			req := tt.request(parent)
			if tt.early {
				if _, _, err := h.Submit(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			if tt.paused {
				if err := h.PauseAutonomy(ctx, "incident"); err != nil {
					t.Fatal(err)
				}
			}
			_, _, submitErr := h.Submit(ctx, req)
			var failure *Error
			switch tt.wantReason {
			case "":
				if submitErr != nil {
					t.Fatalf("submit error = %v", submitErr)
				}
			case workflows.CodeAutonomyPaused:
				if !errors.Is(submitErr, storage.ErrAutonomyPaused) {
					t.Fatalf("submit error = %v, want autonomy paused", submitErr)
				}
			default:
				if !errors.As(submitErr, &failure) || failure.Kind != RailBlocked {
					t.Fatalf("submit error = %v, want rail blocked", submitErr)
				}
			}
			events, eventsErr := db.Events(ctx, parent.ID, tasks.RailBlockedAdmission)
			if eventsErr != nil {
				t.Fatal(eventsErr)
			}
			if tt.wantReason == "" {
				if len(events) != 0 {
					t.Fatalf("refusal events = %+v, want none", events)
				}
				return
			}
			var data struct{ Reason, Detail string }
			if len(events) != 1 {
				t.Fatalf("refusal events = %+v, want one", events)
			}
			if unmarshalErr := json.Unmarshal(events[0].Data, &data); unmarshalErr != nil || data.Reason != tt.wantReason || data.Detail == "" {
				t.Fatalf("event data = %s, %v", events[0].Data, unmarshalErr)
			}
			if tt.wantReason != workflows.CodeAutonomyPaused {
				return
			}
			if resumeErr := h.ResumeAutonomy(ctx); resumeErr != nil {
				t.Fatal(resumeErr)
			}
			if _, _, retryErr := h.Submit(ctx, req); retryErr != nil {
				t.Fatalf("submit after resume = %v", retryErr)
			}
		})
	}
}

func TestAutonomyPauseAdmitsNoChildAfterItReturns(t *testing.T) {
	ctx := t.Context()
	h, db, parent := autonomySubmitHub(t)
	const submitters = 4
	var wg sync.WaitGroup
	started := make(chan struct{}, submitters)
	for i := range submitters {
		wg.Go(func() {
			started <- struct{}{}
			for n := i * 1000; ; n++ {
				if _, _, err := h.Submit(ctx, childRequest(parent, n)); err != nil {
					if !errors.Is(err, storage.ErrAutonomyPaused) {
						t.Errorf("submit error = %v", err)
					}
					return
				}
			}
		})
	}
	for range submitters {
		<-started
	}
	if err := h.PauseAutonomy(ctx, "incident"); err != nil {
		t.Fatal(err)
	}
	atPause, err := db.Children(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	final, err := db.Children(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(atPause, final) {
		t.Fatalf("children admitted after the pause returned: %d at pause, %d at the end", len(atPause), len(final))
	}
}
