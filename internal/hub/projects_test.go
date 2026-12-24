package hub

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents/fake"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

const twoProjectConfig = `{
	"apiVersion":"goworker/v1",
	"projects":{"repo":{"root":"/repo"},"other":{"root":"/other"}},
	"profiles":{"agent":{"adapter":"fake"}},
	"workflows":{
		"gated":{"projects":["repo","other"],"steps":[
			{"id":"implement","type":"agent","profile":"agent"},
			{"id":"review","type":"approval","of":["implement"]}
		]},
		"plain":{"projects":["repo","other"],"steps":[
			{"id":"implement","type":"agent","profile":"agent"}
		]}
	},
	"approvals":{"timeout":"1h"}
}`

func TestPendingApprovalDoesNotBlockAnotherProject(t *testing.T) {
	db := openTestStore(t)
	h := revisionHub(t, db, t.TempDir(), &stepLog{}, nil)
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	waiting := submitOn(t, h, "gated", "repo")
	waitForStatus(t, db, waiting.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	behind := submitOn(t, h, "plain", "repo")
	other := submitOn(t, h, "plain", "other")

	waitForStatus(t, db, other.ID, tasks.Succeeded)
	time.Sleep(100 * time.Millisecond) // several scheduler passes
	if got, err := db.Get(t.Context(), behind.ID); err != nil || got.Status != tasks.Queued {
		t.Fatalf("second task of the waiting project = %+v, %v; want queued", got, err)
	}
	if got, _ := db.Get(t.Context(), waiting.ID); got.Status != tasks.AwaitingApproval {
		t.Fatalf("waiting task = %+v", got)
	}

	if _, err := h.Decide(t.Context(), approval.ID, approval.Hash, tasks.Approve, ""); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, waiting.ID, tasks.Succeeded)
	waitForStatus(t, db, behind.ID, tasks.Succeeded)
}

func TestApprovalExpiresWhileAnotherProjectRuns(t *testing.T) {
	db := openTestStore(t)
	log := &stepLog{}
	var clock atomic.Int64
	clock.Store(time.Now().UTC().UnixNano())
	h := revisionHub(t, db, t.TempDir(), log, func() time.Time { return time.Unix(0, clock.Load()) })
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	waiting := submitOn(t, h, "gated", "repo")
	waitForStatus(t, db, waiting.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	log.hang.Store(true)
	running := submitOn(t, h, "plain", "other")
	waitForStatus(t, db, running.ID, tasks.Running)

	clock.Store(approval.Expires.Add(time.Second).UnixNano())
	h.notify.signal()
	failed := waitForStatus(t, db, waiting.ID, tasks.Failed)
	if failed.Reason != "approval_expired" {
		t.Fatalf("reason = %q", failed.Reason)
	}
	if got, _ := db.Get(t.Context(), running.ID); got.Status != tasks.Running {
		t.Fatalf("running task = %+v", got)
	}
	if err := h.Cancel(t.Context(), running.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, running.ID, tasks.Cancelled)
}

func TestWaitingTaskIsCancelledWhileAnotherProjectRuns(t *testing.T) {
	db := openTestStore(t)
	log := &stepLog{}
	h := revisionHub(t, db, t.TempDir(), log, nil)
	startHub(t, h)
	publishConfig(t, h, twoProjectConfig)

	waiting := submitOn(t, h, "gated", "repo")
	waitForStatus(t, db, waiting.ID, tasks.AwaitingApproval)
	log.hang.Store(true)
	running := submitOn(t, h, "plain", "other")
	waitForStatus(t, db, running.ID, tasks.Running)
	if err := h.Cancel(t.Context(), waiting.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, waiting.ID, tasks.Cancelled)
	if got, _ := db.Get(t.Context(), running.ID); got.Status != tasks.Running {
		t.Fatalf("running task = %+v", got)
	}
	if err := h.Cancel(t.Context(), running.ID); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, db, running.ID, tasks.Cancelled)
}

func TestRequestChangesDoesNotContinueAnotherProfileSession(t *testing.T) {
	const config = `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"a":{"adapter":"fake"},"b":{"adapter":"fake"}},"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"implement","type":"agent","profile":"a"},{"id":"review","type":"agent","profile":"b"},{"id":"approval","type":"approval","of":["implement","review"]}]}},"approvals":{"timeout":"1h"}}`
	db := openTestStore(t)
	log := &stepLog{}
	var calls atomic.Int32
	h := New(Deps{Store: db, Workspace: &acceptanceWorkspace{diff: []byte("changed")}, StateDir: t.TempDir(), Specs: testAdapters(), NewAgent: func(name string, _ agents.Options) (agents.Agent, error) {
		id := ""
		if calls.Add(1) == 1 {
			id = "sess-a"
		}
		return loggingAgent{inner: fake.New(fake.Config{Message: "done", SessionID: id}), name: name, log: log}, nil
	}})
	startHub(t, h)
	publishConfig(t, h, config)
	task := acceptanceSubmit(t, h)
	waitForStatus(t, db, task.ID, tasks.AwaitingApproval)
	approval := soleApproval(t, db)
	if _, err := h.RequestChanges(t.Context(), approval.ID, approval.Hash, "revise"); err != nil {
		t.Fatal(err)
	}
	nextApproval(t, db, approval.ID)
	steps := log.all()
	if len(steps) != 3 || steps[2].step.Session != "" {
		t.Fatalf("steps = %+v", steps)
	}
}
