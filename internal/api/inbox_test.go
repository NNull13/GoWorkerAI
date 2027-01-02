package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
)

func TestInboxOrdersByNeedWithNextActions(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	// run submits one task on its own project and claims it.
	run := func(project, summary string) tasks.Task {
		inputs := json.RawMessage(`{"summary":"` + summary + `"}`)
		if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: project, Inputs: inputs, Signature: strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
		claimed, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return claimed
	}
	later := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	sooner := later.Add(-time.Hour)

	slow := run("p1", "slow quota")
	if err := db.PauseTask(ctx, slow.ID, slow.AttemptID, later, "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	failed := run("p2", "broken build")
	if err := db.Finish(ctx, failed.ID, failed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	handled := run("p3", "already dealt with")
	if err := db.Finish(ctx, handled.ID, handled.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Handle(ctx, handled.ID, "done"); err != nil {
		t.Fatal(err)
	}
	soon := run("p4", "soon quota")
	if err := db.PauseTask(ctx, soon.ID, soon.AttemptID, sooner, "", tasks.PauseProviderLimit); err != nil {
		t.Fatal(err)
	}
	held := run("p6", "config changed")
	if err := db.PauseTask(ctx, held.ID, held.AttemptID, time.Time{}, "", tasks.PauseConfigChanged); err != nil {
		t.Fatal(err)
	}
	login := run("p7", "signed out")
	if err := db.PauseTask(ctx, login.ID, login.AttemptID, time.Time{}, "", tasks.PauseLoginRequired); err != nil {
		t.Fatal(err)
	}
	review := run("p5", "needs review")
	hash := strings.Repeat("b", 64)
	reviewSubject := json.RawMessage(`{"evidence":[{"step":"review","handoff":true,"output":"{\"findings\":\"Add a test.\",\"verdict\":\"changes\"}"}]}`)
	if err := db.PauseApproval(ctx, review.ID, review.AttemptID, storage.Gate{Hash: hash, Subject: reviewSubject, Expires: time.Now().Add(time.Hour), MaxRevisions: 1}); err != nil {
		t.Fatal(err)
	}

	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, operatorRequest(http.MethodGet, "/inbox", nil))
	var inbox client.Inbox
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &inbox) != nil {
		t.Fatalf("GET /inbox: %d %s", w.Code, w.Body.String())
	}
	order := make([]string, len(inbox.Items))
	for i, item := range inbox.Items {
		order[i] = item.Kind + ":" + item.TaskID
	}
	want := []string{"approval:" + review.ID, "failure:" + failed.ID, "paused:" + held.ID, "paused:" + login.ID, "paused:" + soon.ID, "paused:" + slow.ID}
	if !slices.Equal(order, want) {
		t.Fatalf("inbox order = %v, want %v", order, want)
	}
	for i, wantActions := range [][]string{
		{"goworker approve " + review.ID, "goworker request-changes " + review.ID + " --feedback -", `goworker reject ` + review.ID + ` --reason "..."`},
		{`goworker handle ` + failed.ID + ` --note "..."`, "goworker resubmit " + failed.ID},
		{"goworker repin " + held.ID, "goworker cancel " + held.ID},
		{"goworker resume"},
		{"goworker resubmit " + soon.ID + " --cancel"},
		{"goworker resubmit " + slow.ID + " --cancel"},
	} {
		if !slices.Equal(inbox.Items[i].NextActions, wantActions) {
			t.Errorf("item %d next_actions = %q, want %q", i, inbox.Items[i].NextActions, wantActions)
		}
	}
	approval := inbox.Items[0]
	if approval.Hash != hash || approval.ApprovalID == "" || approval.Summary != "needs review" || approval.MaxRevisions != 1 ||
		approval.Verdict != "changes" || approval.Findings != "Add a test." {
		t.Errorf("approval item = %+v", approval)
	}
	if got := inbox.Items[4]; got.ResumeAt == nil || !got.ResumeAt.Equal(sooner) {
		t.Errorf("quota item resume_at = %v, want %v", got.ResumeAt, sooner)
	}
}

// A full disk comes first, and a disk that is getting full comes last.
func TestInboxAndHubTellAboutTheDisk(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: strings.Repeat("0", 64)}); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(t.Context(), claimed.ID, claimed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		free    uint64
		blocked bool
		at      int
	}{{free: 1 << 30, blocked: true, at: 0}, {free: 3 << 30, at: 1}} {
		h := hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), FreeSpace: func(string) (uint64, error) { return tt.free, nil }})
		handler := NewHandler(h, db, testOperatorToken)
		get := func(path string, into any) {
			t.Helper()
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), into) != nil {
				t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
			}
		}
		var inbox client.Inbox
		get("/inbox", &inbox)
		if len(inbox.Items) != 2 || inbox.Items[tt.at].Kind != client.InboxDisk || !strings.Contains(inbox.Items[tt.at].Reason, "GiB free") {
			t.Errorf("inbox with %d bytes free = %+v", tt.free, inbox.Items)
		}
		var status client.HubStatus
		get("/hub", &status)
		if status.Disk == nil || status.Disk.Blocked != tt.blocked || status.Disk.FreeBytes != int64(tt.free) {
			t.Errorf("hub disk with %d bytes free = %+v", tt.free, status.Disk)
		}
	}
}

func TestInboxIsAnEmptyListWhenNothingNeedsTheOperator(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, operatorRequest(http.MethodGet, "/inbox", nil))
	if strings.TrimSpace(w.Body.String()) != `{"items":[]}` {
		t.Fatalf("GET /inbox = %d %s", w.Code, w.Body.String())
	}
}

func TestInboxListsASpentCoordinatorButNotAWaitingOne(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 2})
	if err != nil {
		t.Fatal(err)
	}
	park := func(project string) tasks.Task {
		if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: project, Signature: strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
		claimed, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Park(ctx, claimed.ID, claimed.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
			t.Fatal(err)
		}
		return claimed
	}
	idle := park("p1")
	spent := park("p2")
	if err := db.Wake(ctx, spent.ID, 0, 1); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil || claimed.ID != spent.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if err := db.Park(ctx, claimed.ID, claimed.AttemptID, json.RawMessage(`{"next":"wait"}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.Wake(ctx, spent.ID, 0, 1); !errors.Is(err, storage.ErrWakeLimit) {
		t.Fatalf("wake over budget = %v", err)
	}

	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, operatorRequest(http.MethodGet, "/inbox", nil))
	var inbox client.Inbox
	if err := json.Unmarshal(w.Body.Bytes(), &inbox); err != nil {
		t.Fatal(err)
	}
	if len(inbox.Items) != 1 {
		t.Fatalf("inbox = %s", w.Body.String())
	}
	item := inbox.Items[0]
	if item.Kind != client.InboxCoordinator || item.TaskID != spent.ID || item.Status != client.TaskWaiting ||
		len(item.NextActions) != 2 || item.NextActions[1] != "goworker cancel "+spent.ID+" --tree" {
		t.Errorf("coordinator item = %+v (idle task %s must not be listed)", item, idle.ID)
	}
}

func TestApprovalActionsAskForAReasonOverARailsBlock(t *testing.T) {
	t.Parallel()
	approval := tasks.Approval{MaxRevisions: 1, Revisions: 1}
	for _, tt := range []struct {
		name string
		risk *client.ApprovalRisk
		want string
	}{
		{"no risk report", nil, "goworker approve t_1"},
		{"person needed", &client.ApprovalRisk{Outcome: "human"}, "goworker approve t_1"},
		{"blocked", &client.ApprovalRisk{Outcome: "human", Blocked: true}, `goworker approve t_1 --reason "..."`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := approvalActions("t_1", approval, tt.risk, nil)
			if want := []string{tt.want, `goworker reject t_1 --reason "..."`}; !slices.Equal(got, want) {
				t.Fatalf("approvalActions = %q, want %q", got, want)
			}
		})
	}
}

func TestApprovalActionsOfAnAction(t *testing.T) {
	t.Parallel()
	action := &client.ApprovalAction{Why: tasks.AskUncertain, Target: &client.ActionTarget{Protected: "main"}}
	got := approvalActions("t_1", tasks.Approval{}, nil, action)
	want := []string{"goworker approve t_1 --confirm-protected main", "goworker approve t_1 --done", "goworker approve t_1 --skip", `goworker reject t_1 --reason "..."`}
	if !slices.Equal(got, want) {
		t.Errorf("approvalActions = %q, want %q", got, want)
	}
}

func TestInboxShowsARailsBlock(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "p", Inputs: json.RawMessage(`{}`), Signature: strings.Repeat("0", 64)}); err != nil {
		t.Fatal(err)
	}
	task, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	subject := json.RawMessage(`{"risk":{"policy":"by_risk","outcome":"human","why":["block secrets: private key in a.go"],
		"facts":[{"level":"block","rule":"secrets","detail":"private key in a.go"}]}}`)
	if err := db.PauseApproval(ctx, task.ID, task.AttemptID, storage.Gate{Hash: strings.Repeat("c", 64), Subject: subject, Expires: time.Now().Add(time.Hour), MaxRevisions: 1}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, operatorRequest(http.MethodGet, "/inbox", nil))
	var inbox client.Inbox
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &inbox) != nil || len(inbox.Items) != 1 {
		t.Fatalf("GET /inbox: %d %s", w.Code, w.Body.String())
	}
	item := inbox.Items[0]
	if item.Reason != "rail_blocked" || item.Risk == nil || !item.Risk.Blocked ||
		!slices.Equal(item.Risk.Reasons, []string{"block secrets: private key in a.go"}) ||
		item.NextActions[0] != "goworker approve "+task.ID+` --reason "..."` {
		t.Fatalf("inbox item = %+v", item)
	}
}

func TestInboxListsTriggersThatStoppedWorking(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: "fake"}}})
	target := `"project":"repo","target":{"workflow":"review"}`
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"reviewer":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"}]}},
		"triggers":{"commits":{"source":"git","branch":"main",` + target + `},"fine":{"source":"git","branch":"dev",` + target + `},
			"mail":{"source":"mail","mail":{"address":"me@gmail.com","from":["ana@example.com"]},` + target + `}}}`
	if _, err := h.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	for id, failures := range map[string]int{"commits": 50, "fine": 1, "mail": 50} {
		if err := db.SaveTrigger(t.Context(), &storage.TriggerState{ID: id, Failures: failures, LastError: "cannot read"}); err != nil {
			t.Fatal(err)
		}
	}
	handler := NewHandler(h, db, testOperatorToken)
	get := func(path string, into any) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), into) != nil {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
		}
	}
	var inbox client.Inbox
	get("/inbox", &inbox)
	want := []client.InboxItem{
		{Kind: client.InboxTrigger, TriggerID: "commits", Workflow: "review", Project: "repo", Reason: "cannot read",
			NextActions: []string{"goworker triggers log commits", "goworker triggers pause commits"}},
		{Kind: client.InboxTrigger, TriggerID: "mail", Workflow: "review", Project: "repo", Reason: "cannot read",
			NextActions: []string{"goworker triggers password mail", "goworker triggers log mail", "goworker triggers pause mail"}},
	}
	if !reflect.DeepEqual(inbox.Items, want) {
		t.Fatalf("inbox = %+v, want %+v", inbox.Items, want)
	}
	var list client.TriggerList
	get("/triggers", &list)
	for _, trigger := range list.Triggers {
		if trigger.Failing != (trigger.ID != "fine") {
			t.Errorf("trigger %s failing = %t", trigger.ID, trigger.Failing)
		}
	}
}

// The parent of a branch that failed is the task to look at.
func TestInboxLeavesOutFailedBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, workflow := range []string{"demo", tasks.ParallelWorkflow("demo", "both", "left", "Left")} {
		if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: workflow, Project: "p", Signature: strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
		claimed, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := db.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{reader: db}
	items, err := s.failureItems(ctx, list, storage.HubStatus{})
	if err != nil || len(items) != 1 || items[0].TaskID != "t_0001" {
		t.Errorf("failures = %+v, %v, want only t_0001", items, err)
	}
	page, err := db.ListPage(ctx, 10, "")
	if err != nil || len(page.Tasks) != 2 || page.Tasks[0].Superseded || !page.Tasks[1].Superseded {
		t.Errorf("page = %+v, %v, want only the branch superseded", page.Tasks, err)
	}
}

// A branch goes on or ends with its parent, so nothing offers to run it again.
func TestBranchActionsNeverRunItAlone(t *testing.T) {
	t.Parallel()
	branch := tasks.Task{ID: "t_0002", ParentID: "t_0001", Workflow: tasks.ParallelWorkflow("demo", "both", "left", "Left"), Status: tasks.Paused}
	branch.Reason = tasks.PauseProviderLimit
	if got := pauseActions(branch, nil); !slices.Equal(got, []string{"goworker cancel t_0002"}) {
		t.Errorf("actions of a paused branch = %q", got)
	}
	branch.Status = tasks.Failed
	if got := failureActions(branch); !slices.Equal(got, []string{`goworker handle t_0002 --note "..."`}) {
		t.Errorf("actions of a failed branch = %q", got)
	}
}

// TestRetainedWorkStaysInTheInbox checks that only a recovery decision takes
// the unsaved work of a task out of the inbox, and that it holds no project.
func TestRetainedWorkStaysInTheInbox(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		workflow string
		handle   bool
		resubmit bool
		want     []string
	}{
		{name: "open", workflow: "test", want: []string{"show", "retry", "keep", "discard"}},
		{name: "handled", workflow: "test", handle: true, want: []string{"show", "retry", "keep", "discard"}},
		{name: "resubmitted", workflow: "test", resubmit: true, want: []string{"show", "retry", "keep", "discard"}},
		{name: "branch", workflow: tasks.ParallelWorkflow("test", "both", "left", "Left"), want: []string{"show", "keep", "discard"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openFeedStore(t)
			handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
			ctx := t.Context()
			revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
			if err != nil {
				t.Fatal(err)
			}
			request := storage.Request{Project: "repo", Workflow: tt.workflow, Signature: testSignature}
			if _, err := db.Submit(ctx, revision.ID, request); err != nil {
				t.Fatal(err)
			}
			task, err := db.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Interrupt(ctx, task.ID, task.AttemptID, "preserve failed workspace", tasks.Delivery{}, storage.HoldTask); err != nil {
				t.Fatal(err)
			}
			if tt.handle {
				if err := db.Handle(ctx, task.ID, "seen"); err != nil {
					t.Fatal(err)
				}
			}
			if tt.resubmit {
				if _, err := db.Submit(ctx, revision.ID, request); err != nil {
					t.Fatal(err)
				}
			}
			want := make([]string, len(tt.want))
			for i, action := range tt.want {
				want[i] = "goworker recover " + action + " " + task.ID
			}
			inbox := getFeedJSON[client.Inbox](t, handler, "/inbox")
			if len(inbox.Items) != 1 || inbox.Items[0].TaskID != task.ID || !inbox.Items[0].Retained || inbox.Items[0].Holds != "" ||
				!slices.Equal(inbox.Items[0].NextActions, want) {
				t.Fatalf("inbox = %+v, want %s with %q", inbox, task.ID, want)
			}
			if status := getFeedJSON[client.HubStatus](t, handler, "/hub"); len(status.Held) != 0 || !slices.Equal(status.Retained, []string{task.ID}) {
				t.Fatalf("hub status = %+v", status)
			}
			if _, err := db.Reconcile(ctx, task.ID, "discard", nil); err != nil {
				t.Fatal(err)
			}
			if inbox := getFeedJSON[client.Inbox](t, handler, "/inbox"); len(inbox.Items) != 0 {
				t.Fatalf("inbox after recovery = %+v", inbox)
			}
			if status := getFeedJSON[client.HubStatus](t, handler, "/hub"); len(status.Retained) != 0 {
				t.Fatalf("hub status after recovery = %+v", status)
			}
		})
	}
}
