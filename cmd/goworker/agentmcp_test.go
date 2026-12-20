package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/internal/agentmcp"
)

func TestAgentMCPStdio(t *testing.T) {
	socketPath, tokenFile, _, _, _, stop := startAgentTestDaemon(t)
	defer stop()

	t.Setenv("GOWORKER_SOCKET", socketPath)
	t.Setenv("GOWORKER_AGENT_TOKEN_FILE", tokenFile)

	ac, err := agentmcp.NewClientFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	defer ac.Close()

	requests := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"msg":"ping"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"forbidden","arguments":{}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := agentmcp.ServeMCP(context.Background(), ac, strings.NewReader(requests), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d responses, want 4:\n%s", len(lines), out.String())
	}

	var initResp, listResp, callResp, errResp struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &initResp); err != nil || !strings.Contains(string(initResp.Result), `"protocolVersion"`) {
		t.Fatalf("init = %s, %v", lines[0], err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil || !strings.Contains(string(listResp.Result), `"echo"`) || strings.Contains(string(listResp.Result), "forbidden") {
		t.Fatalf("tools/list = %s, %v", lines[1], err)
	}
	if err := json.Unmarshal([]byte(lines[2]), &callResp); err != nil || !strings.Contains(string(callResp.Result), `"isError":false`) || !strings.Contains(string(callResp.Result), `ping`) {
		t.Fatalf("tools/call ok = %s, %v", lines[2], err)
	}
	if err := json.Unmarshal([]byte(lines[3]), &errResp); err != nil || !strings.Contains(string(errResp.Result), `"isError":true`) {
		t.Fatalf("tools/call err = %s, %v", lines[3], err)
	}
}
