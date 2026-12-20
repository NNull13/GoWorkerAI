package script

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/NNull13/GoWorkerAI/internal/tools"
	"github.com/NNull13/GoWorkerAI/internal/workflows"
	"strings"
	"testing"
	"time"
)

func TestScriptTimeoutAndTruncation(t *testing.T) {
	r := Runner{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, _, err := r.Run(ctx, "", workflows.Tool{Argv: []string{"/bin/sleep", "2"}}, "", json.RawMessage(`{}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	out, truncated, err := r.Run(context.Background(), "", workflows.Tool{Argv: []string{"/bin/sh", "-c", "head -c 70000 /dev/zero"}}, "", json.RawMessage(`{}`))
	if err != nil || !truncated || len(out) != tools.MaxOutput {
		t.Fatalf("output %d truncated %v error %v", len(out), truncated, err)
	}
}
func TestSecretNotInError(t *testing.T) {
	t.Setenv("SCRIPT_SECRET_TEST", "sentinel-value")
	_, _, err := (Runner{}).Run(context.Background(), "", workflows.Tool{Argv: []string{"/bin/false"}, Env: map[string]string{"TOKEN": "env:SCRIPT_SECRET_TEST"}}, "", json.RawMessage(`{}`))
	if err == nil || strings.Contains(err.Error(), "sentinel-value") {
		t.Fatal(err)
	}
}

func TestBrokerScriptTimeoutAndTruncation(t *testing.T) {
	catalog := workflows.Catalog{Tools: []workflows.Tool{{Name: "slow", Kind: "script", Argv: []string{"/bin/sleep", "2"}, Timeout: 30 * time.Millisecond}, {Name: "large", Kind: "script", Argv: []string{"/bin/sh", "-c", "head -c 70000 /dev/zero"}}}}
	broker := tools.New(catalog, map[string]tools.Runner{"script": Runner{}}, nil)
	_, err := broker.Call(context.Background(), tools.Request{Tool: "slow", Grants: []string{"slow"}, Input: json.RawMessage(`{}`)})
	if !errors.Is(err, tools.ErrTimeout) {
		t.Fatal(err)
	}
	result, err := broker.Call(context.Background(), tools.Request{Tool: "large", Grants: []string{"large"}, Input: json.RawMessage(`{}`)})
	if err != nil || !result.Truncated || len(result.Output) != tools.MaxOutput {
		t.Fatalf("result %d %v error %v", len(result.Output), result.Truncated, err)
	}
}
