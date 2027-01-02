package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

type recorder struct{ calls []Call }

func (r *recorder) Record(_ context.Context, _ string, c Call) error {
	r.calls = append(r.calls, c)
	return nil
}

type runner struct{}

func (runner) Run(_ context.Context, _ string, _ workflows.Tool, _ string, _ json.RawMessage) ([]byte, bool, error) {
	return []byte("ok"), false, nil
}

func (runner) Close(string) {}
func TestBrokerPolicyAndAudit(t *testing.T) {
	a := &recorder{}
	b := New(workflows.Catalog{Tools: []workflows.Tool{{Name: "read", Kind: "test", InputSchema: map[string]any{"type": "object"}}, {Name: "write", Kind: "test", Effect: true}}}, map[string]Runner{"test": runner{}}, a)
	for _, tt := range []struct {
		name   string
		req    Request
		want   error
		status string
	}{{"grant", Request{Tool: "read", Input: json.RawMessage(`{}`)}, ErrNotGranted, "denied"}, {"effect", Request{Tool: "write", Grants: []string{"write"}, Input: json.RawMessage(`{}`)}, ErrNeedsApproval, "denied"}, {"schema", Request{Tool: "read", Grants: []string{"read"}, Input: json.RawMessage(`[]`)}, ErrInvalidInput, "invalid"}, {"ok", Request{Tool: "read", Grants: []string{"read"}, Input: json.RawMessage(`{}`)}, nil, "ok"}} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := b.Call(context.Background(), tt.req)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error %v", err)
			}
			if a.calls[len(a.calls)-1].Result != tt.status {
				t.Fatal(a.calls)
			}
		})
	}
	if len(a.calls) != 4 {
		t.Fatal(a.calls)
	}
}

type failingRunner struct{}

func (failingRunner) Run(context.Context, string, workflows.Tool, string, json.RawMessage) ([]byte, bool, error) {
	return nil, false, errors.New("sentinel-secret")
}

func (failingRunner) Close(string) {}
func TestAuditAndErrorsExcludeSecrets(t *testing.T) {
	a := &recorder{}
	b := New(workflows.Catalog{Tools: []workflows.Tool{{Name: "read", Kind: "test"}}}, map[string]Runner{"test": failingRunner{}}, a)
	_, err := b.Call(context.Background(), Request{Tool: "read", Grants: []string{"read"}, Input: json.RawMessage(`{"secret":"sentinel-secret"}`)})
	data, _ := json.Marshal(a.calls)
	if err == nil || strings.Contains(err.Error(), "sentinel-secret") || strings.Contains(string(data), "sentinel-secret") {
		t.Fatalf("error %v audit %s", err, data)
	}
}

var errHubLimit = errors.New("child limit reached")

type hubFailingRunner struct{}

func (hubFailingRunner) Run(context.Context, string, workflows.Tool, string, json.RawMessage) ([]byte, bool, error) {
	return nil, false, errHubLimit
}

func (hubFailingRunner) Close(string) {}

func TestHubToolErrorsReachTheAgent(t *testing.T) {
	a := &recorder{}
	b := New(workflows.Catalog{Tools: []workflows.Tool{{Name: "task.submit", Kind: "hub"}}}, map[string]Runner{"hub": hubFailingRunner{}}, a)
	_, err := b.Call(context.Background(), Request{Tool: "task.submit", Grants: []string{"task.submit"}, Input: json.RawMessage(`{}`)})
	if !errors.Is(err, errHubLimit) || len(a.calls) != 1 || a.calls[0].Result != "error" {
		t.Fatalf("error %v audit %+v", err, a.calls)
	}
}

func TestAuditSaysWhenAToolActed(t *testing.T) {
	t.Parallel()
	a := &recorder{}
	schema := map[string]any{"type": "object"}
	b := New(workflows.Catalog{Tools: []workflows.Tool{
		{Name: "look", Kind: "test", InputSchema: schema},
		{Name: "send", Kind: "test", Outside: true, InputSchema: schema},
	}}, map[string]Runner{"test": runner{}}, a)
	for _, tt := range []struct {
		name, tool, input string
		want              bool
	}{
		{"reads", "look", `{}`, false},
		{"sends", "send", `{}`, true},
		{"refused before it ran", "send", `[]`, false},
	} {
		_, _ = b.Call(t.Context(), Request{Tool: tt.tool, Grants: []string{tt.tool}, Input: json.RawMessage(tt.input)})
		if got := a.calls[len(a.calls)-1].Acts; got != tt.want {
			t.Errorf("%s: acts = %t, want %t", tt.name, got, tt.want)
		}
	}
}

type cutRunner struct{}

func (cutRunner) Run(context.Context, string, workflows.Tool, string, json.RawMessage) ([]byte, bool, error) {
	return nil, false, fmt.Errorf("%w: cut by sentinel-secret", ErrUncertain)
}

func (cutRunner) Close(string) {}

func TestBrokerSaysThatAToolMayHaveActed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		kind string
		// tells is true for the tools whose errors name no secrets.
		tells bool
	}{{"webhook", true}, {"mail", true}, {"code", true}, {"mcp", false}} {
		t.Run(tt.kind, func(t *testing.T) {
			t.Parallel()
			b := New(workflows.Catalog{Tools: []workflows.Tool{{Name: "send", Kind: tt.kind}}}, map[string]Runner{tt.kind: cutRunner{}}, &recorder{})
			_, err := b.Call(t.Context(), Request{Tool: "send", Grants: []string{"send"}, Input: json.RawMessage(`{}`)})
			if !errors.Is(err, ErrUncertain) || strings.Contains(err.Error(), "sentinel-secret") != tt.tells {
				t.Errorf("error = %v, want uncertain with its cause %t", err, tt.tells)
			}
		})
	}
}
