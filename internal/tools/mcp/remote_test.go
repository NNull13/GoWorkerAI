package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/tools"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// remoteServer answers as a streamable HTTP server that wants the credential
// and, after the first message, its session.
func remoteServer(t *testing.T, events bool) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			return
		}
		var req struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Method != "initialize" && (r.Header.Get("Mcp-Session-Id") != "s1" || r.Header.Get("MCP-Protocol-Version") != "2025-06-18") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		result := `{}`
		switch {
		case req.Method == "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			result = `{"protocolVersion":"2025-06-18"}`
		case req.ID == 0:
			w.WriteHeader(http.StatusAccepted)
			return
		case req.Method == "tools/list" && !strings.Contains(string(req.Params), "more"):
			result = `{"tools":[{"name":"search","description":"Finds","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}],"nextCursor":"more"}`
		case req.Method == "tools/list":
			result = `{"tools":[{"name":"write"}]}`
		case req.Method == "tools/call":
			result = `{"content":[{"type":"text","text":"found"}]}`
		}
		answer := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, req.ID, result)
		if events {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, ": hello\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: %s\n\n", answer)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(server.Close)
	return server
}

func secrets(name string) (string, error) {
	if name == "good" {
		return "key", nil
	}
	return "wrong", nil
}

func TestRemoteServer(t *testing.T) {
	for _, events := range []bool{false, true} {
		t.Run(fmt.Sprintf("events %v", events), func(t *testing.T) {
			def := workflows.Tool{Name: "docs", Kind: "mcp", Mode: "brokered", URL: remoteServer(t, events).URL, Credential: "secret:good", ProtocolVersion: "2025-03-26"}
			infos, err := Probe(t.Context(), def, secrets)
			if err != nil || len(infos) != 2 || !infos[0].ReadOnly || infos[0].Description != "Finds" || infos[1].Name != "write" || infos[1].ReadOnly {
				t.Fatalf("probe = %+v, %v", infos, err)
			}
			def.Expose = []string{"search"}
			r := &Runner{Secrets: secrets}
			defer r.Close("t_1")
			out, _, err := r.Run(t.Context(), "t_1", def, "search", json.RawMessage(`{}`))
			if err != nil || !strings.Contains(string(out), "found") {
				t.Fatalf("run = %s, %v", out, err)
			}
			if _, _, err := r.Run(t.Context(), "t_1", def, "write", json.RawMessage(`{}`)); err == nil {
				t.Error("a tool that nobody exposed ran")
			}
			if infos, err := r.Describe(t.Context(), "t_1", def); err != nil || len(infos) != 1 || infos[0].InputSchema["type"] != "object" {
				t.Errorf("describe = %+v, %v", infos, err)
			}
		})
	}
}

func TestRemoteServerRefusals(t *testing.T) {
	def := workflows.Tool{Name: "docs", Kind: "mcp", URL: remoteServer(t, false).URL, Credential: "secret:bad"}
	if _, err := Probe(t.Context(), def, secrets); !errors.Is(err, ErrSignIn) {
		t.Errorf("wrong credential: %v", err)
	}
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	redirect := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()
	def.URL = redirect.URL
	if _, err := Probe(t.Context(), def, secrets); err == nil || reached {
		t.Errorf("redirect: %v, reached = %v", err, reached)
	}
}

func TestProbeListsALocalServer(t *testing.T) {
	infos, err := Probe(t.Context(), workflows.Tool{Name: "local", Kind: "mcp", Command: buildFixture(t)}, nil)
	if err != nil || len(infos) != 1 || infos[0].Name != "echo" {
		t.Fatalf("probe = %+v, %v", infos, err)
	}
}

// A call whose answer is lost may have done its work. One that the server
// refuses, or that never reached it, did not.
func TestRemoteCallInDoubt(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, method, answer string
		want                 bool
	}{
		{"cut before the answer", "tools/call", "", true},
		{"cut inside the answer", "tools/call", "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 90\r\n\r\n{\"jsonrpc\"", true},
		{"cut inside the events", "tools/call", "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n: hello\n\n", true},
		{"refused", "tools/call", "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n", false},
		{"cut inside the reason of a gateway", "tools/call", "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 900\r\n\r\n" + strings.Repeat("x", 300), true},
		{"cut past what is read of a gateway", "tools/call", "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 131072\r\n\r\n" + strings.Repeat("x", 80<<10), true},
		{"cut inside a refusal", "tools/call", "HTTP/1.1 400 Bad Request\r\nContent-Length: 90\r\n\r\nno", true},
		{"answer to another request", "tools/call", "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 49\r\n\r\n{\"jsonrpc\":\"2.0\",\"id\":99,\"result\":{\"content\":[]}}", true},
		{"cut before the call", "initialize", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			inner := remoteServer(t, false).Config.Handler
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				if !strings.Contains(string(body), tt.method+`"`) {
					r.Body = io.NopCloser(bytes.NewReader(body))
					inner.ServeHTTP(w, r)
					return
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.WriteString(conn, tt.answer)
				_ = conn.Close()
			}))
			t.Cleanup(server.Close)
			def := workflows.Tool{Name: "docs", Kind: "mcp", Mode: "brokered", URL: server.URL, Credential: "secret:good", ProtocolVersion: "2025-03-26", Expose: []string{"search"}}
			runner := &Runner{Secrets: secrets}
			defer runner.Close("t_1")
			_, _, err := runner.Run(t.Context(), "t_1", def, "search", json.RawMessage(`{}`))
			if err == nil || errors.Is(err, tools.ErrUncertain) != tt.want {
				t.Errorf("error = %v, want uncertain %t", err, tt.want)
			}
		})
	}
}
