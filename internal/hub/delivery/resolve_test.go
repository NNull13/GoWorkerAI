package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/api"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/hubtest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// conflicted returns a finished task whose delivery into develop failed.
func conflicted(t *testing.T, f *deliverFixture) tasks.Task {
	t.Helper()
	task := f.succeed(t)
	f.commit(t, "shared", "theirs\n")
	if _, err := f.Deliver(t.Context(), task.ID, client.DeliverTaskRequest{}); err == nil || !strings.Contains(err.Error(), "goworker resolve "+task.ID) {
		t.Fatalf("Deliver = %v, want a conflict that names the way out", err)
	}
	return task
}

func TestReturnConflictDelivers(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"merge", "squash"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			f := newDeliverFixture(t, "", `"git":{"integrate":{"into":["develop"]}}`)
			// The first task must not deliver itself.
			f.publish(t, "", "")
			hubtest.StartHub(t, f.Hub)
			task := conflicted(t, f)
			tip := hubtest.RecoveryGit(t, f.root, "rev-parse", "develop")
			// Automatic delivery must leave a resolution to a person.
			f.publish(t, "", `"git":{"integrate":{"into":["develop"]}}`)

			f.work = "work and theirs\n"
			resolver, err := f.ReturnConflict(t.Context(), task.ID, "", "")
			if err != nil || resolver.BaseTaskID != task.ID || resolver.Workflow != task.Workflow ||
				!strings.Contains(resolver.Acceptance, "Conflicting files: shared") {
				t.Fatalf("ReturnConflict = %+v, %v", resolver, err)
			}
			again, err := f.ReturnConflict(t.Context(), task.ID, "develop", "")
			if err != nil || again.ID != resolver.ID || !again.Deduplicated {
				t.Fatalf("repeated ReturnConflict = %+v, %v", again, err)
			}
			done := hubtest.WaitForStatus(t, f.Intake.Store, resolver.ID, tasks.Succeeded)
			f.Background.Wait()
			if got := hubtest.RecoveryGit(t, f.root, "rev-parse", "develop"); got != tip {
				t.Fatalf("develop moved to %s before a person delivered", got)
			}
			resolves, _, err := f.ResolutionLinks(t.Context(), done)
			_, resolvedBy, otherErr := f.ResolutionLinks(t.Context(), task)
			if errors.Join(err, otherErr) != nil || resolves != task.ID || len(resolvedBy) != 1 || resolvedBy[0] != resolver.ID {
				t.Fatalf("links = %q, %q, %v", resolves, resolvedBy, errors.Join(err, otherErr))
			}
			got, err := f.Deliver(t.Context(), done.ID, client.DeliverTaskRequest{Method: method})
			if err != nil || got.State != client.IntegrationDelivered || got.Into != "develop" {
				t.Fatalf("Deliver = %+v, %v", got, err)
			}
			if data := hubtest.RecoveryGit(t, f.root, "show", "develop:shared"); data != "work and theirs" {
				t.Errorf("develop:shared = %q", data)
			}
			hubtest.RecoveryGit(t, f.root, "merge-base", "--is-ancestor", tip, "develop")
			hubtest.RecoveryGit(t, f.root, "merge-base", "--is-ancestor", tip, done.Delivery.Commit)
			hubtest.RecoveryGit(t, f.root, "merge-base", "--is-ancestor", task.Delivery.Commit, done.Delivery.Commit)
			if _, err := f.ReturnConflict(t.Context(), task.ID, "", ""); !errors.Is(err, storage.ErrConflict) {
				t.Errorf("ReturnConflict after the delivery = %v", err)
			}
		})
	}
}

func TestReturnConflictReplacesWorkWithMarkers(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := conflicted(t, f)
	f.work = "" // the agent changes nothing
	first, err := f.ReturnConflict(t.Context(), task.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	done := hubtest.WaitForStatus(t, f.Intake.Store, first.ID, tasks.Succeeded)
	if done.Delivery == nil {
		t.Fatal("the resolution has no work")
	}
	tip := hubtest.RecoveryGit(t, f.root, "rev-parse", "develop")
	if _, err := f.Deliver(t.Context(), done.ID, client.DeliverTaskRequest{}); err == nil || !strings.Contains(err.Error(), "markers are left unresolved in shared") {
		t.Fatalf("Deliver = %v", err)
	}
	if got := hubtest.RecoveryGit(t, f.root, "rev-parse", "develop"); got != tip {
		t.Fatalf("develop moved to %s", got)
	}
	f.work = "both\n"
	second, err := f.ReturnConflict(t.Context(), task.ID, "", "")
	if err != nil || second.ID == first.ID || second.Deduplicated {
		t.Fatalf("ReturnConflict after markers = %+v, %v", second, err)
	}
	hubtest.WaitForStatus(t, f.Intake.Store, second.ID, tasks.Succeeded)
}

func TestReturnConflictWithoutAConflict(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := f.succeed(t)
	if _, err := f.ReturnConflict(t.Context(), task.ID, "", ""); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "no conflict") {
		t.Fatalf("ReturnConflict = %v", err)
	}
	if _, resolvedBy, err := f.ResolutionLinks(t.Context(), task); err != nil || len(resolvedBy) != 0 {
		t.Fatalf("resolved by %q, %v", resolvedBy, err)
	}
}

func TestReturnConflictBlocksTheApprovalOfMarkers(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := conflicted(t, f)
	f.gate = true
	f.publish(t, "", "")
	f.work = ""
	resolver, err := f.ReturnConflict(t.Context(), task.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	// The hub asks for changes by itself until no revision is left, and only then waits for a person.
	for deadline := time.Now().Add(hubtest.Wait); ; time.Sleep(5 * time.Millisecond) {
		requested, err := f.Intake.Store.Events(t.Context(), resolver.ID, tasks.ApprovalChangesRequested)
		if err != nil {
			t.Fatal(err)
		}
		if len(requested) == workflows.DefaultMaxRevisions {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hub asked for changes %d times, want %d", len(requested), workflows.DefaultMaxRevisions)
		}
	}
	hubtest.WaitForStatus(t, f.Intake.Store, resolver.ID, tasks.AwaitingApproval)
	item := hubtest.SoleApproval(t, f.Intake.Store)
	var subject struct {
		Risk json.RawMessage `json:"risk"`
	}
	if err := json.Unmarshal(item.Subject, &subject); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(subject.Risk), "unresolved conflict markers in shared") {
		t.Fatalf("risk = %s", subject.Risk)
	}
	if _, err := f.Decide(t.Context(), item.ID, item.Hash, tasks.Approve, ""); err == nil {
		t.Fatal("approved markers without a reason")
	}
}

func TestReturnConflictOfADeletedFile(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := f.succeed(t)
	if err := os.Remove(filepath.Join(f.root, "shared")); err != nil {
		t.Fatal(err)
	}
	hubtest.RecoveryGit(t, f.root, "commit", "-qam", "remove shared")
	f.work = "" // keeping the file as the merge left it is a decision
	resolver, err := f.ReturnConflict(t.Context(), task.ID, "develop", "")
	if err != nil || !strings.Contains(resolver.Acceptance, "no markers") {
		t.Fatalf("ReturnConflict = %+v, %v", resolver, err)
	}
	done := hubtest.WaitForStatus(t, f.Intake.Store, resolver.ID, tasks.Succeeded)
	if _, err := f.Deliver(t.Context(), done.ID, client.DeliverTaskRequest{}); err != nil {
		t.Fatal(err)
	}
	if data := hubtest.RecoveryGit(t, f.root, "show", "develop:shared"); data != "work" {
		t.Errorf("develop:shared = %q", data)
	}
}

func TestReturnConflictAfterAnInterruption(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.Quicken(f.Hub)
	ctx, stop := context.WithCancel(t.Context())
	ran := make(chan error)
	go func() { ran <- f.Run(ctx) }()
	task := conflicted(t, f)
	stop()
	if err := <-ran; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	first, err := f.ReturnConflict(t.Context(), task.ID, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Intake.Store.Claim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.Intake.Store.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}

	report, err := f.Recovery(t.Context(), first.ID)
	if err != nil || !slices.Equal(report.Actions, []string{"discard", "keep"}) {
		t.Fatalf("Recovery = %q, %v", report.Actions, err)
	}
	if _, err := f.RecoverAction(t.Context(), first.ID, "retry"); !errors.Is(err, storage.ErrConflict) || !strings.Contains(err.Error(), "goworker resolve "+task.ID) {
		t.Fatalf("retry = %v", err)
	}
	// Until it is recovered, it is still the task that resolves the conflict.
	again, err := f.ReturnConflict(t.Context(), task.ID, "", "")
	if err != nil || again.ID != first.ID {
		t.Fatalf("ReturnConflict before the recovery = %+v, %v", again, err)
	}
	if _, err := f.RecoverAction(t.Context(), first.ID, "discard"); err != nil {
		t.Fatal(err)
	}
	_, _, err = f.Submit(t.Context(), storage.Request{
		Workflow: first.Workflow, Project: first.Project, Inputs: first.Inputs, BaseTaskID: first.BaseTaskID, Acceptance: first.Acceptance,
	})
	if err == nil || !strings.Contains(err.Error(), "goworker resolve "+task.ID) {
		t.Fatalf("resubmit = %v", err)
	}
	second, err := f.ReturnConflict(t.Context(), task.ID, "", "")
	if err != nil || second.ID == first.ID || second.Deduplicated {
		t.Fatalf("ReturnConflict after the recovery = %+v, %v", second, err)
	}
}

func TestResolveRoute(t *testing.T) {
	t.Parallel()
	f := newDeliverFixture(t, "", "")
	hubtest.StartHub(t, f.Hub)
	task := conflicted(t, f)
	handler := api.NewHandler(f.Hub, f.Intake.Store, "token")
	call := func(method, path, body string, into any) {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if err := json.Unmarshal(response.Body.Bytes(), into); response.Code != http.StatusOK || err != nil {
			t.Fatalf("%s %s = %d %s", method, path, response.Code, response.Body)
		}
	}
	inbox := func() (actions []string) {
		var value client.Inbox
		call(http.MethodGet, "/inbox", "", &value)
		for _, item := range value.Items {
			if item.TaskID == task.ID {
				actions = item.NextActions
			}
		}
		return actions
	}
	if actions := inbox(); !slices.Contains(actions, "goworker resolve "+task.ID+" --into develop") {
		t.Fatalf("actions = %q", actions)
	}
	f.work = "both\n"
	var resolver, original client.Task
	call(http.MethodPost, "/tasks/"+task.ID+"/resolve", `{}`, &resolver)
	if resolver.Resolves != task.ID {
		t.Fatalf("resolve = %+v", resolver)
	}
	hubtest.WaitForStatus(t, f.Intake.Store, resolver.ID, tasks.Succeeded)
	call(http.MethodGet, "/tasks/"+task.ID, "", &original)
	if !slices.Equal(original.ResolvedBy, []string{resolver.ID}) {
		t.Errorf("resolved_by = %q", original.ResolvedBy)
	}
	if actions := inbox(); actions != nil {
		t.Errorf("the original still asks for %q", actions)
	}
}
