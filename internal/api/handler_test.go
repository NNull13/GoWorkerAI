package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/delivery"
	"github.com/NNull13/GoWorkerAI/v2/internal/hub/fault"
	"github.com/NNull13/GoWorkerAI/v2/internal/manifest"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage"
	"github.com/NNull13/GoWorkerAI/v2/internal/storage/sqlite"
	"github.com/NNull13/GoWorkerAI/v2/internal/tasks"
	gitws "github.com/NNull13/GoWorkerAI/v2/internal/workspaces/git"
)

func TestHandlerRejectsInvalidRequests(t *testing.T) {
	handler := NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken)
	for _, tt := range []struct {
		name, path, body, message string
	}{
		{"unknown field", "/tasks", `{"unknown":true}`, `json: unknown field "unknown"`},
		{"trailing JSON", "/config", "{} {}", "expected a single JSON request"},
		{"malformed JSON", "/approvals/id", "{", "unexpected EOF"},
		{"publication limit", "/config", strings.Repeat(" ", 2<<20) + "{}", "http: request body too large"},
		{"submission limit", "/tasks", strings.Repeat(" ", 128<<10) + "{}", "http: request body too large"},
		{"decision limit", "/approvals/id", strings.Repeat(" ", 96<<10) + "{}", "http: request body too large"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, operatorRequest(http.MethodPost, tt.path, strings.NewReader(tt.body)))
			if response.Code != http.StatusBadRequest || response.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("response = %d %v, want JSON bad request", response.Code, response.Header())
			}
			want := fmt.Sprintf("{\"code\":\"INVALID_REQUEST\",\"message\":%q}\n", tt.message)
			if response.Body.String() != want {
				t.Errorf("body = %q, want %q", response.Body.String(), want)
			}
		})
	}
}

func TestRespondUnsavedState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, code, message string
		err                 error
		status              int
	}{
		{name: "full disk", err: fmt.Errorf("write decision: %w", storage.ErrDiskFull), status: http.StatusInsufficientStorage, code: "DISK_FULL",
			message: "The disk is full. Nothing already saved was lost. Free up disk space and try again."},
		{name: "retained work", err: storage.Describe(delivery.ErrWorkNotSaved, "the work still cannot be saved"), status: http.StatusConflict,
			code: "WORK_NOT_SAVED", message: "the work still cannot be saved"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			respond(response, nil, tt.err)
			var problem client.ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
				t.Fatal(err)
			}
			if response.Code != tt.status || problem.Code != tt.code || problem.Message != tt.message {
				t.Fatalf("response = %d, %+v", response.Code, problem)
			}
		})
	}
}

func TestUsageDaysQuery(t *testing.T) {
	for _, tt := range []struct {
		query string
		days  int
		bad   bool
	}{
		{"", 0, false}, {"days=30", 30, false}, {"days=500", 500, false},
		{"days=0", 0, true}, {"days=-1", 0, true}, {"days=x", 0, true},
		{"days=1&days=2", 0, true}, {"limit=1", 0, true},
	} {
		query, err := url.ParseQuery(tt.query)
		if err != nil {
			t.Fatal(err)
		}
		days, err := usageDays(query)
		if (err != nil) != tt.bad || days != tt.days {
			t.Errorf("usageDays(%q) = %d, %v", tt.query, days, err)
		}
	}
	for _, path := range []string{"/usage?days=0", "/team/work?days=0"} {
		response := httptest.NewRecorder()
		NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken).ServeHTTP(response, operatorRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_REQUEST") {
			t.Fatalf("%s = %d %s", path, response.Code, response.Body.String())
		}
	}
}

// operatorPaths lists every operator route.
var operatorPaths = func() (routes []struct{ method, path string }) {
	fill := strings.NewReplacer("{id}", "id", "{name}", "id", "{action}", "retry")
	for _, route := range (&server{}).operatorRoutes() {
		method, path, _ := strings.Cut(route.pattern, " ")
		routes = append(routes, struct{ method, path string }{method, fill.Replace(path)})
	}
	return routes
}()

func TestOperatorRoutesRequireOperatorToken(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	for _, route := range operatorPaths {
		for _, tt := range []struct {
			name    string
			headers []string
			status  int
			code    string
		}{
			{"missing", nil, http.StatusUnauthorized, "OPERATOR_TOKEN_REQUIRED"},
			{"wrong", []string{"Bearer wrong-token"}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
			{"prefix", []string{"Bearer " + testOperatorToken[:len(testOperatorToken)-1]}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
			{"basic", []string{"Basic " + testOperatorToken}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
			{"duplicate", []string{"Bearer " + testOperatorToken, "Bearer " + testOperatorToken}, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID"},
		} {
			t.Run(route.method+" "+route.path+" "+tt.name, func(t *testing.T) {
				r := httptest.NewRequest(route.method, route.path, strings.NewReader("{"))
				for _, header := range tt.headers {
					r.Header.Add("Authorization", header)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != tt.status || !strings.Contains(w.Body.String(), `"code":"`+tt.code+`"`) {
					t.Fatalf("response = %d %s", w.Code, w.Body.String())
				}
			})
		}
		t.Run(route.method+" "+route.path+" valid", func(t *testing.T) {
			// A malformed body proves the request reached the route's handler.
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, operatorRequest(route.method, route.path, strings.NewReader("{")))
			if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
				t.Fatalf("response = %d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestShutdownRoute(t *testing.T) {
	f := newTokenFixture(t)
	for _, tt := range []struct {
		name       string
		canStop    bool
		token      string
		wantStatus int
		wantCode   string
		wantStops  int
	}{
		{"operator", true, testOperatorToken, http.StatusOK, "", 1},
		{"scoped token", true, f.secret, http.StatusForbidden, "PERSON_REQUIRED", 0},
		{"no credential", true, "", http.StatusUnauthorized, "OPERATOR_TOKEN_REQUIRED", 0},
		{"daemon that cannot stop", false, testOperatorToken, http.StatusNotImplemented, "SHUTDOWN_UNAVAILABLE", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stops := 0
			var options []Option
			if tt.canStop {
				options = append(options, WithShutdown(func() { stops++ }))
			}
			w := postJSON(NewHandler(f.hub, f.db, testOperatorToken, options...), "/shutdown", "", tt.token)
			if w.Code != tt.wantStatus || stops != tt.wantStops {
				t.Fatalf("response = %d %s, stops = %d, want %d and %d", w.Code, w.Body, stops, tt.wantStatus, tt.wantStops)
			}
			if tt.wantCode != "" {
				requireProblem(t, w, tt.wantStatus, tt.wantCode)
			} else if got := strings.TrimSpace(w.Body.String()); got != `{"accepted":true}` {
				t.Fatalf("body = %s", got)
			}
		})
	}
}

func TestEmptyOperatorTokenRefusesMutations(t *testing.T) {
	handler := NewHandler(hub.New(hub.Deps{}), nil, "")
	for _, auth := range []string{"", "Bearer ", "Bearer x"} {
		r := httptest.NewRequest(http.MethodPost, "/resume", http.NoBody)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%q: response = %d %s", auth, w.Code, w.Body.String())
		}
	}
}

func TestOperatorRoutesRejectForeignBearer(t *testing.T) {
	handler := NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken)
	for _, route := range operatorPaths {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			r := httptest.NewRequest(route.method, route.path, http.NoBody)
			r.Header.Set("Authorization", "Bearer token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"OPERATOR_TOKEN_INVALID"`) {
				t.Fatalf("response = %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// TestOperatorGuardFollowsTheMatchedRoute checks that authorization is bound
// to the handler the mux dispatches to, not to a decoded or cleaned path.
func TestOperatorGuardFollowsTheMatchedRoute(t *testing.T) {
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	// Encoded separators decode to an agent path, but the mux matches the
	// escaped segments and dispatches to the operator handler.
	for _, target := range []string{
		"/approvals/..%2Fagent%2Fv1%2Fnotes",
		"/approvals/x%2F..%2F..%2Fagent%2Fv1%2Fnotes",
		"/tasks/..%2F..%2Fagent%2Fv1%2Fnotes/cancel",
		"/tasks/x%2F..%2F..%2Fagent%2Fv1%2Fx/recovery/retry",
	} {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"decision":"approve"}`))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"code":"OPERATOR_TOKEN_REQUIRED"`) {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
	// Dot segments never reach a handler: the mux redirects to the clean
	// path, whose handler is guarded in turn.
	for _, target := range []string{"/agent/v1/../approvals/id", "/agent/v1/x/../../resume"} {
		r := httptest.NewRequest(http.MethodPost, target, strings.NewReader("{}"))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code < 300 || w.Code >= 400 {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
	for _, target := range []string{"/agent/v1/../approvals", "/agent/v1/x/../../tasks"} {
		r := operatorRequest(http.MethodGet, target, nil)
		r.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code < 300 || w.Code >= 400 {
			t.Errorf("%s: status %d, body %s", target, w.Code, w.Body.String())
		}
	}
}

func TestDecideRequestResolvesDecision(t *testing.T) {
	for _, tt := range []struct {
		name string
		req  client.DecisionRequest
		want tasks.Decision
		bad  string
	}{
		{"approve", client.DecisionRequest{Decision: "approve"}, tasks.Approve, ""},
		{"reject", client.DecisionRequest{Decision: "reject"}, tasks.Reject, ""},
		{"request changes", client.DecisionRequest{Decision: "request_changes", Feedback: "fix it"}, tasks.RequestChanges, ""},
		{"no decision", client.DecisionRequest{}, "", "decision is required"},
		{"unknown decision", client.DecisionRequest{Decision: "maybe"}, "", "unknown decision"},
		{"feedback with approve", client.DecisionRequest{Decision: "approve", Feedback: "x"}, "", "only valid with request_changes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decisionOf(tt.req)
			if tt.bad != "" {
				if err == nil || !strings.Contains(err.Error(), tt.bad) {
					t.Fatalf("decision error = %v, want %q", err, tt.bad)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("decision = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

// A body without a decision must never reject the work.
func TestDecideEndpointRefusesUnclearBodies(t *testing.T) {
	handler := NewHandler(hub.New(hub.Deps{}), nil, testOperatorToken)
	for _, body := range []string{
		`{"hash":"h"}`,
		`{"approve":true,"hash":"h"}`,
		`{"decision":"sideways","hash":"h"}`,
		`{"decision":"reject","hash":"h","reason":"no","feedback":"x"}`,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, operatorRequest(http.MethodPost, "/approvals/ap_0001", strings.NewReader(body)))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_REQUEST"`) {
			t.Errorf("%s: response = %d %s", body, response.Code, response.Body.String())
		}
	}
}

func TestRevisionErrorsMapToProblems(t *testing.T) {
	for _, tt := range []struct {
		kind   fault.ErrorKind
		status int
		code   string
	}{
		{fault.FeedbackInvalid, http.StatusBadRequest, "FEEDBACK_INVALID"},
		{fault.RevisionLimit, http.StatusConflict, "REVISION_LIMIT"},
	} {
		response := httptest.NewRecorder()
		respond(response, nil, &fault.Error{Kind: tt.kind, Err: errors.New("detail")})
		if response.Code != tt.status || !strings.Contains(response.Body.String(), `"code":"`+tt.code+`"`) {
			t.Errorf("kind %d: response = %d %s", tt.kind, response.Code, response.Body.String())
		}
	}
}

func TestAuthorityProblemChanges(t *testing.T) {
	for _, tt := range []struct {
		code string
		want bool
	}{{"AUTHORITY_CONFIRMATION", true}, {"OTHER", false}} {
		w := httptest.NewRecorder()
		problem(w, 409, tt.code, &fault.Error{Kind: fault.AuthorityConfirmation, Err: errors.New("changed"), Changes: []string{"profile/a", "workflow/b"}, Stops: []string{"t_0001"}})
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		got, ok := body["changes"]
		stops, listed := body["stops"]
		if ok != tt.want || listed != tt.want || (ok && (!reflect.DeepEqual(got, []any{"profile/a", "workflow/b"}) || !reflect.DeepEqual(stops, []any{"t_0001"}))) {
			t.Fatalf("%s: %v", tt.code, body)
		}
	}
}

func TestFailedDeliveryNeedsAPerson(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	config := `{"apiVersion":"goworker/v1","projects":{"repo":{"root":"/repo"}},"profiles":{"agent":{"adapter":"fake"}},
		"rails":{"git":{"protected_branches":["release"]}},
		"workflows":{"demo":{"projects":["repo"],"steps":[{"id":"write","type":"agent","profile":"agent"}]}}}`
	rev, err := db.Publish(ctx, "none", []byte(config), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	finish := func(status tasks.Status, work tasks.Delivery) tasks.Task {
		if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "repo", Signature: strings.Repeat("0", 64)}); err != nil {
			t.Fatal(err)
		}
		task, err := db.Claim(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Finish(ctx, task.ID, task.AttemptID, status, "", work); err != nil {
			t.Fatal(err)
		}
		return task
	}
	empty := finish(tasks.Succeeded, tasks.Delivery{})
	task := finish(tasks.Succeeded, tasks.Delivery{Branch: "goworker/x", Commit: strings.Repeat("a", 40)})
	failure := `{"into":"it's","method":"squash","keep_branch":true,"reason":"the merge into it's has conflicts","conflicts":["a.go"]}`
	if err := db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.DeliveryFailed, Data: json.RawMessage(failure)}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir(), Specs: manifest.Adapters{{Name: agents.Fake}}, Workspace: gitws.New()}), db, testOperatorToken)
	get := func(path string, into any) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
		if err := json.Unmarshal(w.Body.Bytes(), into); w.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s = %d %s", path, w.Code, w.Body)
		}
	}
	var inbox client.Inbox
	get("/inbox", &inbox)
	want := []string{"goworker deliver " + task.ID + ` --into 'it'\''s' --squash --keep-branch`,
		"goworker resolve " + task.ID + ` --into 'it'\''s'`, "goworker handle " + task.ID + ` --note "..."`}
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != client.InboxDelivery || inbox.Items[0].TaskID != task.ID ||
		inbox.Items[0].Reason == "" || !slices.Equal(inbox.Items[0].Conflicts, []string{"a.go"}) || !slices.Equal(inbox.Items[0].NextActions, want) {
		t.Fatalf("inbox = %+v", inbox)
	}
	if len(inbox.Ready) != 0 {
		t.Errorf("ready = %+v, want none while the delivery is a failure", inbox.Ready)
	}
	var detail client.Task
	get("/tasks/"+task.ID, &detail)
	if detail.Integration == nil || detail.Integration.State != client.IntegrationFailed || detail.Integration.At == nil {
		t.Errorf("integration = %+v", detail.Integration)
	}

	scoped := createToken(t, handler, "bot")
	for _, tt := range []struct {
		name, id, body, token string
		status                int
		code                  string
	}{
		{"no token", task.ID, "{}", "", http.StatusUnauthorized, "OPERATOR_TOKEN"},
		{"unknown field", task.ID, `{"push":true}`, testOperatorToken, http.StatusBadRequest, "INVALID"},
		{"unconfirmed protected branch", task.ID, `{"into":"release"}`, testOperatorToken, http.StatusConflict, "RAIL_BLOCKED"},
		{"wrong confirmation", task.ID, `{"into":"release","confirm_protected":"main"}`, testOperatorToken, http.StatusConflict, "RAIL_BLOCKED"},
		{"scoped token", task.ID, `{}`, scoped, http.StatusForbidden, "PERSON_REQUIRED"},
		{"scoped token that confirms the protected branch", task.ID, `{"into":"release","confirm_protected":"release"}`, scoped, http.StatusForbidden, "PERSON_REQUIRED"},
		{"scoped token with a dry run", task.ID, `{"dry_run":true}`, scoped, http.StatusForbidden, "PERSON_REQUIRED"},
		{"no work", empty.ID, "{}", testOperatorToken, http.StatusConflict, "CONFLICT"},
		{"unknown task", "t_9999", "{}", testOperatorToken, http.StatusNotFound, "NOT_FOUND"},
	} {
		if w := postJSON(handler, "/tasks/"+tt.id+"/deliver", tt.body, tt.token); w.Code != tt.status || !strings.Contains(w.Body.String(), tt.code) {
			t.Errorf("%s: %d %s, want %d %s", tt.name, w.Code, w.Body, tt.status, tt.code)
		}
	}

	// A list says only where finished deliveries went, so a commit leads to its task.
	listed := func() *client.Integration {
		var page client.TaskPage
		get("/tasks", &page)
		return page.Tasks[len(page.Tasks)-1].Integration
	}
	if got := listed(); got != nil {
		t.Errorf("listed integration of a failed delivery = %+v", got)
	}

	if w := postJSON(handler, "/tasks/"+task.ID+"/handle", `{"note":"merged by hand"}`, testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("handle = %d %s", w.Code, w.Body)
	}
	get("/inbox", &inbox)
	if len(inbox.Items) != 0 {
		t.Errorf("inbox after handle = %+v", inbox)
	}

	if err := db.RecordTaskEvent(ctx, task.ID, tasks.Event{Kind: tasks.Delivered, Data: json.RawMessage(`{"into":"develop","commit":"abc"}`)}); err != nil {
		t.Fatal(err)
	}
	if got := listed(); got == nil || got.State != client.IntegrationDelivered || got.Into != "develop" || got.Commit != "abc" {
		t.Errorf("listed integration = %+v", got)
	}

	finished := finish(tasks.Succeeded, tasks.Delivery{Branch: "goworker/y", Commit: strings.Repeat("b", 40)})
	inbox = client.Inbox{}
	get("/inbox", &inbox)
	if len(inbox.Items) != 0 || len(inbox.Ready) != 1 || inbox.Ready[0].Kind != client.InboxReady || inbox.Ready[0].TaskID != finished.ID ||
		inbox.Ready[0].NextActions[0] != "goworker deliver "+finished.ID {
		t.Errorf("inbox with finished work = %+v", inbox)
	}
}

// postJSON posts body to path with token as the bearer credential; an empty
// token sends no Authorization header.
func postJSON(handler http.Handler, path, body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestHandleEndpointMarksFailedTasksHandled(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	submit := func() tasks.Task {
		task, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: strings.Repeat("0", 64)})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	failed := submit()
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(ctx, claimed.ID, claimed.AttemptID, tasks.Failed, "boom", tasks.Delivery{}); err != nil {
		t.Fatal(err)
	}
	queued := submit()
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)

	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"ok"}`, "token"); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "OPERATOR_TOKEN_INVALID") {
		t.Fatalf("foreign token: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"ok"}`, ""); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "OPERATOR_TOKEN_REQUIRED") {
		t.Fatalf("missing token: %d %s", w.Code, w.Body.String())
	}
	for name, tt := range map[string]struct {
		path, body, code string
		status           int
	}{
		"blank note":   {"/tasks/" + failed.ID + "/handle", `{"note":"  "}`, "NOTE_INVALID", http.StatusBadRequest},
		"missing note": {"/tasks/" + failed.ID + "/handle", `{}`, "NOTE_INVALID", http.StatusBadRequest},
		"long note":    {"/tasks/" + failed.ID + "/handle", `{"note":"` + strings.Repeat("x", 501) + `"}`, "NOTE_INVALID", http.StatusBadRequest},
		"unknown":      {"/tasks/" + failed.ID + "/handle", `{"note":"x","extra":1}`, "INVALID_REQUEST", http.StatusBadRequest},
		"open task":    {"/tasks/" + queued.ID + "/handle", `{"note":"x"}`, "CONFLICT", http.StatusConflict},
		"missing task": {"/tasks/t_9999/handle", `{"note":"x"}`, "NOT_FOUND", http.StatusNotFound},
	} {
		w := postJSON(handler, tt.path, tt.body, testOperatorToken)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), `"code":"`+tt.code+`"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if got, _ := db.Get(ctx, failed.ID); got.Handled() {
		t.Fatalf("rejected requests handled the task: %+v", got)
	}

	w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":" fixed by hand "}`, testOperatorToken)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"accepted":true}` {
		t.Fatalf("handle: %d %s", w.Code, w.Body.String())
	}
	list := httptest.NewRecorder()
	handler.ServeHTTP(list, operatorRequest(http.MethodGet, "/tasks", nil))
	var page client.TaskPage
	if err := json.Unmarshal(list.Body.Bytes(), &page); err != nil || len(page.Tasks) != 2 {
		t.Fatalf("list: %v %s", err, list.Body.String())
	}
	got := page.Tasks
	if !got[0].Handled || got[0].HandledAt == nil || got[0].HandledNote != "fixed by hand" || got[1].Handled {
		t.Fatalf("handled fields: %+v", got)
	}
	events, err := db.Events(ctx, failed.ID, tasks.TaskHandled)
	if err != nil || len(events) != 1 || string(events[0].Data) != `{"actor":{"kind":"operator"},"note":"fixed by hand"}` {
		t.Fatalf("events: %+v %v", events, err)
	}
	// The length rule counts the submitted bytes, before trimming.
	edge := strings.Repeat("x", 500)
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+edge+`"}`, testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("boundary note: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+edge+` "}`, testOperatorToken); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "NOTE_INVALID") {
		t.Fatalf("trailing whitespace past 500 bytes: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+strings.Repeat("é", 250)+`"}`, testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("500 multibyte bytes: %d %s", w.Code, w.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+failed.ID+"/handle", `{"note":"`+strings.Repeat("é", 251)+`"}`, testOperatorToken); w.Code != http.StatusBadRequest {
		t.Fatalf("502 multibyte bytes: %d %s", w.Code, w.Body.String())
	}
}

func TestRejectedApprovalIsReportedAsRejected(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rev, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Submit(ctx, rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: strings.Repeat("0", 64)}); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	if err := db.PauseApproval(ctx, claimed.ID, claimed.AttemptID, storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	w := postJSON(handler, "/approvals/ap_0001", `{"decision":"reject","hash":"`+hash+`","reason":"no"}`, testOperatorToken)
	if w.Code != http.StatusOK {
		t.Fatalf("reject: %d %s", w.Code, w.Body.String())
	}
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, operatorRequest(http.MethodGet, "/tasks/"+claimed.ID, nil))
	var task client.Task
	if err := json.Unmarshal(r.Body.Bytes(), &task); err != nil || task.Status != client.TaskRejected || task.Reason != "no" {
		t.Fatalf("task: %v %s", err, r.Body.String())
	}
	if w := postJSON(handler, "/tasks/"+claimed.ID+"/handle", `{"note":"x"}`, testOperatorToken); w.Code != http.StatusConflict {
		t.Fatalf("handling a rejected task: %d %s", w.Code, w.Body.String())
	}
}

func TestRepinEndpointRefusesTasksNotHeld(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rev, err := db.Publish(t.Context(), "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := db.Submit(t.Context(), rev.ID, storage.Request{Workflow: "demo", Project: "sandbox", Signature: strings.Repeat("0", 64)})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db, StateDir: t.TempDir()}), db, testOperatorToken)
	for _, tt := range []struct {
		name, path, token, code string
		status                  int
	}{
		{"missing token", "/tasks/" + queued.ID + "/repin", "", "OPERATOR_TOKEN_REQUIRED", http.StatusUnauthorized},
		{"foreign token", "/tasks/" + queued.ID + "/repin", "token", "OPERATOR_TOKEN_INVALID", http.StatusUnauthorized},
		{"queued task", "/tasks/" + queued.ID + "/repin", testOperatorToken, "CONFLICT", http.StatusConflict},
		{"missing task", "/tasks/t_9999/repin", testOperatorToken, "NOT_FOUND", http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := postJSON(handler, tt.path, "", tt.token)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), `"code":"`+tt.code+`"`) {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestReportRoute(t *testing.T) {
	ctx := t.Context()
	db := openFeedStore(t)
	revision, err := db.Publish(ctx, "none", []byte("{}"), storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.Submit(ctx, revision.ID, storage.Request{Workflow: "demo", Project: "repo",
		Signature: "0000000000000000000000000000000000000000000000000000000000000000",
		Inputs:    json.RawMessage(`{"summary":"hello","board_id":"B-1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(hub.New(hub.Deps{Store: db}), db, testOperatorToken)
	report := getFeedJSON[client.TaskReport](t, handler, "/tasks/"+task.ID+"/report")
	if report.Task.ID != task.ID || report.Task.Summary != "hello" || report.Task.BoardID != "B-1" || report.Task.Status != client.TaskQueued ||
		report.Totals.Tasks != 1 || report.Steps == nil || report.Checks == nil || report.Approvals == nil {
		t.Fatalf("report = %+v", report)
	}
	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, operatorRequest(http.MethodGet, "/tasks/t_9999/report", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing task = %d: %s", missing.Code, missing.Body.String())
	}
}

func TestDoctorConfigChecksActiveProjects(t *testing.T) {
	t.Parallel()
	db, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	h := hub.New(hub.Deps{Store: db, Specs: manifest.Adapters{{Name: agents.Fake}}, StateDir: t.TempDir()})
	handler := NewHandler(h, db, testOperatorToken)

	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, operatorRequest(http.MethodGet, "/config/doctor", nil))
	requireProblem(t, missing, http.StatusNotFound, "NOT_FOUND")

	root := filepath.Join(t.TempDir(), "missing")
	data := fmt.Appendf(nil, `{"apiVersion":"goworker/v1","projects":{"missing":{"root":%q}},"profiles":{"dev":{"adapter":"fake"}},"workflows":{"demo":{"projects":["missing"],"steps":[{"id":"work","type":"agent","profile":"dev"}]}}}`, root)
	revision, err := db.Publish(t.Context(), "none", data, storage.DispatchLimits{MaxSlots: 1})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, operatorRequest(http.MethodGet, "/config/doctor", nil))
	var result client.ConfigDoctor
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || result.Revision.ID != revision.ID || len(result.Projects) != 1 {
		t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
	}
	project := result.Projects[0]
	if project.Project != "missing" || project.Folder != root || project.OK || !strings.Contains(project.Status, "folder does not exist") {
		t.Fatalf("unexpected project diagnostic: %+v", project)
	}
}
