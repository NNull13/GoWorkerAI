package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

func TestEndpoints(t *testing.T) {
	const revision = `{"id":"rev1","data":"e30="}`
	const task = `{"id":"t_0001","seq":1,"revision":"rev1","workflow":"plan","project":"demo","inputs":{"active":true},"status":"queued","handled":false,"step":0,"attempt_id":"a1","reason":"example","deduplicated":true,"source":"agent","parent_id":"t_0000"}`
	const taskDetail = `{"id":"t_0000","seq":0,"revision":"rev1","workflow":"plan","project":"demo","inputs":{},"status":"running","handled":false,"step":0,"steps":[{"step":0,"step_id":"plan","profile":"lead","provider":"fake","duration_ms":5,"tokens_in":10,"tokens_out":2,"tokens_cached":8,"cost_micro_usd":null}],"deduplicated":false,"source":"operator","children":["t_0001"]}`
	const event = `{"seq":1,"task_id":"t_0001","kind":"submitted","step":0,"data":{"action":"queue"},"at":"2026-12-19T12:00:00Z"}`
	const approval = `{"id":"ap1","task_id":"t_0001","attempt_id":"a1","step":2,"hash":"full-hash","subject":{"step":2},"state":"pending","expires_at":"2026-12-19T12:00:00Z"}`

	tests := []struct {
		name, method, path, request, response string
		invoke                                func(*client.Client, context.Context) (any, error)
	}{
		{"get config", http.MethodGet, "/config", "", revision, asAny((*client.Client).GetConfig)},
		{"publish config", http.MethodPost, "/config", `{"expected":"none","config":{},"confirm":true}`, revision,
			asAny(func(c *client.Client, ctx context.Context) (client.Revision, error) {
				return c.PublishConfig(ctx, client.PublishConfigRequest{Expected: "none", Config: json.RawMessage("{}"), Confirm: true})
			})},
		{"preview config", http.MethodPost, "/config/preview", `{"config":{}}`,
			`{"active":"rev1","changes":[{"kind":"changed","thing":"step","name":"build","workflow":"fix","field":"prompt","old":"a","new":"b","permission":false}],"authority":[],"stops":["t_0001"]}`,
			asAny(func(c *client.Client, ctx context.Context) (client.ConfigPreview, error) {
				return c.PreviewConfig(ctx, client.PreviewConfigRequest{Config: json.RawMessage("{}")})
			})},
		{"list tasks", http.MethodGet, "/tasks", "", `{"tasks":[` + task + `]}`,
			asAny(func(c *client.Client, ctx context.Context) (client.TaskPage, error) {
				return c.ListTasks(ctx, client.ListTasksOptions{})
			})},
		{"list older tasks", http.MethodGet, "/tasks?before=t_0005&limit=50", "", `{"tasks":[` + task + `],"next":"t_0001"}`,
			asAny(func(c *client.Client, ctx context.Context) (client.TaskPage, error) {
				return c.ListTasks(ctx, client.ListTasksOptions{Limit: 50, Before: "t_0005"})
			})},
		{"submit task", http.MethodPost, "/tasks", `{"workflow":"plan","project":"demo","inputs":{"active":true},"key":"retry"}`, task,
			asAny(func(c *client.Client, ctx context.Context) (client.Task, error) {
				return c.SubmitTask(ctx, client.SubmitTaskRequest{Workflow: "plan", Project: "demo", Inputs: json.RawMessage(`{"active":true}`), Key: "retry"})
			})},
		{"submit task with default inputs", http.MethodPost, "/tasks", `{"workflow":"plan","project":"demo","inputs":{}}`, task,
			asAny(func(c *client.Client, ctx context.Context) (client.Task, error) {
				return c.SubmitTask(ctx, client.SubmitTaskRequest{Workflow: "plan", Project: "demo"})
			})},
		{"get task", http.MethodGet, "/tasks/t_0001", "", task,
			asAny(func(c *client.Client, ctx context.Context) (client.Task, error) {
				return c.GetTask(ctx, "t_0001")
			})},
		{"get parent task", http.MethodGet, "/tasks/t_0000", "", taskDetail,
			asAny(func(c *client.Client, ctx context.Context) (client.Task, error) {
				return c.GetTask(ctx, "t_0000")
			})},
		{"task events", http.MethodGet, "/tasks/t_0001/events", "", `{"events":[` + event + `]}`,
			asAny(func(c *client.Client, ctx context.Context) (client.EventList, error) {
				return c.TaskEvents(ctx, "t_0001")
			})},
		{"repin task", http.MethodPost, "/tasks/t_0001/repin", "", task,
			asAny(func(c *client.Client, ctx context.Context) (client.Task, error) {
				return c.RepinTask(ctx, "t_0001")
			})},
		{"choose path", http.MethodPost, "/tasks/t_0001/path", `{"decision":"route","path":"big"}`, task,
			asAny(func(c *client.Client, ctx context.Context) (client.Task, error) {
				return c.ChoosePath(ctx, "t_0001", client.ChoosePathRequest{Decision: "route", Path: "big"})
			})},
		{"try decision", http.MethodPost, "/decisions/try", `{"decision":{"type":"decision"},"values":{"input.amount":1000.50}}`, `{"step":"","path":"big","by":"rules"}`,
			asAny(func(c *client.Client, ctx context.Context) (client.TaskDecision, error) {
				return c.TryDecision(ctx, client.TryDecisionRequest{Decision: json.RawMessage(`{"type":"decision"}`), Values: map[string]json.RawMessage{"input.amount": json.RawMessage("1000.50")}})
			})},
		{"cancel task", http.MethodPost, "/tasks/t_0001/cancel", "", `{"accepted":true}`,
			asAny(func(c *client.Client, ctx context.Context) (client.Acceptance, error) {
				return c.CancelTask(ctx, "t_0001")
			})},
		{"list approvals", http.MethodGet, "/approvals", "", `{"approvals":[` + approval + `]}`, asAny((*client.Client).ListApprovals)},
		{"get approval", http.MethodGet, "/approvals/ap1", "", approval,
			asAny(func(c *client.Client, ctx context.Context) (client.Approval, error) {
				return c.GetApproval(ctx, "ap1")
			})},
		{"decide approval", http.MethodPost, "/approvals/ap1", `{"decision":"reject","hash":"full-hash","reason":"declined"}`, `{"accepted":true}`,
			asAny(func(c *client.Client, ctx context.Context) (client.Acceptance, error) {
				return c.Decide(ctx, "ap1", client.DecisionRequest{Decision: client.DecisionReject, Hash: "full-hash", Reason: "declined"})
			})},
		{"request changes", http.MethodPost, "/approvals/ap1", `{"decision":"request_changes","hash":"full-hash","feedback":"rename it"}`, `{"accepted":true}`,
			asAny(func(c *client.Client, ctx context.Context) (client.Acceptance, error) {
				return c.Decide(ctx, "ap1", client.DecisionRequest{Decision: client.DecisionRequestChanges, Hash: "full-hash", Feedback: "rename it"})
			})},
		{"resume", http.MethodPost, "/resume", "", `{"resumed":true}`, asAny((*client.Client).Resume)},
		{"shutdown", http.MethodPost, "/shutdown", "", `{"accepted":true}`, asAny((*client.Client).Shutdown)},
		{"pause", http.MethodPost, "/pause", "", `{"paused":true}`, asAny(func(c *client.Client, ctx context.Context) (client.PauseResult, error) {
			return c.Pause(ctx, "")
		})},
		{"pause with reason", http.MethodPost, "/pause?reason=lunch+%26+more", "", `{"paused":true}`, asAny(func(c *client.Client, ctx context.Context) (client.PauseResult, error) {
			return c.Pause(ctx, "lunch & more")
		})},
		{"cancel tree", http.MethodPost, "/tasks/t_0001/cancel?tree=true", "", `{"accepted":true,"cancelled":["t_0001","t_0002"]}`,
			asAny(func(c *client.Client, ctx context.Context) (client.Acceptance, error) {
				return c.CancelTaskTree(ctx, "t_0001")
			})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := startSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tt.method || r.URL.RequestURI() != tt.path || r.Host != "local" {
					t.Errorf("got %s %s (host %s), want %s %s (host local)", r.Method, r.URL.RequestURI(), r.Host, tt.method, tt.path)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tt.request != "" {
					if got := r.Header.Get("Content-Type"); got != "application/json" {
						t.Errorf("request content type = %q", got)
					}
					assertJSON(t, string(body), tt.request)
				} else if len(body) != 0 {
					t.Errorf("unexpected request body %q", body)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tt.response)
			}))
			got, err := tt.invoke(c, t.Context())
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			assertJSON(t, string(raw), tt.response)
		})
	}
}

func TestResourceIDs(t *testing.T) {
	for _, id := range []string{"a/b?param#fragment", ".", "..", "%2F", "a b"} {
		t.Run(id, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /tasks/{id}/events", func(w http.ResponseWriter, r *http.Request) {
				if got := r.PathValue("id"); got != id || r.URL.RawQuery != "" {
					t.Errorf("routed ID = %q, query = %q, want ID %q", got, r.URL.RawQuery, id)
				}
				_, _ = io.WriteString(w, `{"events":[]}`)
			})
			c := startSocket(t, mux)
			if _, err := c.TaskEvents(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		})
	}
	c := client.New(socketPath(t))
	if _, err := c.GetTask(t.Context(), ""); !errors.Is(err, client.ErrInvalidID) {
		t.Fatalf("empty ID: got %v, want ErrInvalidID", err)
	}
}

func TestStructuredError(t *testing.T) {
	c := startSocket(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"code":"REVISION_CONFLICT","message":"stale revision","changes":["profile/a"],"stops":["t_1"]}`)
	}))
	_, err := c.PublishConfig(t.Context(), client.PublishConfigRequest{Expected: "stale", Config: json.RawMessage("{}")})
	var problem *client.APIError
	if !errors.As(err, &problem) || problem.StatusCode != http.StatusConflict ||
		problem.Code != "REVISION_CONFLICT" || problem.Message != "stale revision" || len(problem.Changes) != 1 || problem.Changes[0] != "profile/a" || len(problem.Stops) != 1 || problem.Stops[0] != "t_1" {
		t.Fatalf("expected structured revision conflict, got %v", err)
	}
	for _, want := range []*client.APIError{
		{StatusCode: http.StatusConflict}, {Code: "REVISION_CONFLICT"},
		{StatusCode: http.StatusConflict, Code: "REVISION_CONFLICT"},
	} {
		if !errors.Is(err, want) {
			t.Errorf("%+v does not match %+v", problem, want)
		}
	}
	if errors.Is(err, &client.APIError{}) ||
		errors.Is(err, &client.APIError{StatusCode: http.StatusNotFound, Code: "REVISION_CONFLICT"}) {
		t.Errorf("unexpected error match for %+v", problem)
	}
}

func TestTransportError(t *testing.T) {
	c := client.New(socketPath(t))
	_, err := c.ListTasks(t.Context(), client.ListTasksOptions{})
	var transportErr *client.TransportError
	if !errors.As(err, &transportErr) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing Unix socket error, got %v", err)
	}
}

func TestContextCancellation(t *testing.T) {
	started := make(chan struct{})
	c := startSocket(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.ListTasks(ctx, client.ListTasksOptions{})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not reach server")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context cancellation, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client did not cancel request")
	}
	deadline, cancelDeadline := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelDeadline()
	if _, err := c.ListTasks(deadline, client.ListTasksOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected expired deadline, got %v", err)
	}
}

func TestRequestLimits(t *testing.T) {
	c := client.New(socketPath(t))
	ctx := t.Context()
	_, publishErr := c.PublishConfig(ctx, client.PublishConfigRequest{Config: json.RawMessage(`"` + strings.Repeat("a", 2<<20) + `"`)})
	_, submitErr := c.SubmitTask(ctx, client.SubmitTaskRequest{Inputs: json.RawMessage(`"` + strings.Repeat("a", 128<<10) + `"`)})
	_, decideErr := c.Decide(ctx, "ap1", client.DecisionRequest{Reason: strings.Repeat("<", 24<<10)})
	for method, err := range map[string]error{"publish": publishErr, "submit": submitErr, "decide": decideErr} {
		if !errors.Is(err, client.ErrRequestTooLarge) {
			t.Errorf("%s: expected ErrRequestTooLarge, got %v", method, err)
		}
	}
}

func TestOversizedResponse(t *testing.T) {
	c := startSocket(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "[]")
		w.(http.Flusher).Flush()
		padding := strings.Repeat(" ", 64<<10)
		for range 128 {
			if _, err := io.WriteString(w, padding); err != nil {
				return
			}
		}
	}))
	if _, err := c.ListTasks(t.Context(), client.ListTasksOptions{}); !errors.Is(err, client.ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}
}

func TestInvalidResponse(t *testing.T) {
	t.Run("trailing JSON", func(t *testing.T) {
		c := startSocket(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "[] {}")
		}))
		if _, err := c.ListTasks(t.Context(), client.ListTasksOptions{}); err == nil {
			t.Fatal("expected invalid response error")
		}
	})
	t.Run("redirect", func(t *testing.T) {
		c := startSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/tasks" {
				t.Error("client followed a redirect from the daemon")
			}
			http.Redirect(w, r, "/other-route", http.StatusFound)
		}))
		if _, err := c.ListTasks(t.Context(), client.ListTasksOptions{}); err == nil || !strings.Contains(err.Error(), "302 Found") {
			t.Fatalf("expected redirect response error, got %v", err)
		}
	})
}

func TestOperatorTokenGoesWithEveryRequest(t *testing.T) {
	socket := socketPath(t)
	tokenPath := client.OperatorTokenPath(filepath.Dir(socket))
	seen := make(chan string, 1)
	c := startSocketAt(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"tasks":[],"events":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"accepted":true}`)
	}))
	expect := func(want string) {
		t.Helper()
		if got := <-seen; got != want {
			t.Errorf("request = %q, want %q", got, want)
		}
	}

	if _, err := c.CancelTask(t.Context(), "t_1"); err != nil {
		t.Fatal(err)
	}
	expect("POST ")
	if err := os.WriteFile(tokenPath, []byte("operator-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListTasks(t.Context(), client.ListTasksOptions{}); err != nil {
		t.Fatal(err)
	}
	expect("GET Bearer operator-secret")
	// Waiting for events uses a client of its own with a longer timeout.
	if _, err := c.Events(t.Context(), 0, client.EventsOptions{Wait: time.Second}); err != nil {
		t.Fatal(err)
	}
	expect("GET Bearer operator-secret")
	if _, err := c.CancelTask(t.Context(), "t_1"); err != nil {
		t.Fatal(err)
	}
	expect("POST Bearer operator-secret")
	// The token is read per request, so a restarted daemon's new token is used.
	if err := os.WriteFile(tokenPath, []byte("rotated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelTask(t.Context(), "t_1"); err != nil {
		t.Fatal(err)
	}
	expect("POST Bearer rotated")

	if err := os.Remove(tokenPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tokenPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelTask(t.Context(), "t_1"); err == nil || !strings.Contains(err.Error(), "read operator token") {
		t.Fatalf("unreadable token error = %v", err)
	}
}

func TestTokenFileReplacesTheOperatorToken(t *testing.T) {
	socket := socketPath(t)
	seen := make(chan string, 1)
	startSocketAt(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	scoped := filepath.Join(filepath.Dir(socket), "bot.token")
	for path, secret := range map[string]string{client.OperatorTokenPath(filepath.Dir(socket)): "operator-secret", scoped: "bot-secret"} {
		if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := client.NewWithTokenFile(socket, scoped)
	t.Cleanup(c.CloseIdleConnections)
	expect := func(want string) {
		t.Helper()
		if got := <-seen; got != want {
			t.Errorf("request = %q, want %q", got, want)
		}
	}
	// WhoAmI is the one read that sends the credential.
	if _, err := c.WhoAmI(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect("GET /whoami Bearer bot-secret")
	if _, err := c.RevokeToken(t.Context(), "other"); err != nil {
		t.Fatal(err)
	}
	expect("POST /tokens/other/revoke Bearer bot-secret")
	if err := os.Remove(scoped); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CancelTask(t.Context(), "t_1"); err != nil {
		t.Fatal(err)
	}
	expect("POST /tasks/t_1/cancel ")
}

func asAny[T any](fn func(*client.Client, context.Context) (T, error)) func(*client.Client, context.Context) (any, error) {
	return func(c *client.Client, ctx context.Context) (any, error) {
		return fn(c, ctx)
	}
}

func assertJSON(t *testing.T, got, want string) {
	t.Helper()
	var gotJSON, wantJSON any
	if err := json.Unmarshal([]byte(got), &gotJSON); err != nil {
		t.Errorf("decode actual JSON: %v", err)
		return
	}
	if err := json.Unmarshal([]byte(want), &wantJSON); err != nil {
		t.Errorf("decode expected JSON: %v", err)
		return
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Errorf("got JSON %s, want %s", got, want)
	}
}

func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "goworker-client-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "hub.sock")
}

func startSocket(t *testing.T, handler http.Handler) *client.Client {
	t.Helper()
	return startSocketAt(t, socketPath(t), handler)
}

func startSocketAt(t *testing.T, socket string, handler http.Handler) *client.Client {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve Unix socket: %v", err)
		}
	}()
	c := client.New(socket)
	t.Cleanup(func() {
		c.CloseIdleConnections()
		_ = server.Close()
		<-done
	})
	return c
}

func TestOperatorRefusalRetriesOnceWithTheNewCredential(t *testing.T) {
	socket := socketPath(t)
	tokenPath := client.OperatorTokenPath(filepath.Dir(socket))
	if err := os.WriteFile(tokenPath, []byte("before-restart"), 0o600); err != nil {
		t.Fatal(err)
	}
	var seen []string
	c := startSocketAt(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer after-restart" {
			// The daemon restarted with a new credential while the request was sent.
			_ = os.WriteFile(tokenPath, []byte("after-restart"), 0o600)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"OPERATOR_TOKEN_INVALID","message":"stale"}`)
			return
		}
		_, _ = io.WriteString(w, `{"accepted":true}`)
	}))
	if _, err := c.CancelTask(t.Context(), "t_1"); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "Bearer before-restart" || seen[1] != "Bearer after-restart" {
		t.Fatalf("requests = %q", seen)
	}
}

func TestOperatorRefusalIsRetriedOnlyOnce(t *testing.T) {
	socket := socketPath(t)
	requests := 0
	c := startSocketAt(t, socket, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"code":"OPERATOR_TOKEN_REQUIRED","message":"missing"}`)
	}))
	_, err := c.CancelTask(t.Context(), "t_1")
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "OPERATOR_TOKEN_REQUIRED" || requests != 2 {
		t.Fatalf("err = %v, requests = %d", err, requests)
	}
}
