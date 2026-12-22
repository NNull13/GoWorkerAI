package hub

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agents"
	"github.com/NNull13/GoWorkerAI/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/internal/tasks"
)

func TestLoginFailurePausesUntilOperatorResumes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fail  error
		exit  int
		probe agents.AuthState
	}{
		{"adapter reports login", agents.LoginRequired("Please run /login"), -1, agents.AuthSignedIn},
		{"probe finds signed out", errors.New("exit status 1"), -1, agents.AuthSignedOut},
		{"nonzero exit with signed out probe", nil, 1, agents.AuthSignedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestStore(t)
			var runs atomic.Int32
			h := New(Deps{Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: testAdapters(),
				ProviderProbes: map[string]func(context.Context) agents.Connection{"fake": func(context.Context) agents.Connection {
					return agents.Connection{Installed: true, Auth: tc.probe}
				}},
				NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
					if name == checkAdapter {
						return fake.New(fake.Config{}), nil
					}
					return funcAgent(func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error) {
						if runs.Add(1) == 1 {
							return agents.Result{ExitCode: tc.exit}, tc.fail
						}
						return agents.Result{Message: "done"}, nil
					}), nil
				}})
			startHub(t, h)
			publishConfig(t, h, runConfig)
			task := submitDemo(t, h)
			paused := waitForStatus(t, db, task.ID, tasks.PausedQuota)
			if paused.Reason != tasks.ReasonLoginRequired || !paused.ResumeAt.IsZero() {
				t.Fatalf("paused task = %+v", paused)
			}
			events, err := db.Events(t.Context(), task.ID, tasks.EventKind(tasks.PausedQuota))
			if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Data), `"quota_reason":"login_required"`) || strings.Contains(string(events[0].Data), "resume_at") {
				t.Fatalf("pause events = %+v, %v", events, err)
			}
			// Only the operator ends the wait: nothing queues the task on its own.
			h.resumeQuota(t.Context())
			waitForStatus(t, db, task.ID, tasks.PausedQuota)
			if err := h.Resume(t.Context()); err != nil {
				t.Fatal(err)
			}
			waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
			if runs.Load() != 2 {
				t.Fatalf("runs = %d, want 2", runs.Load())
			}
		})
	}
}

func TestUnclassifiedFailureStaysFailedWhenSignedIn(t *testing.T) {
	db := openTestStore(t)
	var probes atomic.Int32
	h := New(Deps{Store: db, Workspace: deliveryWorkspace{stubWorkspace{diff: []byte("changed")}}, StateDir: t.TempDir(), Specs: testAdapters(),
		ProviderProbes: map[string]func(context.Context) agents.Connection{"fake": func(context.Context) agents.Connection {
			probes.Add(1)
			return agents.Connection{Installed: true, Auth: agents.AuthSignedIn}
		}},
		NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
			if name == checkAdapter {
				return fake.New(fake.Config{}), nil
			}
			return funcAgent(func(context.Context, agents.Step, func(agents.Event)) (agents.Result, error) {
				return agents.Result{ExitCode: -1}, errors.New("exit status 1")
			}), nil
		}})
	startHub(t, h)
	publishConfig(t, h, runConfig)
	task := submitDemo(t, h)
	failed := waitForStatus(t, db, task.ID, tasks.Failed)
	if probes.Load() != 1 || !strings.Contains(failed.Reason, "exit status 1") {
		t.Fatalf("probes = %d, task = %+v", probes.Load(), failed)
	}
}
