package agentmcp

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// runAgent runs the agent command with stdin as standard input and returns
// what it wrote to standard output. It swaps the process streams, so the
// tests that use it are not parallel.
func runAgent(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	inFile := filepath.Join(dir, "in")
	if err := os.WriteFile(inFile, []byte(stdin), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(inFile)
	if err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dir, "out")
	out, err := os.Create(outFile)
	if err != nil {
		t.Fatal(err)
	}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = in, out
	runErr := Run(context.Background(), args)
	os.Stdin, os.Stdout = oldIn, oldOut
	_ = in.Close()
	_ = out.Close()
	data, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(data), runErr
}

func wantExitCode(t *testing.T, err error, code int) {
	t.Helper()
	var exit exitError
	if !errors.As(err, &exit) || exit.ExitCode() != code {
		t.Fatalf("err = %v, want exit code %d", err, code)
	}
}

func TestNewClientFromEnv(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	empty := filepath.Join(dir, "empty")
	blank := filepath.Join(dir, "blank")
	for path, content := range map[string]string{good: "tok\n", empty: "", blank: " \n\t\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name, socket, tokenFile string
		wantErr                 string
	}{
		{"both missing", "", "", "set GOWORKER_SOCKET"},
		{"socket missing", "", good, "set GOWORKER_SOCKET"},
		{"token file variable missing", "/s", "", "set GOWORKER_SOCKET"},
		{"blank variables", "  ", "  ", "set GOWORKER_SOCKET"},
		{"unreadable file", "/s", filepath.Join(dir, "absent"), "cannot read GOWORKER_AGENT_TOKEN_FILE"},
		{"directory instead of file", "/s", dir, "cannot read GOWORKER_AGENT_TOKEN_FILE"},
		{"empty file", "/s", empty, "is empty"},
		{"whitespace only file", "/s", blank, "is empty"},
		{"good file", "/s", good, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GOWORKER_SOCKET", tt.socket)
			t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tt.tokenFile)
			ac, err := NewClientFromEnv()
			if tt.wantErr == "" {
				if err != nil || ac == nil {
					t.Fatalf("got %v, %v", ac, err)
				}
				if ac.token != "tok" {
					t.Fatalf("token = %q, want it trimmed", ac.token)
				}
				ac.Close()
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			wantExitCode(t, err, 2)
		})
	}
}

func TestClientCloseWithoutHTTPClient(_ *testing.T) {
	(&Client{}).Close()
}

func TestAgentCommandsRequests(t *testing.T) {
	const big = 64 << 10
	routes := map[string]reply{
		"GET /agent/v1/help":                 {body: `{"member":"dev","task_id":"t_1","tools":[{"name":"a","description":"does a"},{"name":"b"}],"commands":["help","tools"]}`},
		"GET /agent/v1/tools":                {body: `{"tools":[]}`},
		"GET /agent/v1/tools/x/y z":          {body: `{"name":"x/y z"}`},
		"POST /agent/v1/tools/t/call":        {body: `{"output":1}`},
		"POST /agent/v1/tools/we?ird#n/call": {body: `{"output":2}`},
		"POST /agent/v1/tasks":               {body: `{"id":"t_2"}`},
		"GET /agent/v1/tasks/t 1":            {body: `{"id":"t 1"}`},
		"POST /agent/v1/notes":               {body: `{"ok":true}`},
		"GET /agent/v1/team":                 {body: `{"members":[]}`},
	}
	atLimit := `"` + strings.Repeat("a", big-2) + `"`
	tests := []struct {
		name       string
		args       []string
		stdin      string
		wantMethod string
		wantURI    string
		wantBody   string
		wantOut    string
	}{
		{"help", []string{"help"}, "", "GET", "/agent/v1/help", "",
			"member: dev (task t_1)\ntools:\n  a - does a\n  b\ncommands:\n  goworker agent help\n  goworker agent tools\n"},
		{"tools", []string{"tools"}, "", "GET", "/agent/v1/tools", "", `{"tools":[]}` + "\n"},
		{"tools with empty query", []string{"tools", ""}, "", "GET", "/agent/v1/tools", "", `{"tools":[]}` + "\n"},
		{"tools with query", []string{"tools", "a b&c=d"}, "", "GET", "/agent/v1/tools?query=a+b%26c%3Dd", "", `{"tools":[]}` + "\n"},
		{"describe escapes the name", []string{"describe", "x/y z"}, "", "GET", "/agent/v1/tools/x%2Fy%20z", "", `{"name":"x/y z"}` + "\n"},
		{"call with argument", []string{"call", "t", "--json", `{"a": 1}`}, "", "POST", "/agent/v1/tools/t/call", `{"a": 1}`, `{"output":1}` + "\n"},
		{"call with stdin", []string{"call", "t", "--json", "-"}, `{"s":true}`, "POST", "/agent/v1/tools/t/call", `{"s":true}`, `{"output":1}` + "\n"},
		{"call without json sends an empty object", []string{"call", "t"}, "", "POST", "/agent/v1/tools/t/call", `{}`, `{"output":1}` + "\n"},
		{"call with stdin at the limit", []string{"call", "t", "--json", "-"}, atLimit, "POST", "/agent/v1/tools/t/call", atLimit, `{"output":1}` + "\n"},
		{"call escapes special characters", []string{"call", "we?ird#n", "--json", "{}"}, "", "POST", "/agent/v1/tools/we%3Fird%23n/call", `{}`, `{"output":2}` + "\n"},
		{"submit", []string{"task", "submit", "--workflow", "w", "--inputs", `{"x": 1}`}, "", "POST", "/agent/v1/tasks", `{"workflow":"w","inputs":{"x":1}}`, `{"id":"t_2"}` + "\n"},
		{"submit with acceptance", []string{"task", "submit", "--workflow", "w", "--inputs", `{}`, "--acceptance", "It works"}, "", "POST", "/agent/v1/tasks", `{"workflow":"w","inputs":{},"acceptance":"It works"}`, `{"id":"t_2"}` + "\n"},
		{"submit with base", []string{"task", "submit", "--workflow", "w", "--inputs", `{}`, "--base", "t_1"}, "", "POST", "/agent/v1/tasks", `{"workflow":"w","inputs":{},"base_task":"t_1"}`, `{"id":"t_2"}` + "\n"},
		{"submit defaults inputs", []string{"task", "submit", "--workflow", "w"}, "", "POST", "/agent/v1/tasks", `{"workflow":"w","inputs":{}}`, `{"id":"t_2"}` + "\n"},
		{"submit inputs from stdin", []string{"task", "submit", "--workflow", "w", "--inputs", "-"}, `{"y":2}`, "POST", "/agent/v1/tasks", `{"workflow":"w","inputs":{"y":2}}`, `{"id":"t_2"}` + "\n"},
		{"status escapes the id", []string{"task", "status", "t 1"}, "", "GET", "/agent/v1/tasks/t%201", "", `{"id":"t 1"}` + "\n"},
		{"note", []string{"note", "hello"}, "", "POST", "/agent/v1/notes", `{"text":"hello"}`, `{"ok":true}` + "\n"},
		{"note from stdin", []string{"note", "-"}, "multi\nline", "POST", "/agent/v1/notes", `{"text":"multi\nline"}`, `{"ok":true}` + "\n"},
		{"team", []string{"team"}, "", "GET", "/agent/v1/team", "", `{"members":[]}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newAgentDaemon(t, routes)
			out, err := runAgent(t, tt.stdin, tt.args...)
			if err != nil {
				t.Fatal(err)
			}
			if out != tt.wantOut {
				t.Fatalf("output = %q, want %q", out, tt.wantOut)
			}
			reqs := d.seen()
			if len(reqs) != 1 {
				t.Fatalf("requests = %+v, want one", reqs)
			}
			got := reqs[0]
			if got.Method != tt.wantMethod || got.URI != tt.wantURI || got.Body != tt.wantBody {
				t.Fatalf("request = %+v, want %s %s body %q", got, tt.wantMethod, tt.wantURI, tt.wantBody)
			}
			if got.Auth != "Bearer "+fixtureAgentToken {
				t.Fatalf("Authorization = %q, want the token of the file as Bearer", got.Auth)
			}
		})
	}
}

func TestAgentNoteFromStdinIsBounded(t *testing.T) {
	d := newAgentDaemon(t, map[string]reply{"POST /agent/v1/notes": {body: `{}`}})
	if _, err := runAgent(t, strings.Repeat("n", 10<<10), "note", "-"); err != nil {
		t.Fatal(err)
	}
	reqs := d.seen()
	if len(reqs) != 1 {
		t.Fatalf("requests = %+v", reqs)
	}
	if n := strings.Count(reqs[0].Body, "n"); n != 4<<10+1 {
		t.Fatalf("note carries %d bytes, want the read capped at %d", n, 4<<10+1)
	}
}

func TestAgentUsageErrors(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		stdin string
		want  string
	}{
		{"no arguments", nil, "", "usage: goworker agent"},
		{"unknown command", []string{"frobnicate"}, "", "usage: goworker agent"},
		{"help with arguments", []string{"help", "x"}, "", "usage: goworker agent help"},
		{"tools with two arguments", []string{"tools", "a", "b"}, "", "usage: goworker agent tools"},
		{"describe without tool", []string{"describe"}, "", "usage: goworker agent describe"},
		{"describe with two tools", []string{"describe", "a", "b"}, "", "usage: goworker agent describe"},
		{"call without tool", []string{"call"}, "", "usage: goworker agent call"},
		{"call with unknown flag", []string{"call", "t", "--nope"}, "", "usage: goworker agent call"},
		{"call with positional extra", []string{"call", "t", "--json", "{}", "extra"}, "", "usage: goworker agent call"},
		{"call with invalid JSON", []string{"call", "t", "--json", "{bad"}, "", "input must be valid JSON"},
		{"call with invalid JSON on stdin", []string{"call", "t", "--json", "-"}, "{bad", "input must be valid JSON"},
		{"call with empty stdin", []string{"call", "t", "--json", "-"}, "", "input must be valid JSON"},
		{"call with too large stdin", []string{"call", "t", "--json", "-"}, `"` + strings.Repeat("a", 64<<10) + `"`, "exceeds 65536 bytes"},
		{"task without subcommand", []string{"task"}, "", "usage: goworker agent task submit"},
		{"task unknown subcommand", []string{"task", "cancel", "t_1"}, "", "usage: goworker agent task submit"},
		{"submit without workflow", []string{"task", "submit", "--inputs", "{}"}, "", "usage: goworker agent task submit"},
		{"submit with unknown flag", []string{"task", "submit", "--workflow", "w", "--nope"}, "", "usage: goworker agent task submit"},
		{"submit with invalid inputs", []string{"task", "submit", "--workflow", "w", "--inputs", "[1"}, "", "input must be valid JSON"},
		{"status without id", []string{"task", "status"}, "", "usage: goworker agent task status"},
		{"note without text", []string{"note"}, "", "usage: goworker agent note"},
		{"note with two arguments", []string{"note", "a", "b"}, "", "usage: goworker agent note"},
		{"team with arguments", []string{"team", "x"}, "", "usage: goworker agent team"},
		{"mcp with arguments", []string{"mcp", "x"}, "", "usage: goworker agent mcp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newAgentDaemon(t, nil)
			_, err := runAgent(t, tt.stdin, tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			wantExitCode(t, err, 2)
			if reqs := d.seen(); len(reqs) != 0 {
				t.Fatalf("a usage error reached the daemon: %+v", reqs)
			}
		})
	}
}

func TestAgentWithoutEnvironment(t *testing.T) {
	t.Setenv("GOWORKER_SOCKET", "")
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", "")
	_, err := runAgent(t, "", "tools")
	wantExitCode(t, err, 2)
	// The usage text and the skill stub need no daemon.
	for _, args := range [][]string{{"-h"}, {"--help"}, {"skill"}} {
		out, err := runAgent(t, "", args...)
		if err != nil || out == "" {
			t.Fatalf("%v = %q, %v", args, out, err)
		}
	}
	if out, _ := runAgent(t, "", "-h"); strings.TrimSpace(out) != Usage {
		t.Fatalf("help output = %q", out)
	}
}

func TestAgentDaemonErrors(t *testing.T) {
	routes := map[string]reply{
		"GET /agent/v1/tools":      {http.StatusForbidden, `{"code":"tool_denied","message":"not for you"}`},
		"GET /agent/v1/team":       {http.StatusBadGateway, "bad gateway\n"},
		"GET /agent/v1/help":       {http.StatusInternalServerError, `{"message":"no code"}`},
		"GET /agent/v1/tasks/t_1":  {http.StatusOK, "not json"},
		"POST /agent/v1/notes":     {http.StatusTooManyRequests, `{"code":"rate_limited","message":"slow down"}`},
		"GET /agent/v1/tasks/t_ok": {body: `{}`},
	}
	tests := []struct {
		name        string
		args        []string
		wantStatus  int
		wantCode    string
		wantMessage string
	}{
		{"error response with code", []string{"tools"}, 403, "tool_denied", "not for you"},
		{"body that is not JSON", []string{"team"}, 502, "Bad Gateway", "bad gateway"},
		{"JSON error without code", []string{"help"}, 500, "Internal Server Error", `{"message":"no code"}`},
		{"error from a note", []string{"note", "x"}, 429, "rate_limited", "slow down"},
		{"unknown route", []string{"describe", "ghost"}, 404, "not_found", "no such route"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			newAgentDaemon(t, routes)
			_, err := runAgent(t, "", tt.args...)
			var apiErr *client.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err = %v (%T), want *client.APIError", err, err)
			}
			if apiErr.StatusCode != tt.wantStatus || apiErr.Code != tt.wantCode || apiErr.Message != tt.wantMessage {
				t.Fatalf("APIError = %+v", apiErr)
			}
		})
	}
	t.Run("success body that is not JSON", func(t *testing.T) {
		newAgentDaemon(t, routes)
		out, err := runAgent(t, "", "task", "status", "t_1")
		var apiErr *client.APIError
		if err == nil || errors.As(err, &apiErr) || out != "" {
			t.Fatalf("out = %q, err = %v, want a decode error and no output", out, err)
		}
	})
}

func TestAgentRejectedTokenNeverEchoesIt(t *testing.T) {
	newAgentDaemon(t, nil)
	tokenFile := os.Getenv("GOWORKER_AGENT_TOKEN_FILE")
	if err := os.WriteFile(tokenFile, []byte("not-the-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := runAgent(t, "", "tools")
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want a 401 APIError", err)
	}
	if strings.Contains(err.Error(), "not-the-token") {
		t.Fatalf("error leaks the token: %v", err)
	}
}

func TestAgentMCPServesStandardInput(t *testing.T) {
	newAgentDaemon(t, nil)
	out, err := runAgent(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n", "mcp")
	if err != nil || strings.TrimSpace(out) != `{"jsonrpc":"2.0","id":1,"result":{}}` {
		t.Fatalf("output = %q, %v", out, err)
	}
}

func TestAgentTransportError(t *testing.T) {
	dir, err := os.MkdirTemp("", "gwa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	tokenFile := filepath.Join(dir, "t")
	if err = os.WriteFile(tokenFile, []byte(fixtureAgentToken), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORKER_SOCKET", filepath.Join(dir, "none"))
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tokenFile)
	_, runErr := runAgent(t, "", "tools")
	var transport *client.TransportError
	if !errors.As(runErr, &transport) {
		t.Fatalf("err = %v (%T), want *client.TransportError", runErr, runErr)
	}
	if strings.Contains(runErr.Error(), fixtureAgentToken) {
		t.Fatalf("error leaks the token: %v", runErr)
	}
}
