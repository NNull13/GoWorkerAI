package hub

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/storage"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestCheckLint(t *testing.T) {
	tests := []struct {
		name       string
		checkExit  int
		lintExit   int
		status     tasks.Status
		wantLints  int32
		wantFailed int
	}{
		{"lint passes", 0, 0, tasks.AwaitingApproval, 1, 0},
		{"lint fails and the repair fails again", 0, 1, tasks.Failed, 2, 2},
		{"lint is skipped when the check fails", 1, 1, tasks.Failed, 0, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openTestStore(t)
			var lintRuns atomic.Int32
			h := New(Deps{
				Store: db, Workspace: stubWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(),
				NewAgent: func(name string, options agents.Options) (agents.Agent, error) {
					switch {
					case name == agents.Fake:
						return fake.New(fake.Config{Message: "implemented"}), nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"go", "test", "./..."}):
						return fake.New(fake.Config{Message: "tests output", ExitCode: tt.checkExit}), nil
					case name == checkAdapter && slices.Equal(options.Argv, []string{"golangci-lint", "run"}):
						lintRuns.Add(1)
						return fake.New(fake.Config{Message: "lint output", ExitCode: tt.lintExit}), nil
					}
					return nil, fmt.Errorf("unexpected agent %q with options %+v", name, options)
				},
			})
			startHub(t, h)
			cfg := strings.Replace(runConfig, `"check":{"argv":["fake-check"]}`, `"check":{"argv":["go","test","./..."],"lint":{"argv":["golangci-lint","run"]}}`, 1)
			cfg = strings.Replace(cfg, `"profile":"agent"`, `"profile":"agent","max_fix_attempts":1`, 1)
			if _, err := h.Publish(t.Context(), []byte(cfg), "none", false); err != nil {
				t.Fatal(err)
			}
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo"})
			if err != nil {
				t.Fatal(err)
			}
			task = waitForStatus(t, db, task.ID, tt.status)
			if got := lintRuns.Load(); got != tt.wantLints {
				t.Fatalf("lint ran %d times, want %d", got, tt.wantLints)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.CheckFailed)
			if err != nil || len(events) != tt.wantFailed {
				t.Fatalf("check_failed events = %d, %v, want %d", len(events), err, tt.wantFailed)
			}
			for _, event := range events {
				var failure checkFailure
				if err := json.Unmarshal(event.Data, &failure); err != nil {
					t.Fatal(err)
				}
				if tt.checkExit == 0 && (failure.ScopeResult != scopeIn || !strings.Contains(failure.Output, "lint output")) {
					t.Fatalf("lint failure = %+v, want in-scope lint output", failure)
				}
			}
			if tt.status == tasks.Failed && tt.checkExit == 0 && !strings.Contains(task.Reason, "lint output") {
				t.Fatalf("failed reason = %q, want the lint output", task.Reason)
			}
		})
	}
}
