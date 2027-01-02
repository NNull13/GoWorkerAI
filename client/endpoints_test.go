package client

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type deadlineTransport func(*http.Request) (*http.Response, error)

func (t deadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t(r)
}

func TestEventsUsesRequestSpecificTimeout(t *testing.T) {
	check := func(path, query, response string, timeout time.Duration) deadlineTransport {
		return func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != path || r.URL.RawQuery != query {
				t.Errorf("request = %s, want %s query %q", r.URL.RequestURI(), path, query)
			}
			deadline, ok := r.Context().Deadline()
			if remaining := time.Until(deadline); !ok || remaining > timeout || remaining < timeout-time.Second {
				t.Errorf("request deadline was %s away, want approximately %s", remaining, timeout)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(response))}, nil
		}
	}
	c := &Client{http: &http.Client{Timeout: 12 * time.Second}}
	c.http.Transport = check("/events", "after=8&limit=2&task=a%2Fb&wait=30s", `{"events":[],"next":8}`, 35*time.Second)
	page, err := c.Events(t.Context(), 8, EventsOptions{Wait: 30 * time.Second, Limit: 2, Task: "a/b"})
	if err != nil || page.Next != 8 || page.Events == nil || len(page.Events) != 0 {
		t.Fatalf("events page = %+v, %v", page, err)
	}
	c.http.Transport = check("/hub", "", `{"paused":true,"queued":1,"revision":"rev"}`, 12*time.Second)
	status, err := c.Hub(t.Context())
	if err != nil || !status.Paused || status.Queued != 1 || status.Revision == nil || *status.Revision != "rev" {
		t.Fatalf("hub status = %+v, %v", status, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c.http.Transport = check("/events", "after=8&wait=2m0s", `{"events":[],"next":8}`, 2*time.Second)
	if _, err := c.Events(ctx, 8, EventsOptions{Wait: 2 * time.Minute}); err != nil {
		t.Fatal(err)
	}
}

func TestUsageRequestsAndDecodesUnknownAsNull(t *testing.T) {
	var got string
	c := &Client{http: &http.Client{Timeout: time.Second}}
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		got = r.URL.RequestURI()
		body := `{"days":3,"attempts":[{"task_id":"t_0001","attempt":1,"profile":"p","provider":"fake","started_at":"2026-12-19T12:30:00Z","duration_ms":5,"tokens_in":0,"tokens_out":null,"tokens_cached":null,"tokens_reasoning":null,"cost_micro_usd":null}],"totals":[]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	report, err := c.Usage(t.Context(), 3)
	if err != nil || got != "/usage?days=3" || report.Days != 3 || len(report.Attempts) != 1 {
		t.Fatalf("report = %+v, %v, request %s", report, err, got)
	}
	a := report.Attempts[0]
	if a.TokensIn == nil || *a.TokensIn != 0 || a.TokensOut != nil || a.CostMicroUSD != nil {
		t.Fatalf("unknown and zero not kept apart: %+v", a)
	}
	if _, err := c.Usage(t.Context(), 0); err != nil || got != "/usage" {
		t.Fatalf("default request = %s, %v", got, err)
	}
	if work, err := c.TeamWork(t.Context(), 3); err != nil || got != "/team/work?days=3" || work.Days != 3 {
		t.Fatalf("team work = %+v, %v, request %s", work, err, got)
	}
}

func TestRecoveryRequests(t *testing.T) {
	var request string
	c := &Client{http: &http.Client{Timeout: time.Second}}
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		request = r.Method + " " + r.URL.RequestURI()
		body := `{"accepted":true,"task_id":"t_0002"}`
		if r.Method == http.MethodGet {
			body = `{"process_group":"unknown","has_changes":null,"actions":["discard","keep","retry"],"events":[],"reconciled":false}`
		}
		if r.URL.Path == "/resume" {
			body = `{"resumed":true}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	if _, err := c.Recovery(t.Context(), "t_0001"); err != nil || request != "GET /tasks/t_0001/recovery" {
		t.Fatalf("show: %s, %v", request, err)
	}
	for _, action := range []string{"discard", "keep", "retry"} {
		if _, err := c.Recover(t.Context(), "t_0001", action); err != nil || request != "POST /tasks/t_0001/recovery/"+action {
			t.Fatalf("%s: %s, %v", action, request, err)
		}
	}
	if _, err := c.ResumeForce(t.Context()); err != nil || request != "POST /resume?force=true" {
		t.Fatalf("force: %s, %v", request, err)
	}
	if _, err := c.Recover(t.Context(), "t_0001", "invalid"); err == nil {
		t.Fatal("invalid action accepted")
	}
	if _, err := c.Recovery(t.Context(), ""); err == nil {
		t.Fatal("empty ID accepted")
	}
	if _, err := c.Recover(t.Context(), "", "keep"); err == nil {
		t.Fatal("empty ID accepted")
	}
}

func TestLimitsRequest(t *testing.T) {
	t.Parallel()
	var uri string
	c := &Client{http: &http.Client{Transport: deadlineTransport(func(r *http.Request) (*http.Response, error) {
		uri = r.Method + " " + r.URL.RequestURI()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"providers":[{"id":"codex","state":"ok","windows":[{"group":"","minutes":300,"used_percent":100}]}]}`))}, nil
	})}}
	for _, refresh := range []bool{false, true} {
		report, err := c.Limits(t.Context(), refresh)
		if err != nil || len(report.Providers) != 1 || len(report.Providers[0].Windows) != 1 || report.Providers[0].Windows[0].UsedPercent != 100 {
			t.Fatalf("limits = %+v, %v", report, err)
		}
		want := "GET /limits"
		if refresh {
			want += "?refresh=1"
		}
		if uri != want {
			t.Fatalf("request = %q, want %q", uri, want)
		}
	}
}

func TestProvidersRequest(t *testing.T) {
	var path string
	c := &Client{http: &http.Client{Transport: deadlineTransport(func(r *http.Request) (*http.Response, error) {
		path = r.URL.RequestURI()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"checked_at":"2026-12-20T15:00:00Z","providers":[{"id":"fake","installed":true,"version":"built-in","auth":"signed_in","login_command":null,"quota":{"state":"available"}}]}`))}, nil
	})}}
	for _, v := range []bool{false, true} {
		report, err := c.Providers(t.Context(), v)
		if err != nil || len(report.Providers) != 1 || report.Providers[0].LoginCommand != nil {
			t.Fatalf("%+v %v", report, err)
		}
		want := "/providers"
		if v {
			want += "?refresh=1"
		}
		if path != want {
			t.Fatalf("%s", path)
		}
	}
}

func TestTaskReportRequestsTheReportPath(t *testing.T) {
	var got string
	c := &Client{http: &http.Client{Timeout: time.Second}}
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		got = r.URL.RequestURI()
		body := `{"task":{"id":"t_0001","workflow":"w","status":"succeeded"},"steps":[{"step":0,"step_id":"a","profile":"p","provider":"fake","waited_ms":0,"duration_ms":5,"tokens_in":null,"tokens_cached":3,"tokens_out":0}],"totals":{"tasks":1,"tokens_in":null}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	report, err := c.TaskReport(t.Context(), "t_0001")
	if err != nil || got != "/tasks/t_0001/report" {
		t.Fatalf("request %q, error %v", got, err)
	}
	step := report.Steps[0]
	if step.TokensIn != nil || step.TokensCached == nil || *step.TokensCached != 3 || step.TokensOut == nil || *step.TokensOut != 0 || report.Totals.TokensIn != nil {
		t.Fatalf("report = %+v", report)
	}
}

func TestHandleTaskPostsTheNote(t *testing.T) {
	var method, path, body string
	c := &Client{http: &http.Client{Timeout: time.Second}}
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		method, path = r.Method, r.URL.Path
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"accepted":true}`))}, nil
	})
	got, err := c.HandleTask(t.Context(), "t_0001", "fixed")
	if err != nil || !got.Accepted || method != http.MethodPost || path != "/tasks/t_0001/handle" || strings.TrimSpace(body) != `{"note":"fixed"}` {
		t.Fatalf("handle = %+v, %v; %s %s %q", got, err, method, path, body)
	}
	if _, err := c.HandleTask(t.Context(), "", "x"); err == nil {
		t.Fatal("empty ID accepted")
	}
}

func TestInboxDecodesItemsAndNextActions(t *testing.T) {
	c := &Client{http: &http.Client{Timeout: time.Second}}
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/inbox" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		body := `{"items":[{"kind":"paused","task_id":"t_1","workflow":"w","project":"p","status":"paused","resume_at":"2026-12-22T10:00:00Z","next_actions":["goworker resubmit t_1 --cancel"]}]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	inbox, err := c.Inbox(t.Context())
	if err != nil || len(inbox.Items) != 1 {
		t.Fatalf("inbox = %+v, %v", inbox, err)
	}
	item := inbox.Items[0]
	if item.Kind != InboxPaused || item.ResumeAt == nil || item.ResumeAt.Hour() != 10 || len(item.NextActions) != 1 {
		t.Fatalf("item = %+v", item)
	}
}

func TestDeliverTaskHasNoTimeoutAndSendsTheToken(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{http: &http.Client{Timeout: time.Second}, tokenPath: token}
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		data, err := io.ReadAll(r.Body)
		if _, limited := r.Context().Deadline(); limited || err != nil {
			t.Errorf("request has a deadline, or %v", err)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/tasks/t_0001/deliver" || r.Header.Get("Authorization") != "Bearer secret" ||
			strings.TrimSpace(string(data)) != `{"into":"develop","dry_run":true}` {
			t.Errorf("request = %s %s %v %s", r.Method, r.URL.Path, r.Header, data)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"state":"pending","into":"develop"}`))}, nil
	})
	got, err := c.DeliverTask(t.Context(), "t_0001", DeliverTaskRequest{Into: "develop", DryRun: true})
	if err != nil || got.State != IntegrationPending || got.Into != "develop" {
		t.Fatalf("DeliverTask = %+v, %v", got, err)
	}
	if c.http.Timeout != time.Second {
		t.Errorf("client timeout changed to %s", c.http.Timeout)
	}
}

func TestTaskArtifactRequests(t *testing.T) {
	t.Parallel()
	one := 1
	tests := []struct {
		name    string
		call    func(*Client) (any, error)
		wantURI string
		body    string
	}{
		{"latest diff", func(c *Client) (any, error) { return c.TaskDiff(t.Context(), "t_0001", "") }, "/tasks/t_0001/diff",
			`{"step":"implement","snapshot":"ab","patch":"K3gK"}`},
		{"diff by snapshot", func(c *Client) (any, error) { return c.TaskDiff(t.Context(), "t_0001", "a&b") }, "/tasks/t_0001/diff?snapshot=a%26b",
			`{"step":"implement","snapshot":"a&b","patch":"K3gK"}`},
		{"list", func(c *Client) (any, error) { return c.TaskLogs(t.Context(), "t_0001") }, "/tasks/t_0001/logs",
			`{"logs":[{"step":"implement","round":2,"repair":1,"kind":"check","size":5,"time":"2026-12-19T12:30:00Z"}]}`},
		{"one log", func(c *Client) (any, error) {
			return c.TaskLog(t.Context(), "t_0001", TaskLogOptions{Step: "a b", Round: 2, Repair: &one, Tail: 10})
		}, "/tasks/t_0001/logs?repair=1&round=2&step=a+b&tail=10",
			`{"step":"a b","round":2,"kind":"agent","size":5,"time":"2026-12-19T12:30:00Z","text":"x\n","truncated":true}`},
		{"latest log", func(c *Client) (any, error) {
			return c.TaskLog(t.Context(), "t_0001", TaskLogOptions{Step: "implement"})
		}, "/tasks/t_0001/logs?step=implement", `{"step":"implement","round":1,"kind":"agent","size":0,"time":"2026-12-19T12:30:00Z","text":"","truncated":false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got string
			c := &Client{http: &http.Client{Timeout: time.Second}}
			c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
				got = r.URL.RequestURI()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tt.body))}, nil
			})
			if _, err := tt.call(c); err != nil {
				t.Fatal(err)
			}
			if got != tt.wantURI {
				t.Fatalf("request = %s, want %s", got, tt.wantURI)
			}
		})
	}
	c := &Client{http: &http.Client{Timeout: time.Second}}
	if _, err := c.TaskLogs(t.Context(), "../x"); err == nil {
		t.Fatal("a task ID that is a path was accepted")
	}
}

func TestModelsRequest(t *testing.T) {
	t.Parallel()
	c := New("")
	c.http.Transport = deadlineTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/models/claude?refresh=1" {
			t.Errorf("request = %s %s", r.Method, r.URL.RequestURI())
		}
		body := `{"providers":[{"id":"claude","state":"ok","models":[{"id":"sample","name":"Sample"}]}]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	got, err := c.Models(t.Context(), "claude", true)
	if err != nil || len(got.Providers) != 1 || len(got.Providers[0].Models) != 1 || got.Providers[0].Models[0].ID != "sample" {
		t.Fatalf("models = %+v, %v", got, err)
	}
}
