package agentmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *mcpRPCError    `json:"error"`
}

// serveLines feeds lines to the agent MCP server and returns its answers.
func serveLines(t *testing.T, ac *Client, lines ...string) []rpcReply {
	t.Helper()
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := ServeMCP(context.Background(), ac, in, &out); err != nil {
		t.Fatal(err)
	}
	var replies []rpcReply
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var r rpcReply
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("bad answer %q: %v", line, err)
		}
		replies = append(replies, r)
	}
	return replies
}

func newTestAgentClient(t *testing.T, routes map[string]reply) (*Client, *agentDaemon) {
	t.Helper()
	d := newAgentDaemon(t, routes)
	ac, err := NewClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ac.Close)
	return ac, d
}

type toolCallResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func decodeToolResult(t *testing.T, r rpcReply) toolCallResult {
	t.Helper()
	if r.Error != nil {
		t.Fatalf("protocol error %+v, want a tool result", r.Error)
	}
	var res toolCallResult
	if err := json.Unmarshal(r.Result, &res); err != nil || len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("bad tool result %s: %v", r.Result, err)
	}
	return res
}

func TestMCPInitialize(t *testing.T) {
	ac, d := newTestAgentClient(t, nil)
	got := serveLines(t, ac, `{"jsonrpc":"2.0","id":"init-1","method":"initialize","params":{}}`)
	if len(got) != 1 || string(got[0].ID) != `"init-1"` || got[0].Error != nil {
		t.Fatalf("answers = %+v", got)
	}
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct{ Name string }
		Capabilities    struct {
			Tools map[string]any `json:"tools"`
		}
	}
	if err := json.Unmarshal(got[0].Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.ProtocolVersion != agentMCPProtocolVersion || res.ServerInfo.Name != "goworker-agent" || res.Capabilities.Tools == nil {
		t.Fatalf("initialize result = %s", got[0].Result)
	}
	if reqs := d.seen(); len(reqs) != 0 {
		t.Fatalf("initialize reached the daemon: %+v", reqs)
	}
}

func TestMCPToolsList(t *testing.T) {
	const inline = `{"type":"object","properties":{"q":{"type":"string"}}}`
	const fetched = `{"type":"object","required":["id"]}`
	tests := []struct {
		name       string
		routes     map[string]reply
		wantSchema map[string]string // tool name to schema JSON
		wantFetch  []string
		wantErr    string
	}{
		{
			name: "schema included",
			routes: map[string]reply{
				"GET /agent/v1/tools": {body: `{"tools":[{"name":"a","description":"does a","input_schema":` + inline + `}]}`},
			},
			wantSchema: map[string]string{"a": inline},
		},
		{
			name: "schema fetched per tool",
			routes: map[string]reply{
				"GET /agent/v1/tools":     {body: `{"tools":[{"name":"b/c"}]}`},
				"GET /agent/v1/tools/b/c": {body: `{"input_schema":` + fetched + `}`},
			},
			wantSchema: map[string]string{"b/c": fetched},
			wantFetch:  []string{"GET /agent/v1/tools/b%2Fc"},
		},
		{
			name: "fetch fails",
			routes: map[string]reply{
				"GET /agent/v1/tools":   {body: `{"tools":[{"name":"d"},{"name":"e","input_schema":` + inline + `}]}`},
				"GET /agent/v1/tools/d": {status: http.StatusInternalServerError, body: `{"code":"boom","message":"down"}`},
			},
			wantSchema: map[string]string{"d": `{"type":"object"}`, "e": inline},
			wantFetch:  []string{"GET /agent/v1/tools/d"},
		},
		{
			name: "fetch returns no schema",
			routes: map[string]reply{
				"GET /agent/v1/tools":   {body: `{"tools":[{"name":"f"}]}`},
				"GET /agent/v1/tools/f": {body: `{}`},
			},
			wantSchema: map[string]string{"f": `{"type":"object"}`},
			wantFetch:  []string{"GET /agent/v1/tools/f"},
		},
		{
			name:       "no tools",
			routes:     map[string]reply{"GET /agent/v1/tools": {body: `{"tools":[]}`}},
			wantSchema: map[string]string{},
		},
		{
			name:    "listing fails",
			routes:  map[string]reply{"GET /agent/v1/tools": {status: http.StatusForbidden, body: `{"code":"denied","message":"no tools for you"}`}},
			wantErr: "denied: no tools for you",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ac, d := newTestAgentClient(t, tt.routes)
			got := serveLines(t, ac, `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)
			if len(got) != 1 || string(got[0].ID) != "7" {
				t.Fatalf("answers = %+v", got)
			}
			if tt.wantErr != "" {
				if got[0].Error == nil || got[0].Error.Code != -32000 || !strings.Contains(got[0].Error.Message, tt.wantErr) {
					t.Fatalf("error = %+v, want -32000 %q", got[0].Error, tt.wantErr)
				}
				return
			}
			if got[0].Error != nil {
				t.Fatalf("error = %+v", got[0].Error)
			}
			var res struct {
				Tools []struct {
					Name        string          `json:"name"`
					Description string          `json:"description"`
					InputSchema json.RawMessage `json:"inputSchema"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(got[0].Result, &res); err != nil {
				t.Fatal(err)
			}
			if len(res.Tools) != len(tt.wantSchema) {
				t.Fatalf("tools = %s", got[0].Result)
			}
			for _, tool := range res.Tools {
				var gotSchema, wantSchema any
				if err := json.Unmarshal(tool.InputSchema, &gotSchema); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal([]byte(tt.wantSchema[tool.Name]), &wantSchema); err != nil {
					t.Fatalf("no expected schema for %q", tool.Name)
				}
				if !reflect.DeepEqual(gotSchema, wantSchema) {
					t.Fatalf("schema of %s = %s, want %s", tool.Name, tool.InputSchema, tt.wantSchema[tool.Name])
				}
			}
			var fetches []string
			for _, r := range d.seen()[1:] {
				fetches = append(fetches, r.Method+" "+r.URI)
			}
			if strings.Join(fetches, ",") != strings.Join(tt.wantFetch, ",") {
				t.Fatalf("fetches = %v, want %v", fetches, tt.wantFetch)
			}
			for _, r := range d.seen() {
				if r.Auth != "Bearer "+fixtureAgentToken {
					t.Fatalf("request without the token: %+v", r)
				}
			}
		})
	}
}

func TestMCPToolsCall(t *testing.T) {
	routes := map[string]reply{
		"POST /agent/v1/tools/echo/call":   {body: `{"output":{"said":"hi"},"truncated":false}`},
		"POST /agent/v1/tools/a b/call":    {body: `{"output":"ok"}`},
		"POST /agent/v1/tools/denied/call": {status: http.StatusForbidden, body: `{"code":"tool_denied","message":"not granted"}`},
		"POST /agent/v1/tools/odd/call":    {status: http.StatusBadGateway, body: "upstream down"},
	}
	tests := []struct {
		name      string
		params    string
		wantError bool
		wantText  string
		wantURI   string // empty when no request is expected
		wantBody  string
	}{
		{"ok", `{"name":"echo","arguments":{"m":"hi"}}`, false, `{"said":"hi"}`, "/agent/v1/tools/echo/call", `{"m":"hi"}`},
		{"missing arguments become an empty object", `{"name":"echo"}`, false, `{"said":"hi"}`, "/agent/v1/tools/echo/call", `{}`},
		{"name is escaped", `{"name":"a b","arguments":{}}`, false, `"ok"`, "/agent/v1/tools/a%20b/call", `{}`},
		{"daemon refusal is a tool error", `{"name":"denied","arguments":{}}`, true, "tool_denied: not granted", "/agent/v1/tools/denied/call", `{}`},
		{"body that is not JSON", `{"name":"odd"}`, true, "upstream down", "/agent/v1/tools/odd/call", `{}`},
		{"unknown tool", `{"name":"ghost"}`, true, "no such route", "/agent/v1/tools/ghost/call", `{}`},
		{"missing name", `{"arguments":{}}`, true, "invalid tools/call parameters", "", ""},
		{"empty name", `{"name":""}`, true, "invalid tools/call parameters", "", ""},
		{"params of the wrong type", `"echo"`, true, "invalid tools/call parameters", "", ""},
		{"name of the wrong type", `{"name":5}`, true, "invalid tools/call parameters", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ac, d := newTestAgentClient(t, routes)
			got := serveLines(t, ac, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+tt.params+`}`)
			if len(got) != 1 {
				t.Fatalf("answers = %+v", got)
			}
			res := decodeToolResult(t, got[0])
			if res.IsError != tt.wantError || !strings.Contains(res.Content[0].Text, tt.wantText) {
				t.Fatalf("result = %+v, want isError %v with %q", res, tt.wantError, tt.wantText)
			}
			if !tt.wantError && res.Content[0].Text != tt.wantText {
				t.Fatalf("text = %q, want %q", res.Content[0].Text, tt.wantText)
			}
			reqs := d.seen()
			if tt.wantURI == "" {
				if len(reqs) != 0 {
					t.Fatalf("bad parameters reached the daemon: %+v", reqs)
				}
				return
			}
			if len(reqs) != 1 || reqs[0].Method != http.MethodPost || reqs[0].URI != tt.wantURI || reqs[0].Body != tt.wantBody || reqs[0].Auth != "Bearer "+fixtureAgentToken {
				t.Fatalf("requests = %+v, want POST %s %s", reqs, tt.wantURI, tt.wantBody)
			}
		})
	}
}

func TestMCPToolsCallWithoutParams(t *testing.T) {
	ac, d := newTestAgentClient(t, nil)
	got := serveLines(t, ac, `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`)
	if len(got) != 1 || !decodeToolResult(t, got[0]).IsError || len(d.seen()) != 0 {
		t.Fatalf("answers = %+v, requests = %+v", got, d.seen())
	}
}

func TestMCPLoop(t *testing.T) {
	routes := map[string]reply{"GET /agent/v1/tools": {body: `{"tools":[]}`}}
	t.Run("unknown method", func(t *testing.T) {
		ac, _ := newTestAgentClient(t, routes)
		got := serveLines(t, ac, `{"jsonrpc":"2.0","id":3,"method":"resources/list"}`)
		if len(got) != 1 || got[0].Error == nil || got[0].Error.Code != -32601 || !strings.Contains(got[0].Error.Message, "resources/list") || string(got[0].ID) != "3" {
			t.Fatalf("answers = %+v", got)
		}
	})
	t.Run("broken line gets a parse error and the loop goes on", func(t *testing.T) {
		ac, _ := newTestAgentClient(t, routes)
		got := serveLines(t, ac, `{"jsonrpc":`, `not json at all`, `{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)
		if len(got) != 3 {
			t.Fatalf("answers = %+v", got)
		}
		for _, r := range got[:2] {
			if r.Error == nil || r.Error.Code != -32700 || string(r.ID) != "null" {
				t.Fatalf("answer = %+v, want -32700 with a null id", r)
			}
		}
		if got[2].Error != nil || string(got[2].ID) != "9" {
			t.Fatalf("answer after the broken lines = %+v", got[2])
		}
	})
	t.Run("notifications get no answer", func(t *testing.T) {
		ac, d := newTestAgentClient(t, routes)
		got := serveLines(t, ac,
			`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
			`{"jsonrpc":"2.0","method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
		if len(got) != 1 || string(got[0].ID) != "1" {
			t.Fatalf("answers = %+v, want only the request with an id", got)
		}
		if len(d.seen()) != 0 {
			t.Fatalf("a notification reached the daemon: %+v", d.seen())
		}
	})
	t.Run("empty lines are ignored", func(t *testing.T) {
		ac, _ := newTestAgentClient(t, routes)
		got := serveLines(t, ac, ``, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, ``, ``)
		if len(got) != 1 {
			t.Fatalf("answers = %+v", got)
		}
	})
	t.Run("end of input ends the loop", func(t *testing.T) {
		ac, _ := newTestAgentClient(t, routes)
		if err := ServeMCP(context.Background(), ac, strings.NewReader(""), &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestServeEndsWhenContextEnds(t *testing.T) {
	// The reader never gets a line or an end: only the context can end the loop.
	in, hold := io.Pipe()
	t.Cleanup(func() { _ = hold.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, in, io.Discard, nil) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve = %v, want nil after a stop", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve kept waiting for input after its context ended")
	}
}
