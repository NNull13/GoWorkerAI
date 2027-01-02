package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

// tokenFixture is an API over a published configuration with one fire trigger
// and a scoped token named bot.
type tokenFixture struct {
	db      *sqlite.Store
	hub     *hub.Hub
	handler http.Handler
	secret  string
	now     time.Time
}

// createToken creates a scoped token through the API and returns its secret.
func createToken(t *testing.T, handler http.Handler, name string) string {
	t.Helper()
	w := postJSON(handler, "/tokens", `{"name":"`+name+`","expires_in":"1h"}`, testOperatorToken)
	var token client.Token
	if err := json.Unmarshal(w.Body.Bytes(), &token); err != nil || token.Path == "" || token.State != "active" {
		t.Fatalf("create token = %d %s", w.Code, w.Body)
	}
	data, err := os.ReadFile(token.Path)
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimSpace(string(data))
	if strings.Contains(w.Body.String(), secret) {
		t.Fatal("the response holds the secret")
	}
	return secret
}

func newTokenFixture(t *testing.T) *tokenFixture {
	t.Helper()
	f := &tokenFixture{db: openFeedStore(t), now: time.Now()}
	f.hub = hub.New(hub.Deps{Store: f.db, StateDir: t.TempDir(), Specs: manifest.Adapters{{Name: "fake"}}, Now: func() time.Time { return f.now }})
	config := `{
		"apiVersion":"goworker/v1",
		"projects":{"repo":{"root":"/repo"}},
		"profiles":{"reviewer":{"adapter":"fake"}},
		"workflows":{"review":{"projects":["repo"],"steps":[{"id":"review","type":"agent","profile":"reviewer"},{"id":"approve","type":"approval","of":["review"]}]}},
		"triggers":{"test":{"source":"fire","project":"repo","target":{"workflow":"review"}}}
	}`
	if _, err := f.hub.Publish(t.Context(), []byte(config), "none", true); err != nil {
		t.Fatal(err)
	}
	f.handler = NewHandler(f.hub, f.db, testOperatorToken)
	f.secret = createToken(t, f.handler, "bot")
	return f
}

func (f *tokenFixture) post(path, body, token string) *httptest.ResponseRecorder {
	return postJSON(f.handler, path, body, token)
}

func (f *tokenFixture) submit(t *testing.T, token string) client.Task {
	t.Helper()
	w := f.post("/tasks", `{"workflow":"review","project":"repo"}`, token)
	var task client.Task
	if err := json.Unmarshal(w.Body.Bytes(), &task); w.Code != http.StatusOK || err != nil {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	return task
}

// lastActor is the actor of a task's newest event of a kind.
func (f *tokenFixture) lastActor(t *testing.T, id string, kind tasks.EventKind) tasks.Actor {
	t.Helper()
	events, err := f.db.Events(t.Context(), id, kind)
	if err != nil || len(events) == 0 {
		t.Fatalf("events of %s = %+v, %v", id, events, err)
	}
	var data struct {
		Actor tasks.Actor `json:"actor"`
	}
	if err := json.Unmarshal(events[len(events)-1].Data, &data); err != nil {
		t.Fatal(err)
	}
	return data.Actor
}

func requireProblem(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("response = %d %s, want %d %s", w.Code, w.Body, status, code)
	}
}

// TestScopeOfEveryOperatorRoute is the whole policy: a route that is added or
// changes scope must be written here too.
func TestScopeOfEveryOperatorRoute(t *testing.T) {
	want := map[string]string{
		"POST /tasks":                        client.ScopeOperate,
		"POST /config/preview":               client.ScopeOperate,
		"POST /decisions/try":                client.ScopeOperate,
		"POST /tasks/{id}/cancel":            client.ScopeOperate,
		"POST /tasks/{id}/handle":            client.ScopeOperate,
		"POST /tasks/{id}/repin":             client.ScopeOperate,
		"POST /approvals/{id}":               client.ScopeOperate,
		"POST /triggers/{id}/fire":           client.ScopeOperate,
		"POST /config":                       client.ScopeAll,
		"POST /tasks/{id}/deliver":           client.ScopeAll,
		"POST /tasks/{id}/resolve":           client.ScopeAll,
		"POST /tasks/{id}/path":              client.ScopeAll,
		"POST /tasks/{id}/answer":            client.ScopeOperate,
		"POST /tasks/{id}/recovery/{action}": client.ScopeAll,
		"POST /storage/prune":                client.ScopeAll,
		"POST /shutdown":                     client.ScopeAll,
		"POST /pause":                        client.ScopeAll,
		"POST /resume":                       client.ScopeAll,
		"POST /autonomy/pause":               client.ScopeAll,
		"POST /autonomy/resume":              client.ScopeAll,
		"POST /start-approval":               client.ScopeAll,
		"POST /tasks/{id}/start":             client.ScopeAll,
		"POST /triggers/try":                 client.ScopeAll,
		"POST /triggers/{id}/start":          client.ScopeAll,
		"POST /triggers/{id}/password":       client.ScopeAll,
		"POST /triggers/{id}/key":            client.ScopeAll,
		"POST /triggers/{id}/pause":          client.ScopeAll,
		"POST /triggers/{id}/resume":         client.ScopeAll,
		"POST /tools/try":                    client.ScopeAll,
		"POST /functions/{name}":             client.ScopeAll,
		"POST /functions/{name}/discard":     client.ScopeAll,
		"POST /functions/{name}/check":       client.ScopeAll,
		"POST /functions/{name}/try":         client.ScopeAll,
		"POST /functions/{name}/publish":     client.ScopeAll,
		"POST /languages/{name}/install":     client.ScopeAll,
		"POST /secrets/{name}":               client.ScopeAll,
		"POST /tokens":                       client.ScopeAll,
		"POST /tokens/{name}/revoke":         client.ScopeAll,
	}
	f := newTokenFixture(t)
	fill := strings.NewReplacer("{id}", "id", "{name}", "bot", "{action}", "retry")
	for _, route := range (&server{}).operatorRoutes() {
		if strings.HasPrefix(route.pattern, "GET ") {
			if route.scope != client.ScopeOperate {
				t.Errorf("%s is a read and names scope %q", route.pattern, route.scope)
			}
			continue
		}
		scope, listed := want[route.pattern]
		if !listed || route.scope != scope {
			t.Errorf("%s has scope %q, want %q (listed: %t): decide who may call it", route.pattern, route.scope, scope, listed)
			continue
		}
		delete(want, route.pattern)
		t.Run(route.pattern, func(t *testing.T) {
			path := fill.Replace(strings.TrimPrefix(route.pattern, "POST "))
			// A malformed body stops the routes that a token reaches.
			w := f.post(path, "{", f.secret)
			if scope == client.ScopeAll {
				requireProblem(t, w, http.StatusForbidden, "PERSON_REQUIRED")
				if !strings.Contains(w.Body.String(), "a person must do this") {
					t.Fatalf("message = %s", w.Body)
				}
			} else if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
				t.Fatalf("token refused: %d %s", w.Code, w.Body)
			}
		})
	}
	for pattern := range want {
		t.Errorf("%s is not registered", pattern)
	}
	if got, err := f.db.Tokens(t.Context()); err != nil || len(got) != 1 || !got[0].RevokedAt.IsZero() {
		t.Fatalf("tokens = %+v, %v", got, err)
	}
}

func TestUnclassifiedMutationNeedsAPerson(t *testing.T) {
	f := newTokenFixture(t)
	s := &server{hub: f.hub, reader: f.db, operatorToken: []byte(testOperatorToken)}
	for _, scope := range []string{"", "read", client.ScopeAll} {
		handler := s.requireOperator(scope, func(http.ResponseWriter, *http.Request) { t.Errorf("scope %q let the token in", scope) })
		requireProblem(t, postJSON(handler, "/new", "", f.secret), http.StatusForbidden, "PERSON_REQUIRED")
	}
}

// A token stored with a scope this build does not know can do nothing.
func TestUnknownTokenScopeIsRefused(t *testing.T) {
	f := newTokenFixture(t)
	r := httptest.NewRequest(http.MethodPost, "/tasks", http.NoBody)
	w := httptest.NewRecorder()
	ctx := t.Context()
	secret := "secret-of-a-newer-build"
	odd := storage.Token{Name: "odd", Hash: sha256Hex(secret), Scope: "admin", CreatedAt: f.now, ExpiresAt: f.now.Add(time.Hour)}
	if err := f.db.CreateToken(ctx, odd); err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+secret)
	f.handler.ServeHTTP(w, r)
	requireProblem(t, w, http.StatusForbidden, "PERSON_REQUIRED")
}

func TestTokenDecidesNothingAtAnApproval(t *testing.T) {
	f := newTokenFixture(t)
	task := f.submit(t, f.secret)
	claimed, err := f.db.Claim(t.Context())
	if err != nil || claimed.ID != task.ID {
		t.Fatalf("claim = %+v, %v", claimed, err)
	}
	if err := f.db.Advance(t.Context(), claimed.ID, claimed.AttemptID, storage.StepCompletion{Evidence: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	gate := storage.Gate{Hash: hash, Subject: json.RawMessage(`{}`), Expires: f.now.Add(time.Hour), MaxRevisions: 1}
	if err := f.db.PauseApproval(t.Context(), claimed.ID, claimed.AttemptID, gate); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"decision":"approve","hash":"` + hash + `"}`, `{"decision":"reject","hash":"` + hash + `","reason":"no"}`,
		`{"decision":"approve","hash":"` + hash + `"}`, `{"decision":"reject","hash":"` + hash + `","reason":"no"}`,
	} {
		requireProblem(t, f.post("/approvals/ap_0001", body, f.secret), http.StatusForbidden, "PERSON_REQUIRED")
	}
	if got, err := f.db.Approval(t.Context(), "ap_0001"); err != nil || got.State != tasks.Pending {
		t.Fatalf("approval after the refusals = %+v, %v", got, err)
	}
	if w := f.post("/approvals/ap_0001", `{"decision":"request_changes","hash":"`+hash+`","feedback":"rename it"}`, f.secret); w.Code != http.StatusOK {
		t.Fatalf("request changes = %d %s", w.Code, w.Body)
	}
	if got := f.lastActor(t, task.ID, tasks.ApprovalChangesRequested); got != (tasks.Actor{Kind: tasks.ActorToken, Name: "bot"}) {
		t.Fatalf("actor = %+v", got)
	}
}

func TestTokenCancelsOnlyWhatItSubmitted(t *testing.T) {
	f := newTokenFixture(t)
	mine, theirs := f.submit(t, f.secret), f.submit(t, testOperatorToken)
	if mine.Source != "token/bot" || theirs.Source != "operator" {
		t.Fatalf("sources = %q, %q", mine.Source, theirs.Source)
	}
	fired := f.post("/triggers/test/fire", `{"request_id":"one"}`, f.secret)
	var triggered client.Task
	if err := json.Unmarshal(fired.Body.Bytes(), &triggered); err != nil || triggered.ID == "" {
		t.Fatalf("fire = %d %s", fired.Code, fired.Body)
	}
	for _, path := range []string{"/tasks/" + theirs.ID + "/cancel", "/tasks/" + triggered.ID + "/cancel", "/tasks/" + mine.ID + "/cancel?tree=true"} {
		requireProblem(t, f.post(path, "", f.secret), http.StatusForbidden, "PERSON_REQUIRED")
	}
	requireProblem(t, f.post("/tasks/t_9999/cancel", "", f.secret), http.StatusNotFound, "NOT_FOUND")
	if w := f.post("/tasks/"+mine.ID+"/cancel", "", f.secret); w.Code != http.StatusOK {
		t.Fatalf("cancel its own task = %d %s", w.Code, w.Body)
	}
	if w := f.post("/tasks/"+theirs.ID+"/cancel", "", testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("operator cancel = %d %s", w.Code, w.Body)
	}
	bot := tasks.Actor{Kind: tasks.ActorToken, Name: "bot"}
	for _, tt := range []struct {
		id   string
		kind tasks.EventKind
		want tasks.Actor
	}{
		{mine.ID, tasks.EventKind(tasks.Queued), bot},
		{mine.ID, tasks.EventKind(tasks.Cancelled), bot},
		{triggered.ID, tasks.EventKind(tasks.Queued), bot},
		{theirs.ID, tasks.EventKind(tasks.Cancelled), tasks.Actor{Kind: tasks.ActorOperator}},
	} {
		if got := f.lastActor(t, tt.id, tt.kind); got != tt.want {
			t.Errorf("actor of %s %s = %+v, want %+v", tt.id, tt.kind, got, tt.want)
		}
	}
}

func TestExpiredAndRevokedTokensAreRefusedEverywhere(t *testing.T) {
	f := newTokenFixture(t)
	check := func(state string) {
		t.Helper()
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			r := httptest.NewRequest(method, "/tasks", http.NoBody)
			r.Header.Set("Authorization", "Bearer "+f.secret)
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, r)
			requireProblem(t, w, http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID")
			if !strings.Contains(w.Body.String(), "bot is "+state) {
				t.Fatalf("message = %s", w.Body)
			}
		}
		tokens := getFeedJSON[client.TokenList](t, f.handler, "/tokens").Tokens
		if len(tokens) != 1 || tokens[0].State != state || tokens[0].Path != "" {
			t.Fatalf("tokens = %+v", tokens)
		}
	}
	f.now = f.now.Add(time.Hour)
	check("expired")
	f.now = f.now.Add(-time.Hour)
	f.submit(t, f.secret)
	if w := f.post("/tokens/bot/revoke", "", testOperatorToken); w.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", w.Code, w.Body)
	}
	check("revoked")
}

func TestWhoAmI(t *testing.T) {
	f := newTokenFixture(t)
	ask := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/whoami", http.NoBody)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		return w
	}
	if got := strings.TrimSpace(ask(testOperatorToken).Body.String()); got != `{"actor":{"kind":"operator"},"scope":"all"}` {
		t.Fatalf("operator = %s", got)
	}
	var bot client.Identity
	if err := json.Unmarshal(ask(f.secret).Body.Bytes(), &bot); err != nil || bot.Actor != (client.Actor{Kind: "token", Name: "bot"}) ||
		bot.Scope != client.ScopeOperate || bot.ExpiresAt == nil {
		t.Fatalf("token = %+v, %v", bot, err)
	}
	requireProblem(t, ask(""), http.StatusUnauthorized, "OPERATOR_TOKEN_REQUIRED")
	requireProblem(t, ask("other"), http.StatusUnauthorized, "OPERATOR_TOKEN_INVALID")
}

func TestCreateTokenProblemsAndDefaults(t *testing.T) {
	f := newTokenFixture(t)
	for _, tt := range []struct {
		body, code string
		status     int
	}{
		{`{"name":"../x"}`, "INPUT_INVALID", http.StatusBadRequest},
		{`{"name":"x","expires_in":"soon"}`, "INVALID_REQUEST", http.StatusBadRequest},
		{`{"name":"x","expires_in":"-1h"}`, "INPUT_INVALID", http.StatusBadRequest},
		{`{"name":"x","scope":"all"}`, "INVALID_REQUEST", http.StatusBadRequest},
		{`{"name":"bot"}`, "CONFLICT", http.StatusConflict},
	} {
		requireProblem(t, f.post("/tokens", tt.body, testOperatorToken), tt.status, tt.code)
	}
	requireProblem(t, f.post("/tokens/nobody/revoke", "", testOperatorToken), http.StatusNotFound, "NOT_FOUND")
	var token client.Token
	w := f.post("/tokens", `{"name":"second"}`, testOperatorToken)
	if err := json.Unmarshal(w.Body.Bytes(), &token); err != nil || token.ExpiresAt.Sub(token.CreatedAt) != 30*24*time.Hour || token.Scope != client.ScopeOperate {
		t.Fatalf("default token = %+v, %v", token, err)
	}
}

// Neither a secret nor its hash leaves the token's file and the store's column.
func TestTokenSecretsStayOutOfResponsesAndEvents(t *testing.T) {
	f := newTokenFixture(t)
	f.submit(t, f.secret)
	var seen []string
	for _, path := range []string{"/tokens", "/events", "/tasks", "/hub"} {
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, operatorRequest(http.MethodGet, path, nil))
		seen = append(seen, w.Body.String())
	}
	seen = append(seen, f.post("/config", "", f.secret).Body.String(), f.post("/tokens/bot/revoke", "", testOperatorToken).Body.String(),
		f.post("/tasks", "", f.secret).Body.String())
	for _, text := range seen {
		if strings.Contains(text, f.secret) || strings.Contains(text, sha256Hex(f.secret)) {
			t.Fatalf("a secret or its hash leaked: %s", text)
		}
	}
	if !slices.ContainsFunc(seen, func(text string) bool { return strings.Contains(text, "token_created") }) {
		t.Fatal("the feed does not show the token's creation")
	}
}

// A token answers the questions of the work that it asked for, and no others.
func TestTokenAnswersForItsOwnTasks(t *testing.T) {
	f := newTokenFixture(t)
	ask := func(task client.Task) {
		t.Helper()
		claimed, err := f.db.Claim(t.Context())
		if err != nil || claimed.ID != task.ID {
			t.Fatalf("claim = %+v, %v, want %s", claimed, err, task.ID)
		}
		if err := f.db.PauseQuestion(t.Context(), claimed.ID, claimed.AttemptID, "", json.RawMessage(`{"number":1,"step":"review","text":"Which order?"}`)); err != nil {
			t.Fatal(err)
		}
	}
	own, other := f.submit(t, f.secret), f.submit(t, testOperatorToken)
	ask(own)
	ask(other)
	child, err := f.db.Submit(t.Context(), own.Revision, storage.Request{Workflow: "review", Project: "repo", ParentTaskID: own.ID, Source: "task:" + own.ID, Signature: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	ask(client.Task{ID: child.ID})

	if item := getFeedJSON[client.Inbox](t, f.handler, "/inbox").Items; len(item) != 3 || item[0].AnswerNeeded == nil || item[0].AnswerNeeded.Text != "Which order?" || !strings.HasPrefix(item[0].NextActions[0], "goworker answer ") {
		t.Fatalf("inbox = %+v", item)
	}
	if task := getFeedJSON[client.Task](t, f.handler, "/tasks/"+own.ID); task.AnswerNeeded == nil || task.AnswerNeeded.Number != 1 {
		t.Fatalf("task = %+v", task)
	}
	const body = `{"number":1,"answer":"812"}`
	requireProblem(t, f.post("/tasks/"+other.ID+"/answer", body, f.secret), http.StatusForbidden, "PERSON_REQUIRED")
	requireProblem(t, f.post("/tasks/"+own.ID+"/answer", `{"number":1,"answer":" "}`, f.secret), http.StatusBadRequest, "INPUT_INVALID")
	for id, token := range map[string]string{own.ID: f.secret, child.ID: f.secret, other.ID: testOperatorToken} {
		if w := f.post("/tasks/"+id+"/answer", body, token); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"ready"`) {
			t.Errorf("answer %s = %d %s", id, w.Code, w.Body)
		}
	}
	if actor := f.lastActor(t, own.ID, tasks.QuestionAnswered); !strings.Contains(actor.Kind+actor.Name, "bot") {
		t.Errorf("actor = %+v", actor)
	}
	if w := f.post("/tasks/"+own.ID+"/answer", body, f.secret); w.Code != http.StatusConflict {
		t.Errorf("late answer = %d %s", w.Code, w.Body)
	}
	task := getFeedJSON[client.Task](t, f.handler, "/tasks/"+own.ID)
	if task.AnswerNeeded != nil || len(task.Answers) != 1 || task.Answers[0].Answer != "812" {
		t.Errorf("task = %+v", task)
	}
	result := getFeedJSON[client.TaskResult](t, f.handler, "/tasks/"+own.ID+"/result")
	if result.Task != own.ID || result.Finished {
		t.Errorf("result = %+v", result)
	}
	if list := getFeedJSON[client.WorkflowList](t, f.handler, "/workflows"); len(list.Workflows) != 1 || list.Workflows[0].Name != "review" {
		t.Errorf("workflows = %+v", list)
	}
}
