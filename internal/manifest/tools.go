package manifest

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Tool is a manifest tool definition.
type Tool struct {
	Name            string            `json:"name"`
	Kind            string            `json:"kind"`
	Argv            []string          `json:"argv,omitempty"`
	InputSchema     map[string]any    `json:"input_schema,omitempty"`
	Timeout         string            `json:"timeout,omitempty"`
	Effect          *bool             `json:"effect,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	ProtocolVersion string            `json:"protocol_version,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	Expose          []string          `json:"expose,omitempty"`
	// URL is the address of a remote MCP server, instead of Command.
	URL string `json:"url,omitempty"`
	// Credential signs in to URL or to Server: "secret:NAME" or "env:VAR".
	Credential string `json:"credential,omitempty"`
	// Address, Server and Recipients belong to a mail tool.
	Address    string   `json:"address,omitempty"`
	Server     string   `json:"server,omitempty"`
	Recipients []string `json:"recipients,omitempty"`
	// Workflows lists the workflows a granted agent may launch with the
	// task.submit hub tool. Each must end with an approval step.
	Workflows []string `json:"workflows,omitempty"`
	// Projects lists the projects a granted agent may launch tasks into with
	// task.submit, besides the one of its own task.
	Projects []string `json:"projects,omitempty"`
	// MaxChildren limits the tasks one parent may launch with task.submit.
	// It defaults to 3.
	MaxChildren *int `json:"max_children,omitempty"`
}

// Bounds for the task.submit hub tool.
const (
	MaxSubmitWorkflows = 16
	MaxChildrenLimit   = 20
)

// submitSchema is the input schema of a task.submit definition with workflows.
func submitSchema(ids, projects []string) map[string]any {
	enum := func(names []string) []any {
		values := make([]any, len(names))
		for i, name := range names {
			values[i] = name
		}
		return values
	}
	properties := map[string]any{
		"workflow": map[string]any{"type": "string", "enum": enum(ids)},
		"inputs":   map[string]any{"type": "object"},
		// The task whose delivered commit the new one starts from.
		"base_task": map[string]any{"type": "string"},
		// What must be true for the work of the new task to be accepted.
		"acceptance": map[string]any{"type": "string"},
	}
	if len(projects) > 0 {
		// Without it the new task runs in the project of the one that launches it.
		properties["project"] = map[string]any{"type": "string"}
	}
	return map[string]any{
		"type":                 "object",
		"properties":           properties,
		"required":             []any{"workflow"},
		"additionalProperties": false,
	}
}

func (t Tool) domain() (workflows.Tool, error) {
	d := workflows.Tool{Name: t.Name, Kind: t.Kind, Argv: slices.Clone(t.Argv), InputSchema: maps.Clone(t.InputSchema), Env: maps.Clone(t.Env), Command: t.Command, Args: slices.Clone(t.Args), ProtocolVersion: t.ProtocolVersion, Mode: t.Mode, Expose: slices.Clone(t.Expose),
		URL: t.URL, Credential: t.Credential, Address: t.Address, Server: t.Server, Recipients: slices.Clone(t.Recipients)}
	if t.Kind == "mail" {
		d.InputSchema = mailSchema()
		d.Timeout = 30 * time.Second
	}
	if t.Effect != nil {
		d.Effect = *t.Effect
	}
	if t.Kind == "hub" && t.Name == workflows.TaskSubmitTool {
		// Without a list of workflows task.submit is refused by the broker.
		d.Effect = true
		if len(t.Workflows) > 0 {
			d.Effect = false
			d.Workflows = slices.Clone(t.Workflows)
			d.Projects = slices.Clone(t.Projects)
			d.InputSchema = submitSchema(t.Workflows, t.Projects)
			if t.MaxChildren != nil {
				d.MaxChildren = *t.MaxChildren
			}
		}
	}
	if t.Kind == "script" {
		var err error
		d.Timeout, err = parseDuration("tools.timeout", t.Timeout, 30*time.Second)
		if err != nil {
			return d, err
		}
	}
	return d, nil
}

var toolName = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reservedEnv names the variables that lead to an operator token: the daemon
// state directory and the token file. New publications may neither set them in
// a tool environment nor copy their values; they match process.StateDirKey and
// process.OperatorTokenFileKey.
var reservedEnv = []string{"GOWORKER_STATE_DIR", "GOWORKER_OPERATOR_TOKEN_FILE"}

func (c configDTO) hasGrant(grant string) bool {
	return slices.ContainsFunc(c.Tools, func(t Tool) bool {
		return grant == t.Name || (t.Kind == "mcp" && workflows.GrantsServer([]string{grant}, t.Name, t.Expose))
	})
}

// validateTools checks the tool registry. publishing adds the reserved
// environment rule, which stored revisions published before it may break: the
// runtime withholds those entries instead (see process.ResolveEnv).
func (c configDTO) validateTools(errs *Errors, publishing bool) {
	seen := map[string]bool{}
	for i, t := range c.Tools {
		p := indexPath("tools", i)
		if !toolName.MatchString(t.Name) {
			errs.add(CodeInvalidValue, joinPath(p, "name"), "invalid tool name")
		}
		if seen[t.Name] {
			errs.add(CodeInvalidValue, joinPath(p, "name"), "duplicate tool name")
		}
		seen[t.Name] = true
		if t.Kind != "hub" || t.Name != workflows.TaskSubmitTool {
			if t.Workflows != nil {
				errs.add(CodeUnsupported, joinPath(p, "workflows"), "workflows is only supported on the task.submit hub tool")
			}
			if t.Projects != nil {
				errs.add(CodeUnsupported, joinPath(p, "projects"), "projects is only supported on the task.submit hub tool")
			}
			if t.MaxChildren != nil {
				errs.add(CodeUnsupported, joinPath(p, "max_children"), "max_children is only supported on the task.submit hub tool")
			}
		} else {
			c.validateSubmitTool(errs, p, t)
		}
		t.validateKind(errs, p)
		t.validateEnv(errs, p, publishing)
	}
}

func (t Tool) validateKind(errs *Errors, p string) {
	switch t.Kind {
	case "hub":
		if !slices.Contains([]string{workflows.TaskSubmitTool, "task.status", "task.note"}, t.Name) {
			errs.add(CodeInvalidValue, joinPath(p, "name"), "unknown hub tool")
		}
	case "script":
		t.validateScript(errs, p)
	case "mcp":
		if t.URL != "" {
			t.validateRemote(errs, p)
		} else if !filepath.IsAbs(t.Command) {
			errs.add(CodeInvalidValue, joinPath(p, "command"), "command must be an absolute path")
		}
		if t.ProtocolVersion == "" {
			errs.add(CodeRequired, joinPath(p, "protocol_version"), "protocol version is required")
		}
		if t.Mode != "brokered" && t.Mode != "direct" {
			errs.add(CodeInvalidValue, joinPath(p, "mode"), "mode must be brokered or direct")
		}
		if len(t.Expose) == 0 {
			errs.add(CodeRequired, joinPath(p, "expose"), "expose must not be empty")
		}
	case "mail":
		t.validateMail(errs, p)
	default:
		errs.add(CodeInvalidValue, joinPath(p, "kind"), "unknown tool kind")
	}
	t.validateConnection(errs, p)
	if (t.Kind == "script" || t.Kind == "mcp" || t.Kind == "mail") && t.Effect == nil {
		errs.add(CodeRequired, joinPath(p, "effect"), "effect is required")
	}
}

func (t Tool) validateScript(errs *Errors, p string) {
	if len(t.Argv) == 0 || !filepath.IsAbs(t.Argv[0]) {
		errs.add(CodeInvalidValue, joinPath(p, "argv"), "first argument must be an absolute path")
	}
	if t.InputSchema == nil {
		errs.add(CodeRequired, joinPath(p, "input_schema"), "schema is required")
	} else {
		validateSchema(errs, joinPath(p, "input_schema"), t.InputSchema)
		if typ, ok := t.InputSchema["type"].(string); !ok || typ != "object" {
			errs.add(CodeInvalidValue, joinPath(p, "input_schema.type"), "root schema type must be object")
		}
	}
	if t.Timeout != "" {
		checkDuration(errs, joinPath(p, "timeout"), t.Timeout, 10*time.Minute)
	}
}

func (t Tool) validateEnv(errs *Errors, p string, publishing bool) {
	for k, v := range t.Env {
		if !envName.MatchString(k) || !isReference(v) {
			errs.add(CodeInvalidValue, joinPath(joinPath(p, "env"), k), "expected an env:VAR or secret:NAME reference")
			continue
		}
		for _, reserved := range reservedEnv {
			if publishing && (k == reserved || v == "env:"+reserved) {
				errs.add(CodeInvalidValue, joinPath(joinPath(p, "env"), k), "%s is reserved: tools are not told where an operator token is", reserved)
			}
		}
	}
}

// validateSubmitTool checks the workflows a task.submit definition may
// launch. Every listed workflow must end with a human approval, and none may
// run an agent step that could launch tasks itself.
func (c configDTO) validateSubmitTool(errs *Errors, p string, t Tool) {
	if t.Workflows == nil {
		if t.MaxChildren != nil {
			errs.add(CodeRequired, joinPath(p, "workflows"), "max_children requires workflows")
		}
		if t.Projects != nil {
			errs.add(CodeRequired, joinPath(p, "workflows"), "projects requires workflows")
		}
		return
	}
	if t.InputSchema != nil {
		errs.add(CodeConflict, joinPath(p, "input_schema"), "task.submit with workflows has a built-in input schema")
	}
	if t.MaxChildren != nil && (*t.MaxChildren < 1 || *t.MaxChildren > MaxChildrenLimit) {
		errs.add(CodeInvalidValue, joinPath(p, "max_children"), "max_children must be between 1 and %d", MaxChildrenLimit)
	}
	if len(t.Workflows) == 0 || len(t.Workflows) > MaxSubmitWorkflows {
		errs.add(CodeInvalidValue, joinPath(p, "workflows"), "list between 1 and %d workflows", MaxSubmitWorkflows)
	}
	c.validateSubmitProjects(errs, joinPath(p, "projects"), t)
	seen := map[string]bool{}
	for j, id := range t.Workflows {
		wp := indexPath(joinPath(p, "workflows"), j)
		if seen[id] {
			errs.add(CodeInvalidValue, wp, "duplicate workflow %q", id)
			continue
		}
		seen[id] = true
		w, ok := c.Workflows[id]
		if !ok {
			errs.add(CodeInvalidValue, wp, "unknown workflow %q", id)
			continue
		}
		if !w.endsReviewed() {
			errs.add(CodeInvalidValue, wp, "workflow %q must end with an approval step", id)
		}
		for _, s := range w.flat("") {
			if s.Type != StepAgent {
				continue
			}
			candidates := c.stepCandidates(s.Step)
			if i := slices.IndexFunc(candidates, func(candidate stepCandidate) bool {
				return slices.Contains(c.Profiles[candidate.profile].Tools, workflows.TaskSubmitTool)
			}); i >= 0 {
				errs.add(CodeConflict, wp, "workflow %q step %q runs profile %q, which holds the task.submit grant", id, s.ID, candidates[i].profile)
				break
			}
		}
	}
}

// validateSubmitProjects checks the other projects that task.submit may launch
// into. One that no listed workflow runs on could never be used.
func (c configDTO) validateSubmitProjects(errs *Errors, path string, t Tool) {
	if t.Projects != nil && len(t.Projects) == 0 {
		errs.add(CodeInvalidValue, path, "list at least one project, or leave it out")
	}
	seen := map[string]bool{}
	for i, id := range t.Projects {
		at := indexPath(path, i)
		switch {
		case seen[id]:
			errs.add(CodeInvalidValue, at, "duplicate project %q", id)
		case !hasKey(c.Projects, id):
			errs.add(CodeUnknownProject, at, "unknown project %q", id)
		case !slices.ContainsFunc(t.Workflows, func(w string) bool { return slices.Contains(c.Workflows[w].Projects, id) }):
			errs.add(CodeInvalidValue, at, "none of the listed workflows runs on project %q", id)
		}
		seen[id] = true
	}
}

var wholeNumber = regexp.MustCompile(`^\d+$`)

func validateSchema(errs *Errors, path string, schema map[string]any) {
	for k, v := range schema {
		p := joinPath(path, k)
		switch k {
		case "type":
			s, ok := v.(string)
			if !ok || !slices.Contains([]string{"object", "string", "number", "integer", "boolean", "array"}, s) {
				errs.add(CodeInvalidValue, p, "unsupported schema type")
			}
		case "properties":
			m, ok := v.(map[string]any)
			if !ok {
				errs.add(CodeInvalidValue, p, "expected object")
				continue
			}
			for name, x := range m {
				child, ok := x.(map[string]any)
				if !ok {
					errs.add(CodeInvalidValue, joinPath(p, name), "expected schema object")
				} else {
					validateSchema(errs, joinPath(p, name), child)
				}
			}
		case "items":
			m, ok := v.(map[string]any)
			if !ok {
				errs.add(CodeInvalidValue, p, "expected schema object")
			} else {
				validateSchema(errs, p, m)
			}
		case "required":
			a, ok := v.([]any)
			if !ok {
				errs.add(CodeInvalidValue, p, "expected list of strings")
				continue
			}
			for _, x := range a {
				if _, ok := x.(string); !ok {
					errs.add(CodeInvalidValue, p, "expected list of strings")
					break
				}
			}
		case "additionalProperties":
			if b, ok := v.(bool); !ok || b {
				errs.add(CodeInvalidValue, p, "only false is supported")
			}
		case "enum":
			if a, ok := v.([]any); !ok || len(a) == 0 {
				errs.add(CodeInvalidValue, p, "expected non-empty list")
			}
		case "maxLength":
			n := fmt.Sprint(v)
			if !wholeNumber.MatchString(n) {
				errs.add(CodeInvalidValue, p, "expected non-negative integer")
			}
		default:
			errs.add(CodeUnsupported, p, "unsupported schema keyword")
		}
	}
}
