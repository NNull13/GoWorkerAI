package script

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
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

// TestScriptWithholdsStateDir runs a stored legacy definition that still names
// GOWORKER_STATE_DIR: the script runs without it.
func TestScriptWithholdsStateDir(t *testing.T) {
	t.Setenv("GOWORKER_STATE_DIR", "/private/state-dir-sentinel")
	t.Setenv("SCRIPT_KEEP_TEST", "kept")
	def := workflows.Tool{Name: "env", Argv: []string{"/usr/bin/env"}, Env: map[string]string{
		"GOWORKER_STATE_DIR": "env:SCRIPT_KEEP_TEST", "COPY": "env:GOWORKER_STATE_DIR", "KEEP": "env:SCRIPT_KEEP_TEST",
	}}
	out, _, err := (Runner{}).Run(context.Background(), "", def, "", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out); !strings.Contains(got, "KEEP=kept") || strings.Contains(got, "GOWORKER_STATE_DIR") || strings.Contains(got, "state-dir-sentinel") || strings.Contains(got, "COPY=") {
		t.Fatalf("child environment:\n%s", got)
	}
}

func TestScriptOddBehavior(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.sh")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	longInput := json.RawMessage(`{"text":"` + strings.Repeat("x", 1<<20) + `"}`)
	tests := []struct {
		name    string
		argv    []string
		input   json.RawMessage
		want    string
		wantErr string
	}{
		{"prints nothing", []string{"/bin/sh", "-c", ":"}, nil, "", ""},
		{"invalid UTF-8", []string{"/bin/sh", "-c", `printf '\377\376ok'`}, nil, "\xff\xfeok", ""},
		{"child keeps the output open", []string{"/bin/sh", "-c", "echo done; sleep 30 &"}, nil, "done\n", ""},
		{"ignores a long input", []string{"/bin/sh", "-c", ":"}, longInput, "", ""},
		{"quotes, newline and leading dash reach the script as one argument", []string{"/bin/sh", "-c", `printf '%s' "$1"`, "sh", "-x \" \n 'q' $HOME"}, nil, "-x \" \n 'q' $HOME", ""},
		{"quotes and newlines reach stdin", []string{"/bin/sh", "-c", "cat"}, json.RawMessage("{\"a\":\"-x \\\" \\n 'q'\"}"), "{\"a\":\"-x \\\" \\n 'q'\"}", ""},
		{"missing file", []string{filepath.Join(dir, "absent")}, nil, "", "script failed to start"},
		{"no execute bit", []string{plain}, nil, "", "script failed to start"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			out, truncated, err := (Runner{}).Run(ctx, "", workflows.Tool{Argv: tt.argv}, "", tt.input)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || truncated || string(out) != tt.want {
				t.Fatalf("output %q truncated %v error %v, want %q", out, truncated, err, tt.want)
			}
		})
	}
}
