package agentmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/client"
)

// Usage is the usage line of the agent command.
const Usage = "usage: goworker agent help|tools [query]|describe <tool>|call <tool> --json <json|->|task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT]|task status <id>|note <text|->|mcp|skill|team"

// Client talks to the daemon's agent HTTP endpoints over a Unix socket.
type Client struct {
	http  *http.Client
	token string
}

// AgentHelpPayload is the JSON payload returned by /agent/v1/help.
type AgentHelpPayload struct {
	Member string `json:"member"`
	TaskID string `json:"task_id"`
	Tools  []struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
	} `json:"tools"`
	Commands []string `json:"commands"`
}

// NewClientFromEnv builds an agent Client from GOWORKER_SOCKET and
// GOWORKER_AGENT_TOKEN_FILE.
func NewClientFromEnv() (*Client, error) {
	socket := strings.TrimSpace(os.Getenv("GOWORKER_SOCKET"))
	tokenFile := strings.TrimSpace(os.Getenv("GOWORKER_AGENT_TOKEN_FILE"))
	if socket == "" || tokenFile == "" {
		return nil, usage("set GOWORKER_SOCKET and GOWORKER_AGENT_TOKEN_FILE to run goworker agent")
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, usage("cannot read GOWORKER_AGENT_TOKEN_FILE")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, usage("GOWORKER_AGENT_TOKEN_FILE is empty")
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
	}
	return &Client{
		http:  &http.Client{Transport: transport, Timeout: 5 * time.Minute},
		token: token,
	}, nil
}

// Close releases idle HTTP connections.
func (a *Client) Close() {
	if a.http != nil {
		a.http.CloseIdleConnections()
	}
}

func (a *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://hub"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return &client.TransportError{Err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return &client.TransportError{Err: err}
	}
	if resp.StatusCode >= 400 {
		var problem client.ErrorResponse
		if json.Unmarshal(data, &problem) == nil && problem.Code != "" {
			return &client.APIError{StatusCode: resp.StatusCode, Code: problem.Code, Message: problem.Message}
		}
		return &client.APIError{StatusCode: resp.StatusCode, Code: http.StatusText(resp.StatusCode), Message: strings.TrimSpace(string(data))}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

type exitError struct {
	code    int
	message string
}

func (e exitError) Error() string { return e.message }
func (e exitError) ExitCode() int { return e.code }

func usage(message string) error { return exitError{code: 2, message: message} }

func printJSON(value any) error { return json.NewEncoder(os.Stdout).Encode(value) }

// Run executes the goworker agent subcommand.
func Run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usage(Usage)
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(os.Stdout, Usage)
		return err
	}
	if args[0] == "skill" {
		_, err := fmt.Fprintln(os.Stdout, "not available yet")
		return err
	}
	ac, err := NewClientFromEnv()
	if err != nil {
		return err
	}
	defer ac.Close()

	switch args[0] {
	case "help":
		if len(args) != 1 {
			return usage("usage: goworker agent help")
		}
		var info AgentHelpPayload
		if err := ac.do(ctx, http.MethodGet, "/agent/v1/help", nil, &info); err != nil {
			return err
		}
		_, err := io.WriteString(os.Stdout, FormatAgentHelp(info))
		return err
	case "tools":
		if len(args) > 2 {
			return usage("usage: goworker agent tools [query]")
		}
		path := "/agent/v1/tools"
		if len(args) == 2 && args[1] != "" {
			path += "?query=" + url.QueryEscape(args[1])
		}
		var resp json.RawMessage
		if err := ac.do(ctx, http.MethodGet, path, nil, &resp); err != nil {
			return err
		}
		return printJSON(resp)
	case "describe":
		if len(args) != 2 {
			return usage("usage: goworker agent describe <tool>")
		}
		var resp json.RawMessage
		if err := ac.do(ctx, http.MethodGet, "/agent/v1/tools/"+url.PathEscape(args[1]), nil, &resp); err != nil {
			return err
		}
		return printJSON(resp)
	case "call":
		return agentCallCommand(ctx, ac, args[1:])
	case "task":
		return agentTaskCommand(ctx, ac, args[1:])
	case "note":
		return agentNoteCommand(ctx, ac, args[1:])
	case "team":
		if len(args) != 1 {
			return usage("usage: goworker agent team")
		}
		var resp json.RawMessage
		if err := ac.do(ctx, http.MethodGet, "/agent/v1/team", nil, &resp); err != nil {
			return err
		}
		return printJSON(resp)
	case "mcp":
		if len(args) != 1 {
			return usage("usage: goworker agent mcp")
		}
		return ServeMCP(ctx, ac, os.Stdin, os.Stdout)
	default:
		return usage(Usage)
	}
}

// FormatAgentHelp formats the agent help payload for terminal output.
func FormatAgentHelp(info AgentHelpPayload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "member: %s (task %s)\n", info.Member, info.TaskID)
	b.WriteString("tools:\n")
	if len(info.Tools) == 0 {
		b.WriteString("  (none)\n")
	} else {
		for _, t := range info.Tools {
			if t.Description != "" {
				fmt.Fprintf(&b, "  %s - %s\n", t.Name, t.Description)
			} else {
				fmt.Fprintf(&b, "  %s\n", t.Name)
			}
		}
	}
	b.WriteString("commands:\n")
	for _, c := range info.Commands {
		fmt.Fprintf(&b, "  goworker agent %s\n", c)
	}
	return b.String()
}

func agentCallCommand(ctx context.Context, ac *Client, args []string) error {
	if len(args) < 1 {
		return usage("usage: goworker agent call <tool> --json <json|->")
	}
	toolName := args[0]
	flags := flag.NewFlagSet("agent call", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	rawArg := flags.String("json", "", "JSON input or - for stdin")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return usage("usage: goworker agent call <tool> --json <json|->")
	}
	payload, err := readAgentJSONArg(*rawArg)
	if err != nil {
		return usage(err.Error())
	}
	var resp json.RawMessage
	if err := ac.do(ctx, http.MethodPost, "/agent/v1/tools/"+url.PathEscape(toolName)+"/call", payload, &resp); err != nil {
		return err
	}
	return printJSON(resp)
}

func agentTaskCommand(ctx context.Context, ac *Client, args []string) error {
	if len(args) == 0 {
		return usage("usage: goworker agent task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT] | status <id>")
	}
	switch args[0] {
	case "submit":
		flags := flag.NewFlagSet("agent task submit", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		workflow := flags.String("workflow", "", "workflow ID")
		project := flags.String("project", "", "project ID, if not the one of this task")
		inputsArg := flags.String("inputs", "{}", "JSON inputs or - for stdin")
		base := flags.String("base", "", "task whose work the new one starts from")
		acceptance := flags.String("acceptance", "", "what must be true for the work to be accepted")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || *workflow == "" {
			return usage("usage: goworker agent task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT]")
		}
		inputs, err := readAgentJSONArg(*inputsArg)
		if err != nil {
			return usage(err.Error())
		}
		body, err := json.Marshal(struct {
			Workflow   string          `json:"workflow"`
			Project    string          `json:"project,omitempty"`
			Inputs     json.RawMessage `json:"inputs"`
			BaseTask   string          `json:"base_task,omitempty"`
			Acceptance string          `json:"acceptance,omitempty"`
		}{Workflow: *workflow, Project: *project, Inputs: inputs, BaseTask: *base, Acceptance: *acceptance})
		if err != nil {
			return err
		}
		var resp json.RawMessage
		if err := ac.do(ctx, http.MethodPost, "/agent/v1/tasks", body, &resp); err != nil {
			return err
		}
		return printJSON(resp)
	case "status":
		if len(args) != 2 {
			return usage("usage: goworker agent task status <id>")
		}
		var resp json.RawMessage
		if err := ac.do(ctx, http.MethodGet, "/agent/v1/tasks/"+url.PathEscape(args[1]), nil, &resp); err != nil {
			return err
		}
		return printJSON(resp)
	default:
		return usage("usage: goworker agent task submit --workflow W --inputs <json|-> [--project P] [--base TASK] [--acceptance TEXT] | status <id>")
	}
}

func agentNoteCommand(ctx context.Context, ac *Client, args []string) error {
	if len(args) != 1 {
		return usage("usage: goworker agent note <text|->")
	}
	text := args[0]
	if text == "-" {
		const limit = 4<<10 + 1
		data, err := io.ReadAll(io.LimitReader(os.Stdin, limit))
		if err != nil {
			return err
		}
		text = string(data)
	}
	body, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})
	if err != nil {
		return err
	}
	var resp json.RawMessage
	if err := ac.do(ctx, http.MethodPost, "/agent/v1/notes", body, &resp); err != nil {
		return err
	}
	return printJSON(resp)
}

func readAgentJSONArg(arg string) ([]byte, error) {
	if arg == "" {
		return []byte("{}"), nil
	}
	var data []byte
	if arg == "-" {
		const limit = 64 << 10
		var err error
		data, err = io.ReadAll(io.LimitReader(os.Stdin, limit+1))
		if err != nil {
			return nil, err
		}
		if len(data) > limit {
			return nil, fmt.Errorf("JSON input exceeds %d bytes", limit)
		}
	} else {
		data = []byte(arg)
	}
	if !json.Valid(data) {
		return nil, errors.New("input must be valid JSON")
	}
	return data, nil
}
