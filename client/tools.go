package client

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// tryToolTimeout is longer than what the daemon waits for a tool, which can
// download its program the first time.
const tryToolTimeout = 100 * time.Second

// TryToolRequest asks what an MCP server offers, or whether a mail tool can sign in.
type TryToolRequest struct {
	// Tool is a definition that need not be published, as the configuration
	// writes it. The command of a server may be a name on the daemon's PATH.
	Tool json.RawMessage `json:"tool"`
	// Secrets go before the ones that the daemon keeps. They are not kept.
	Secrets map[string]string `json:"secrets,omitempty"`
}

// ToolTrial is what a tool offers. A mail tool that signed in offers no list.
type ToolTrial struct {
	// Command is the path of the program of a server, which a definition needs.
	Command string     `json:"command,omitempty"`
	Tools   []ToolInfo `json:"tools"`
}

// ToolInfo is a tool of an MCP server.
type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// ReadOnly is what the server says: that the tool changes nothing.
	ReadOnly bool `json:"read_only,omitempty"`
}

// TryTool connects a tool and publishes nothing.
func (c *Client) TryTool(ctx context.Context, req TryToolRequest) (ToolTrial, error) {
	patient, slow := *c, *c.http
	slow.Timeout = tryToolTimeout
	patient.http = &slow
	return call[ToolTrial](ctx, &patient, http.MethodPost, "/tools/try", req, MaxTryToolBytes)
}

// SecretList names the secrets that have a value.
type SecretList struct {
	Names []string `json:"names"`
}

// Secrets lists the names of the secrets that the daemon keeps for the tools.
func (c *Client) Secrets(ctx context.Context) (SecretList, error) {
	return call[SecretList](ctx, c, http.MethodGet, "/secrets", nil, 0)
}

// SecretRequest carries the value of a secret.
type SecretRequest struct {
	Value string `json:"value"`
}

// SetSecret keeps a secret that a tool names as secret:NAME. No call returns it,
// and it goes away with the last tool of the configuration that names it.
func (c *Client) SetSecret(ctx context.Context, name, value string) (Acceptance, error) {
	path, err := resourcePath("secrets", name)
	if err != nil {
		return Acceptance{}, err
	}
	return call[Acceptance](ctx, c, http.MethodPost, path, SecretRequest{Value: value}, MaxSecretBytes)
}
