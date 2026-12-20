package workflows

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"
)

// Tool describes a tool made available by the operator's catalog.
type Tool struct {
	Name            string            `json:"name"`
	Kind            string            `json:"kind"`
	Argv            []string          `json:"argv,omitempty"`
	InputSchema     map[string]any    `json:"input_schema,omitempty"`
	Timeout         time.Duration     `json:"timeout,omitempty"`
	Effect          bool              `json:"effect"`
	Env             map[string]string `json:"env,omitempty"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	ProtocolVersion string            `json:"protocol_version,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	Expose          []string          `json:"expose,omitempty"`
}

// ToolsDigest hashes the canonical JSON representation of the definitions.
func ToolsDigest(tools []Tool) string {
	if len(tools) == 0 {
		tools = nil
	}
	b, _ := json.Marshal(tools)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
