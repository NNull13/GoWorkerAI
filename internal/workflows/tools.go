package workflows

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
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
	// URL is the address of a remote MCP server, instead of Command.
	URL string `json:"url,omitempty"`
	// Credential references what signs in, or the address of a webhook:
	// "secret:NAME" or "env:VAR".
	Credential string `json:"credential,omitempty"`
	// Address sends the mails of a mail tool through Server, only to Recipients:
	// addresses, or "@domain" for all of one.
	Address    string   `json:"address,omitempty"`
	Server     string   `json:"server,omitempty"`
	Recipients []string `json:"recipients,omitempty"`
	// Workflows lists the workflows the task.submit hub tool may launch.
	// Without it task.submit is refused.
	Workflows []string `json:"workflows,omitempty"`
	// Projects lists the projects that task.submit may launch into, besides the
	// one of the task that launches.
	Projects []string `json:"projects,omitempty"`
	// MaxChildren limits the tasks one parent may launch with task.submit.
	// Zero means DefaultMaxChildren.
	MaxChildren int `json:"max_children,omitempty"`
	// Language, Source and Examples are the function of a tool made of code, and
	// Description is what it is for, which a webhook also says.
	Language    string              `json:"language,omitempty"`
	Source      string              `json:"source,omitempty"`
	Description string              `json:"-"`
	Examples    []functions.Example `json:"-"`
	// Inputs and Outputs are the fields that it takes and returns.
	Inputs  []functions.Field `json:"-"`
	Outputs []functions.Field `json:"-"`
	// Outside says that it sends, publishes, pays or deletes something.
	Outside bool `json:"outside,omitempty"`
}

// Acts reports whether the tool can send, publish, pay or delete something.
func (t Tool) Acts() bool { return t.Effect || t.Outside || t.Kind == "mail" || t.Kind == "webhook" }

// TaskSubmitTool names the hub tool that lets a granted agent queue tasks.
const TaskSubmitTool = "task.submit"

// DefaultMaxChildren is the number of tasks one parent may launch when the
// task.submit definition does not set max_children.
const DefaultMaxChildren = 3

// ChildLimit returns the number of tasks one parent may launch through t.
func (t Tool) ChildLimit() int {
	if t.MaxChildren > 0 {
		return t.MaxChildren
	}
	return DefaultMaxChildren
}

// Reaches reports whether a task of project own may launch one in project.
func (t Tool) Reaches(own, project string) bool {
	return project == own || slices.Contains(t.Projects, project)
}

// SubmitGrant returns the task.submit definition when profile holds the grant
// and the definition lists workflows it may launch.
func (c Catalog) SubmitGrant(profile string) (Tool, bool) {
	p, ok := c.Profiles[profile]
	if !ok || !slices.Contains(p.Tools, TaskSubmitTool) {
		return Tool{}, false
	}
	for _, t := range c.Tools {
		if t.Kind == "hub" && t.Name == TaskSubmitTool && len(t.Workflows) > 0 {
			return t, true
		}
	}
	return Tool{}, false
}

// ToolsDigest hashes the canonical JSON representation of the definitions.
func ToolsDigest(tools []Tool) string {
	var canonical []Tool
	for _, t := range tools {
		if t.Kind == "hub" && t.Name == TaskSubmitTool {
			// These fields of the built-in schema grant nothing. Without them in the
			// digest, approvals from before they existed stay valid.
			if properties, ok := t.InputSchema["properties"].(map[string]any); ok {
				properties = maps.Clone(properties)
				delete(properties, "base_task")
				delete(properties, "acceptance")
				t.InputSchema = maps.Clone(t.InputSchema)
				t.InputSchema["properties"] = properties
			}
		}
		canonical = append(canonical, t)
	}
	b, _ := json.Marshal(canonical)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// StepProfiles lists the profiles that may run an agent step: its own, or those
// of the members of its role.
func (c Catalog) StepProfiles(step Step) []string {
	if step.Role == "" {
		return []string{step.Profile}
	}
	var profiles []string
	for _, member := range c.Team {
		if member.Role == step.Role {
			profiles = append(profiles, member.Profile)
		}
	}
	return profiles
}

// GrantsServer reports whether the tool grants of a profile include an MCP
// server: all of it, or one of the tools that it exposes.
func GrantsServer(grants []string, server string, expose []string) bool {
	return slices.ContainsFunc(grants, func(grant string) bool {
		tool, ok := strings.CutPrefix(grant, server+".")
		return grant == server || (ok && (tool == "*" || slices.Contains(expose, tool)))
	})
}

// TeamMember describes one named member of the operator's team roster.
// Membership never grants permissions or tools.
type TeamMember struct {
	Name        string
	Profile     string
	Role        string
	Description string
	MaxParallel int
}
