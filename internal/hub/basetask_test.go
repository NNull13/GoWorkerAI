package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestTaskBuildsOnAnother(t *testing.T) {
	h, root := isolationHub(t, "echo x >> result")
	startHub(t, h)
	first := approveOnly(t, h, acceptanceSubmit(t, h).ID)
	// Work that lands in the project meanwhile is not part of the start.
	recoveryGit(t, root, "commit", "--allow-empty", "-qm", "later")

	second, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", BaseTaskID: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, h.db, second.ID, tasks.AwaitingApproval)
	workspace, artifacts := h.files.Workspace(second.ID), h.files.TaskArtifacts(second.ID)
	base, err := h.ws.Base(t.Context(), root, workspace, artifacts)
	if err != nil || base != first.Delivery.Commit {
		t.Fatalf("base = %q, %v; want %s", base, err, first.Delivery.Commit)
	}
	diff, err := h.ws.Evidence(t.Context(), root, workspace, artifacts, base)
	if err != nil || strings.Count(string(diff), "\n+x") != 1 || !strings.Contains(string(diff), "\n x") {
		t.Fatalf("evidence is not only the new part: %v\n%s", err, diff)
	}
	done := approveOnly(t, h, second.ID)
	if parent := recoveryGit(t, root, "rev-parse", done.Delivery.Branch+"^"); parent != first.Delivery.Commit {
		t.Errorf("delivered parent = %s, want %s", parent, first.Delivery.Commit)
	}
	if got := recoveryGit(t, root, "show", done.Delivery.Branch+":result"); got != "x\nx" {
		t.Errorf("delivered result = %q", got)
	}
}

func TestSubmitChecksBaseTask(t *testing.T) {
	root := parallelRepo(t)
	db := openTestStore(t)
	h := New(Deps{Store: db, StateDir: t.TempDir(), Specs: testAdapters(), Workspace: gitws.New()})
	rev, err := h.Publish(t.Context(), fmt.Appendf(nil, `{"apiVersion":"goworker/v1","projects":{"repo":{"root":%q},"other":{"root":%q}},"profiles":{"agent":{"adapter":"fake"}},
		"workflows":{"demo":{"projects":["repo","other"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`, root, root), "none", false)
	if err != nil {
		t.Fatal(err)
	}
	finished := func(project string, status tasks.Status, commit string) string {
		t.Helper()
		if _, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "demo", Project: project, Signature: testSignature}); err != nil {
			t.Fatal(err)
		}
		task, err := db.Claim(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		delivery := tasks.Delivery{Commit: commit}
		if commit != "" {
			delivery.Branch = "goworker/" + task.ID
		}
		if err := db.Finish(t.Context(), task.ID, task.AttemptID, status, "", delivery); err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	head := recoveryGit(t, root, "rev-parse", "HEAD")
	good := finished("repo", tasks.Succeeded, head)
	for _, tt := range []struct{ name, base, want string }{
		{"unknown", "t_0999", "does not exist"},
		{"malformed", "nope", "does not exist"},
		{"failed", finished("repo", tasks.Failed, ""), "is failed; only a succeeded task"},
		{"another project", finished("other", tasks.Succeeded, head), "belongs to another project"},
		{"no changes", finished("repo", tasks.Succeeded, ""), "changed no files"},
		{"commit gone", finished("repo", tasks.Succeeded, strings.Repeat("a", 40)), "the project no longer has"},
		{"delivered", good, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			task, _, err := h.Submit(t.Context(), storage.Request{Workflow: "demo", Project: "repo", BaseTaskID: tt.base})
			if tt.want == "" {
				if err != nil || task.BaseTaskID != tt.base {
					t.Fatalf("Submit = %+v, %v", task, err)
				}
				return
			}
			var refused *Error
			if !errors.As(err, &refused) || refused.Kind != InputInvalid || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Submit error = %v, want %q", err, tt.want)
			}
		})
	}

	// The base is part of what an idempotency key stands for.
	req := storage.Request{Workflow: "demo", Project: "repo", BaseTaskID: good, Key: "k"}
	if _, _, err := h.Submit(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if _, dup, err := h.Submit(t.Context(), req); err != nil || !dup {
		t.Fatalf("repeat = %v, %v", dup, err)
	}
	req.BaseTaskID = ""
	var conflict *Error
	if _, _, err := h.Submit(t.Context(), req); !errors.As(err, &conflict) || conflict.Kind != IdempotencyConflict {
		t.Fatalf("same key without the base = %v", err)
	}
}

func TestAgentBaseTaskStaysInTheMission(t *testing.T) {
	h, db, parent, other, catalog := submitTestHub(t, `{"name": "task.submit", "kind": "hub", "workflows": ["child"]}`)
	sess := bindTestSession(t, h, parent, catalog)
	child, err := h.AgentSubmitTask(t.Context(), sess, AgentLaunch{Workflow: "child", Inputs: childInputs(1)})
	if err != nil {
		t.Fatal(err)
	}
	// A retry of the child descends from the same first task.
	retry, err := db.Submit(t.Context(), parent.Revision, storage.Request{Workflow: "child", Project: "proj", Inputs: json.RawMessage(`{}`), Signature: testSignature, ParentTaskID: child.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, base, want string }{
		{"child", child.ID, "is queued"},
		{"retried child", retry.ID, "is queued"},
		{"another mission", other.ID, "is not part of this mission"},
		{"unknown", "t_0999", "is not part of this mission"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := h.AgentSubmitTask(t.Context(), sess, AgentLaunch{Workflow: "child", BaseTask: tt.base, Inputs: childInputs(2)}); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("AgentSubmitTask error = %v, want %q", err, tt.want)
			}
		})
	}
}
