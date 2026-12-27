package sessions_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/execution/prompts"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/intake"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/sessions"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestSubmitKeepsTheAcceptanceCriteria(t *testing.T) {
	h, _, parent, _, catalog := hubtest.SubmitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`)
	child, err := h.AgentSubmitTask(t.Context(), hubtest.BindTestSession(t, h, parent, catalog), sessions.AgentLaunch{Workflow: "child", Acceptance: "  The tests pass\n", Inputs: hubtest.ChildInputs(1)})
	if err != nil || child.Acceptance != "The tests pass" {
		t.Fatalf("child = %+v, %v", child, err)
	}
	req := storage.Request{Workflow: "child", Project: parent.Project, Inputs: hubtest.ChildInputs(2), Key: "k", Acceptance: "It is fast"}
	first, _, err := h.Submit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if again, dup, err := h.Submit(t.Context(), req); err != nil || !dup || again.ID != first.ID || again.Acceptance != "It is fast" {
		t.Errorf("repeat = %+v, %v, %v", again, dup, err)
	}
	req.Acceptance = "It is small"
	if _, _, err := h.Submit(t.Context(), req); err == nil {
		t.Error("the same key took other criteria")
	}
	req.Key, req.Acceptance = "", strings.Repeat("x", intake.MaxAcceptance+1)
	if _, _, err := h.Submit(t.Context(), req); err == nil || !strings.Contains(err.Error(), "at most 8000 bytes") {
		t.Errorf("long criteria: %v", err)
	}
}

func TestAcceptancePrompt(t *testing.T) {
	if got := prompts.Acceptance(workflows.Step{}, "", workflows.AccessReadOnly); got != "" {
		t.Errorf("without criteria = %q", got)
	}
	for _, tt := range []struct {
		name, access, want string
		step               workflows.Step
	}{
		{"maker", "", "Your work is done only when", workflows.Step{}},
		{"reviewer", workflows.AccessReadOnly, "Check them one by one", workflows.Step{}},
		{"coordinator", workflows.AccessReadOnly, "Give each task that you launch", workflows.Step{Wake: &workflows.Wake{}}},
	} {
		if got := prompts.Acceptance(tt.step, "The tests pass", tt.access); !strings.Contains(got, "\nThe tests pass\n") || !strings.Contains(got, tt.want) {
			t.Errorf("%s = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestAutonomyPauseGatesSubmissions(t *testing.T) {
	operator := func(tasks.Task) storage.Request {
		return storage.Request{Workflow: "demo", Project: "repo", Inputs: json.RawMessage(`{"n":"1"}`)}
	}
	agent := func(p tasks.Task) storage.Request { return hubtest.ChildRequest(p, 1) }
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
		{name: "rails refusal wins over the pause", paused: true, wantReason: intake.ReasonPathsDeny,
			request: func(p tasks.Task) storage.Request {
				req := hubtest.ChildRequest(p, 1)
				req.Inputs = json.RawMessage(`{"n":".env"}`)
				return req
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			h, db, parent := hubtest.AutonomySubmitHub(t)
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
			var failure *fault.Error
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
				if !errors.As(submitErr, &failure) || failure.Kind != fault.RailBlocked {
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
	h, db, parent := hubtest.AutonomySubmitHub(t)
	const submitters = 4
	var wg sync.WaitGroup
	started := make(chan struct{}, submitters)
	for i := range submitters {
		wg.Go(func() {
			started <- struct{}{}
			for n := i * 1000; ; n++ {
				if _, _, err := h.Submit(ctx, hubtest.ChildRequest(parent, n)); err != nil {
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

func TestAgentCanReadWorkflowChildOfItsTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h, _, parent, other, catalog := hubtest.SubmitTestHub(t, `{"name":"task.submit","kind":"hub","workflows":["child"]}`)
	session := hubtest.BindTestSession(t, h, parent, catalog)
	for _, tt := range []struct {
		name, parentID, source string
		allowed                bool
	}{
		{"workflow child", parent.ID, tasks.SourceWorkflow, true},
		{"other parent", other.ID, tasks.SourceWorkflow, false},
		{"recovery child", parent.ID, "recovery", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			child, _, err := h.Submit(ctx, storage.Request{Workflow: "child", Project: parent.Project, Inputs: json.RawMessage(`{}`), ParentTaskID: tt.parentID, Source: tt.source, Key: tt.name})
			if err != nil {
				t.Fatal(err)
			}
			got, source, err := h.AgentTaskStatus(ctx, session, child.ID)
			if tt.allowed {
				if err != nil || got.ID != child.ID || source != tasks.SourceWorkflow {
					t.Fatalf("status = %+v, %q, %v", got, source, err)
				}
			} else if !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("status error = %v", err)
			}
		})
	}
}
