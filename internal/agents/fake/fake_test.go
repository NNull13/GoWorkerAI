//go:build unix

package fake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/agents"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func collect() (*[]agents.Event, func(agents.Event)) {
	var evs []agents.Event
	return &evs, func(e agents.Event) { evs = append(evs, e) }
}

func TestDeterministic(t *testing.T) {
	step := agents.Step{Prompt: "hello"}
	a, err := New(Config{}).Run(context.Background(), step, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{}).Run(context.Background(), step, nil)
	if err != nil || a != b || a.ExitCode != 0 || !strings.HasPrefix(a.Output, "fake: ok") {
		t.Fatalf("got %+v and %+v, %v", a, b, err)
	}
	if a.Message != "fake: ok (prompt 5 bytes, sha256 2cf24dba5fb0)" || a.Output != a.Message {
		t.Fatalf("unexpected report: %+v", a)
	}
	if !a.Usage.Known || a.Usage.TokensIn != 5 || a.Usage.Cost.Known {
		t.Fatalf("usage %+v", a.Usage)
	}
}

func TestEmitsEveryKind(t *testing.T) {
	evs, sink := collect()
	res, err := New(Config{Events: FullScript(), SessionID: "s1", ExitCode: 2}).Run(context.Background(), agents.Step{Prompt: "p"}, sink)
	if err != nil || res.SessionID != "s1" || res.ExitCode != 2 {
		t.Fatalf("%+v, %v", res, err)
	}
	seen := map[agents.EventKind]bool{}
	for _, e := range *evs {
		seen[e.Kind] = true
	}
	for _, k := range []agents.EventKind{
		agents.EventMessage, agents.EventToolCall, agents.EventToolResult, agents.EventFileChange,
		agents.EventUsage, agents.EventError, agents.EventSession,
	} {
		if !seen[k] {
			t.Errorf("kind %q not emitted", k)
		}
	}
}

func TestConfiguredUsageAndMessage(t *testing.T) {
	u := agents.Usage{}
	res, err := New(Config{Message: "m", Usage: &u}).Run(context.Background(), agents.Step{}, nil)
	if err != nil || res.Message != "m" || res.Output != "m" || res.Usage.Known {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestCancelTimeoutAndValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res, err := New(Config{}).Run(ctx, agents.Step{}, nil); !errors.Is(err, context.Canceled) || res.ExitCode != -1 {
		t.Fatalf("canceled: %+v, %v", res, err)
	}
	_, err := New(Config{Hang: true}).Run(context.Background(), agents.Step{Timeout: 50 * time.Millisecond}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hang: %v", err)
	}
	if _, err := New(Config{}).Run(context.Background(), agents.Step{Timeout: -1}, nil); err == nil {
		t.Fatal("negative timeout accepted")
	}
}

func TestLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	step := agents.Step{LogPath: path}
	if _, err := New(Config{}).Run(context.Background(), step, nil); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "adapter: fake") || !strings.Contains(string(data), "status: exit status 0") {
		t.Fatalf("log: %q", data)
	}
	if _, err := New(Config{}).Run(context.Background(), step, nil); err == nil {
		t.Fatal("existing log path was reused")
	}
	hung := filepath.Join(t.TempDir(), "hang.log")
	_, _ = New(Config{Hang: true}).Run(context.Background(), agents.Step{LogPath: hung, Timeout: 20 * time.Millisecond}, nil)
	if data, _ := os.ReadFile(hung); !strings.Contains(string(data), "status: stopped") {
		t.Fatalf("hang log: %q", data)
	}
}

func TestQuotaEndsStepWithResult(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	res, err := New(Config{SessionID: "s-1", Quota: &agents.QuotaError{ResumeAt: at}}).Run(context.Background(), agents.Step{}, nil)
	var quota *agents.QuotaError
	if !errors.Is(err, agents.ErrQuota) || !errors.As(err, &quota) || !quota.ResumeAt.Equal(at) {
		t.Fatalf("err = %v", err)
	}
	if res.SessionID != "s-1" || !res.Usage.Known {
		t.Fatalf("result = %+v", res)
	}
}

func TestScriptedInvocations(t *testing.T) {
	var captured []agents.Step
	var events []agents.Event
	sink := func(e agents.Event) { events = append(events, e) }
	firstUsage := agents.Usage{Known: true, TokensIn: 10}
	secondUsage := agents.Usage{Known: true, TokensIn: 2}
	a := New(Config{
		Replies: []agents.Result{
			{Message: "first", SessionID: "s", Usage: firstUsage},
			{Message: "second", Usage: secondUsage},
		},
		Capture: func(s agents.Step) { captured = append(captured, s) },
	})
	ws := t.TempDir()
	first, err := a.Run(t.Context(), agents.Step{Workspace: ws, Prompt: "one", PersistSession: true, Output: &workflows.Output{Fields: []workflows.Input{{Name: "status", Type: workflows.InputString}}}}, sink)
	if err != nil || first.Message != "first" || first.SessionID != "s" || first.Usage != firstUsage ||
		len(events) != 3 || events[0].SessionID != "s" || events[2].Usage != firstUsage {
		t.Fatalf("first = %+v, events = %+v, err = %v", first, events, err)
	}
	events = nil
	second, err := a.Run(t.Context(), agents.Step{Workspace: ws, Prompt: "two", PersistSession: true, Session: "s"}, sink)
	if err != nil || second.Message != "second" || second.Usage != secondUsage ||
		len(events) != 2 || events[0].Text != "second" || events[1].Usage != secondUsage {
		t.Fatalf("second = %+v, events = %+v, err = %v", second, events, err)
	}
	if len(captured) != 2 || !captured[0].PersistSession || !captured[1].PersistSession ||
		captured[0].Session != "" || captured[1].Session != "s" ||
		captured[0].Prompt != "one" || captured[1].Prompt != "two" ||
		captured[0].Workspace != ws || captured[1].Workspace != ws {
		t.Fatalf("captured = %+v", captured)
	}
}

func TestFakeProducesListHandoffs(t *testing.T) {
	t.Parallel()
	output := &workflows.Output{Fields: []workflows.Input{{Name: "tasks", Type: workflows.InputList, MaxItems: 3, Fields: []workflows.Input{
		{Name: "title", Type: workflows.InputString, MaxBytes: 8}, {Name: "weight", Type: workflows.InputInteger},
	}}}}
	got, err := New(Config{}).Run(t.Context(), agents.Step{Output: output}, nil)
	if err != nil || !strings.Contains(got.Output, `{"tasks":[{"title":"fake","weight":0}]}`) {
		t.Fatalf("fake output = %q, %v", got.Output, err)
	}
}
