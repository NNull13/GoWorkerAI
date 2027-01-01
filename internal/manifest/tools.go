package manifest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/rules"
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
	// Credential signs in to URL or to Server, or is the address of a webhook,
	// which is as secret as a key: "secret:NAME" or "env:VAR".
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
	// Language, Source and Examples are the function of a tool made of code, and
	// Description says what it is for, which a webhook also needs. The code says its inputs, its outputs and
	// the keys that it needs.
	Language    string              `json:"language,omitempty"`
	Source      string              `json:"source,omitempty"`
	Description string              `json:"description,omitempty"`
	Examples    []functions.Example `json:"examples,omitempty"`
	// Outside says that the code sends, publishes, pays or deletes something. It
	// is required when the code can reach the network.
	Outside *bool `json:"outside,omitempty"`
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
		d.InputSchema, d.Inputs = mailSchema(), slices.Clone(mailFields)
		d.Timeout = 30 * time.Second
	}
	if t.Kind == "webhook" {
		d.InputSchema, d.Inputs, d.Description = webhookSchema(), slices.Clone(webhookFields), t.Description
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
	if t.Kind == "code" {
		t.describe(&d)
	}
	if t.Kind == "script" || t.Kind == "code" {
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
		if t.Kind != "code" && (t.Language != "" || t.Source != "" || t.Examples != nil || t.Outside != nil) {
			errs.add(CodeUnsupported, p, "language, source, examples and outside are only supported on tools of kind code")
		}
		if t.Kind != "code" && t.Kind != "webhook" && t.Description != "" {
			errs.add(CodeUnsupported, joinPath(p, "description"), "description is only supported on tools of kind code and webhook")
		}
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
	case "webhook":
		t.validateWebhook(errs, p)
	case "code":
		t.validateCode(errs, p)
	default:
		errs.add(CodeInvalidValue, joinPath(p, "kind"), "unknown tool kind")
	}
	t.validateConnection(errs, p)
	if (t.Kind == "script" || t.Kind == "mcp" || t.Kind == "mail" || t.Kind == "webhook") && t.Effect == nil {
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
		for _, s := range w.withBranches("") {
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

const maxToolDescription = 500

// CodeTool writes a function as a tool of the configuration.
func CodeTool(name, description string, f functions.Function) Tool {
	t := Tool{Name: name, Kind: "code", Language: f.Language, Source: f.Source, Description: description, Examples: f.Examples}
	if f.Outside {
		t.Outside = new(true)
	} else if d, _ := functions.Describe(f.Language, f.Source); d.Network {
		t.Outside = new(false)
	}
	return t
}

// describe fills in what the code says about itself.
func (t Tool) describe(d *workflows.Tool) {
	description, _ := functions.Describe(t.Language, t.Source)
	d.Language, d.Source, d.Description, d.Examples = t.Language, t.Source, t.Description, slices.Clone(t.Examples)
	d.Outside = t.Outside != nil && *t.Outside
	d.InputSchema, d.Outputs = description.Schema(), description.Outputs
	d.Inputs = description.Inputs
	d.Env = nil
	for _, key := range description.Keys {
		if d.Env == nil {
			d.Env = make(map[string]string)
		}
		d.Env[key] = secretPrefix + functions.SecretOf(key)
	}
}

func (t Tool) validateDescription(errs *Errors, p string) {
	if strings.TrimSpace(t.Description) == "" || len(t.Description) > maxToolDescription {
		errs.add(CodeRequired, joinPath(p, "description"), "say what the tool is for, in %d bytes at most", maxToolDescription)
	}
}

func (t Tool) validateCode(errs *Errors, p string) {
	if strings.Contains(t.Name, ".") || strings.Contains(t.Name, "-") {
		errs.add(CodeInvalidValue, joinPath(p, "name"), "the name of a tool made of code has only lowercase letters, digits and _")
	}
	if t.Argv != nil || t.InputSchema != nil || t.Env != nil || t.Effect != nil || t.Command != "" || t.Args != nil || t.Mode != "" || t.Expose != nil {
		errs.add(CodeUnsupported, p, "a tool made of code has only name, kind, language, source, description, examples, outside and timeout")
	}
	t.validateDescription(errs, p)
	if t.Timeout != "" {
		checkDuration(errs, joinPath(p, "timeout"), t.Timeout, 10*time.Minute)
	}
	d, problems := functions.Describe(t.Language, t.Source)
	for _, problem := range problems {
		if problem.Line > 0 {
			errs.add(CodeInvalidValue, joinPath(p, "source"), "line %d: %s", problem.Line, problem.Message)
		} else {
			errs.add(CodeInvalidValue, joinPath(p, "source"), "%s", problem.Message)
		}
	}
	if len(problems) > 0 {
		return
	}
	if d.Network && t.Outside == nil {
		errs.add(CodeRequired, joinPath(p, "outside"), "the code can reach the network: say with true or false whether it sends, publishes, pays or deletes something")
	}
	if len(t.Examples) == 0 || len(t.Examples) > functions.MaxExamples {
		errs.add(CodeRequired, joinPath(p, "examples"), "give between 1 and %d examples", functions.MaxExamples)
	}
	for i, example := range t.Examples {
		if err := example.Validate(d); err != nil {
			errs.add(CodeInvalidValue, indexPath(joinPath(p, "examples"), i), "%v", err)
		}
	}
}

// WithTool returns a published configuration with a tool added, or in the place
// of the one with its name. The rest stays as it is.
func WithTool(data []byte, tool Tool) ([]byte, error) {
	var config map[string]json.RawMessage
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	var list []json.RawMessage
	if raw := config["tools"]; raw != nil {
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
	}
	encoded, err := json.Marshal(tool)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(raw json.RawMessage) bool {
		var other struct {
			Name string `json:"name"`
		}
		return json.Unmarshal(raw, &other) == nil && other.Name == tool.Name
	})
	if i < 0 {
		list = append(list, encoded)
	} else {
		list[i] = encoded
	}
	if config["tools"], err = json.Marshal(list); err != nil {
		return nil, err
	}
	return json.Marshal(config)
}

// Ways to go on when the tool of a step fails.
const (
	onFailureStop     = "stop"
	onFailureContinue = "continue"
)

// stepTool returns the tool of a step, or that the step cannot use it.
func (c configDTO) stepTool(s Step) (workflows.Tool, bool) {
	if builtin, ok := workflows.BuiltinAction(s.Action); ok {
		return builtin, true
	}
	i := slices.IndexFunc(c.Tools, func(t Tool) bool { return t.Name == s.Tool+s.Action })
	if i < 0 || !slices.Contains([]string{"code", "mail", "webhook"}, c.Tools[i].Kind) {
		return workflows.Tool{}, false
	}
	tool, err := c.Tools[i].domain()
	return tool, err == nil
}

// toolOutput declares what a tool step hands over, or nil.
func (c configDTO) toolOutput(s Step) *Output {
	tool, ok := c.stepTool(s)
	if !ok {
		return nil
	}
	out := workflows.ToolOutput(tool, s.OnFailure == onFailureContinue)
	fields := make([]OutputField, 0, len(out.Fields))
	for _, f := range out.Fields {
		fields = append(fields, OutputField{Name: f.Name, Type: string(f.Type), Required: f.Required, MaxBytes: f.MaxBytes})
	}
	return &Output{Fields: fields, MaxBytes: out.MaxBytes}
}

// validateToolStep checks that the tool exists and that each of its inputs
// receives something of its type that the task has by then.
func (c configDTO) validateToolStep(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
	forbid(errs, path, "profile", s.Type, s.Profile != "")
	forbid(errs, path, "prompt", s.Type, s.Prompt != "")
	forbid(errs, path, "from", s.Type, len(s.From) > 0)
	forbid(errs, path, "of", s.Type, len(s.Of) > 0)
	if s.OnFailure != "" && s.OnFailure != onFailureStop && s.OnFailure != onFailureContinue {
		errs.add(CodeInvalidValue, joinPath(path, "on_failure"), "on_failure is %q, want %q or %q", s.OnFailure, onFailureStop, onFailureContinue)
	}
	toolPath := joinPath(path, "tool")
	if s.Tool == "" {
		errs.add(CodeRequired, toolPath, "name the tool that the step uses")
		return
	}
	tool, ok := c.stepTool(s)
	if !ok {
		errs.add(CodeInvalidValue, toolPath, "there is no tool %q made of code, or that sends mail or to a webhook", s.Tool)
		return
	}
	validateToolData(errs, path, w, pos, s, tool, first, order)
}

// validateToolData checks what the step gives to its tool.
func validateToolData(errs *Errors, path string, w Workflow, pos int, s Step, tool workflows.Tool, first map[string]int, order ways) {
	if s.OnFailure == onFailureContinue && slices.ContainsFunc(tool.Outputs, func(f functions.Field) bool {
		return f.Name == workflows.FieldOK || f.Name == workflows.FieldError
	}) {
		errs.add(CodeConflict, joinPath(path, "on_failure"), "with %q the step says itself whether it worked, in %q and %q: the tool cannot return fields with those names", onFailureContinue, workflows.FieldOK, workflows.FieldError)
	}
	withPath := joinPath(path, "with")
	for _, name := range sortedKeys(s.With) {
		if !slices.ContainsFunc(tool.Inputs, func(f functions.Field) bool { return f.Name == name }) {
			errs.add(CodeInvalidValue, joinPath(withPath, name), "the tool %q does not take %q", tool.Name, name)
		}
	}
	for _, field := range tool.Inputs {
		at := joinPath(withPath, field.Name)
		value, named := s.With[field.Name]
		switch {
		case named && (value.From == "") == (value.Value == nil):
			errs.add(CodeInvalidValue, at, "say either from or value")
		case named && value.Value != nil:
			if !functions.Holds(field.Type, value.Value) {
				errs.add(CodeInvalidValue, at, "the value must be of type %s", field.Type)
			}
		case !named && !hasKey(w.Inputs, field.Name):
			if !field.Optional {
				errs.add(CodeRequired, at, "say what %q receives: the task has no input with that name", field.Name)
			}
		default:
			from := value.From
			if !named {
				from = workflows.InputField + field.Name
			}
			kind, problem := sourceKind(w, pos, s.ID, from, first, order)
			if problem != "" {
				errs.add(CodeInvalidValue, at, "%s", problem)
			} else if field.Type != functions.Text && field.Type != kind && (field.Type != functions.Decimal || kind != functions.Integer) {
				errs.add(CodeInvalidValue, at, "%q takes %s, and %s is %s", field.Name, field.Type, from, kind)
			}
		}
	}
}

// sourceKind returns the type of what a step can receive, or why it cannot.
func sourceKind(w Workflow, pos int, step, from string, first map[string]int, order ways) (kind, problem string) {
	if from == workflows.TaskID || from == workflows.TaskProject {
		return functions.Text, ""
	}
	if name, ok := strings.CutPrefix(from, workflows.InputField); ok {
		if in, declared := w.Inputs[name]; declared {
			return in.Type, ""
		}
		return "", fmt.Sprintf("the workflow has no input %q", name)
	}
	source, name := from, ""
	at, known := first[source]
	if !known {
		source, name, _ = workflows.CutStepField(from)
		at, known = first[source]
	}
	switch {
	case !known:
		if why := cmp.Or(order.hidden[from], order.hidden[source]); why != "" {
			return "", why
		}
		return "", fmt.Sprintf("%q is not input.NAME, STEP, STEP.FIELD, %s or %s", from, workflows.TaskID, workflows.TaskProject)
	case at >= pos:
		return "", fmt.Sprintf("step %q is not declared before this step", source)
	case !order.sure(source, step):
		return "", fmt.Sprintf("step %q does not always run before this step, so its answer may not exist", source)
	case name == "" && w.Steps[at].Type != StepAgent && w.Steps[at].Type != StepTool && w.Steps[at].Type != StepAction && w.Steps[at].Type != StepWorkflow && w.Steps[at].Type != StepParallel:
		return "", fmt.Sprintf("step %q gives no answer", source)
	case name == "":
		return functions.Text, ""
	case w.Steps[at].Output == nil:
		return "", fmt.Sprintf("step %q has no output", source)
	}
	for _, field := range w.Steps[at].Output.Fields {
		if field.Name == name {
			if field.Type == string(workflows.InputList) {
				return "", fmt.Sprintf("%q is a list, which cannot be passed as an input", from)
			}
			return field.Type, ""
		}
	}
	return "", fmt.Sprintf("the output of step %q has no field %q", source, name)
}

// goesBackOverAction refuses to run a step again when that would repeat an action.
const goesBackOverAction = "the work cannot go back to %q over the action %q, which would happen twice"

// actsBetween returns the first action step between two positions, or "".
func actsBetween(w Workflow, from, to int) string {
	for _, s := range w.Steps[from:to] {
		if s.Type == StepAction {
			return s.ID
		}
	}
	return ""
}

// validateAction checks an action step: what it does, with which data, and when
// it asks a person.
func (c configDTO) validateAction(errs *Errors, path string, w Workflow, pos int, s Step, first map[string]int, order ways) {
	forbid(errs, path, "profile", s.Type, s.Profile != "")
	forbid(errs, path, "prompt", s.Type, s.Prompt != "")
	forbid(errs, path, "from", s.Type, len(s.From) > 0)
	forbid(errs, path, "of", s.Type, len(s.Of) > 0)
	if s.OnFailure != "" && s.OnFailure != onFailureStop && s.OnFailure != onFailureContinue {
		errs.add(CodeInvalidValue, joinPath(path, "on_failure"), "on_failure is %q, want %q or %q", s.OnFailure, onFailureStop, onFailureContinue)
	}
	validateAsk(errs, path, w, s, first, order)
	actionPath := joinPath(path, "action")
	_, builtin := workflows.BuiltinAction(s.Action)
	tool, ok := c.stepTool(s)
	switch {
	case s.Action == "":
		errs.add(CodeRequired, actionPath, "name the built-in action or the tool that the step carries out")
		return
	case builtin && slices.ContainsFunc(c.Tools, func(t Tool) bool { return t.Name == s.Action }):
		errs.add(CodeConflict, actionPath, "%q is a built-in action and a tool; give the tool another name", s.Action)
	case !ok:
		errs.add(CodeInvalidValue, actionPath, "there is no built-in action %q, and no tool with that name made of code, or that sends mail or to a webhook", s.Action)
		return
	}
	if s.domain(workflows.Profile{}).TakesWork() {
		if order.outer > 0 {
			errs.add(CodeInvalidValue, actionPath, "%q cannot be inside a branch: the work of the branches is joined after the parallel step", s.Action)
		}
		for _, later := range w.Steps[pos+1:] {
			if (c.edits(later) || later.Type == StepParallel && c.branchesEdit(later)) && order.can(s.ID, later.ID) {
				errs.add(CodeInvalidValue, actionPath, "step %q can change files after this action, which takes them as they are; put the action after it", later.ID)
			}
		}
	}
	validateToolData(errs, path, w, pos, s, tool, first, order)
}

// validateAsk checks when an action step asks a person.
func validateAsk(errs *Errors, path string, w Workflow, s Step, first map[string]int, order ways) {
	whenPath := joinPath(path, "ask_when")
	switch s.Approval {
	case "", workflows.AskNever:
		if s.AskWhen != nil {
			errs.add(CodeInvalidValue, whenPath, "ask_when needs approval %q", workflows.AskByRule)
		}
		return
	case workflows.AskByRule:
	default:
		errs.add(CodeInvalidValue, joinPath(path, "approval"), "unknown approval %q, want %q, %q or %q", s.Approval, workflows.AskAlways, workflows.AskByRule, workflows.AskNever)
		return
	}
	if s.AskWhen == nil || len(s.AskWhen.Rules) == 0 {
		errs.add(CodeRequired, joinPath(whenPath, "rules"), "approval %q needs at least one rule", workflows.AskByRule)
		return
	}
	if len(s.AskWhen.Rules) > rules.MaxRules {
		errs.add(CodeTooLarge, joinPath(whenPath, "rules"), "%d rules declared, more than %d", len(s.AskWhen.Rules), rules.MaxRules)
	}
	if s.AskWhen.Match != "" && s.AskWhen.Match != rules.MatchAny {
		errs.add(CodeInvalidValue, joinPath(whenPath, "match"), "unknown match %q, want %q or %q", s.AskWhen.Match, rules.MatchAll, rules.MatchAny)
	}
	for i, rule := range s.AskWhen.Rules {
		at := indexPath(joinPath(whenPath, "rules"), i)
		if rule.Field == workflows.FilesField {
			errs.add(CodeInvalidValue, joinPath(at, "field"), "an action cannot ask by the changed files; the rails do, with paths.require_approval")
			continue
		}
		validateRule(errs, at, w, s.ID, rule, first, order)
	}
}

// unaskedWarnings names the steps that act outside the project without asking
// anybody before.
func unaskedWarnings(c workflows.Catalog) []string {
	var warnings []string
	for _, name := range sortedKeys(c.Workflows) {
		asked := false
		for _, step := range c.Workflows[name].AllSteps() {
			asked = asked || step.Kind == workflows.StepApproval
			tool, ok := c.ToolByName(step.Tool)
			if step.Kind == workflows.StepTool && ok && tool.Acts() && !asked {
				warnings = append(warnings, fmt.Sprintf("workflow %s uses %s in step %s without asking anybody; make it an action step to approve what it sends", name, step.Tool, step.ID))
			}
		}
	}
	return warnings
}
