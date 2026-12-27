package agentmcp

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
)

const agentMCPProtocolVersion = "2024-11-05"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ServeMCP serves the JSON-RPC MCP stdio protocol backed by ac.
func ServeMCP(ctx context.Context, ac *Client, in io.Reader, out io.Writer) error {
	return serve(ctx, in, out, func(ctx context.Context, req mcpRequest) mcpResponse {
		return handleAgentMCP(ctx, ac, req)
	})
}

// serve runs the newline-delimited JSON-RPC loop shared by the agent and
// operator MCP servers. Notifications carry no id and get no response. It
// returns nil when ctx ends, even while it waits for the next request.
func serve(ctx context.Context, in io.Reader, out io.Writer, handle func(context.Context, mcpRequest) mcpResponse) error {
	// The reader goroutine owns the scanner. Cancelling ctx cannot stop its
	// read, so it ends with the input or the process.
	lines := make(chan []byte)
	var scanErr error
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for scanner.Scan() {
			select {
			case lines <- bytes.Clone(scanner.Bytes()):
			case <-ctx.Done():
				return
			}
		}
		scanErr = scanner.Err()
	}()
	enc := json.NewEncoder(out)
	for {
		var line []byte
		select {
		case <-ctx.Done():
			return nil
		case l, open := <-lines:
			if !open {
				if scanErr != nil && !errors.Is(scanErr, io.EOF) {
					return scanErr
				}
				return nil
			}
			line = l
		}
		if len(line) == 0 {
			continue
		}
		var req mcpRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(mcpResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &mcpRPCError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		if len(req.ID) == 0 {
			continue
		}
		if err := enc.Encode(handle(ctx, req)); err != nil {
			return err
		}
	}
}

func handleAgentMCP(ctx context.Context, ac *Client, req mcpRequest) mcpResponse {
	resp := mcpResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": agentMCPProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]string{"name": "goworker-agent", "version": "1"},
		}
	case "ping":
		resp.Result = struct{}{}
	case "tools/list":
		var list struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description,omitempty"`
				InputSchema map[string]any `json:"input_schema,omitempty"`
			} `json:"tools"`
		}
		if err := ac.do(ctx, http.MethodGet, "/agent/v1/tools", nil, &list); err != nil {
			resp.Error = &mcpRPCError{Code: -32000, Message: err.Error()}
			return resp
		}
		tools := make([]mcpToolDef, 0, len(list.Tools))
		for _, item := range list.Tools {
			schema := item.InputSchema
			if schema == nil {
				var desc struct {
					Description string         `json:"description,omitempty"`
					InputSchema map[string]any `json:"input_schema,omitempty"`
				}
				if err := ac.do(ctx, http.MethodGet, "/agent/v1/tools/"+url.PathEscape(item.Name), nil, &desc); err == nil {
					schema, item.Description = desc.InputSchema, cmp.Or(item.Description, desc.Description)
				}
			}
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			tools = append(tools, mcpToolDef{
				Name:        item.Name,
				Description: item.Description,
				InputSchema: schema,
			})
		}
		resp.Result = map[string]any{"tools": tools}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			resp.Result = mcpToolError("invalid tools/call parameters")
			return resp
		}
		args := params.Arguments
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		var out struct {
			Output    json.RawMessage `json:"output"`
			Truncated bool            `json:"truncated"`
		}
		if err := ac.do(ctx, http.MethodPost, "/agent/v1/tools/"+url.PathEscape(params.Name)+"/call", args, &out); err != nil {
			resp.Result = mcpToolError(err.Error())
			return resp
		}
		resp.Result = map[string]any{
			"content": []map[string]string{{"type": "text", "text": string(out.Output)}},
			"isError": false,
		}
	default:
		resp.Error = &mcpRPCError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func mcpToolError(message string) map[string]any {
	return map[string]any{
		"content": []map[string]string{{"type": "text", "text": message}},
		"isError": true,
	}
}
