package manifest

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/functions"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestToolManifestValidation(t *testing.T) {
	base := `{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object","properties":{"x":{"type":"string","maxLength":5}},"required":["x"],"additionalProperties":false},"effect":false,"env":{"TOKEN":"env:SOURCE"}}`
	cases := []struct {
		name, tool, grant string
		valid             bool
	}{
		{"valid script", base, "run", true}, {"valid hub", `{"name":"task.status","kind":"hub"}`, "task.status", true}, {"valid mcp", `{"name":"server","kind":"mcp","command":"/bin/server","protocol_version":"v1","mode":"direct","expose":["read"],"effect":false}`, "server.read", true},
		{"name", strings.Replace(base, `"run"`, `"UP"`, 1), "", false},
		{"unknown hub", `{"name":"task.nope","kind":"hub"}`, "", false},
		{"mcp path", `{"name":"s","kind":"mcp","command":"relative","protocol_version":"v","mode":"brokered","expose":["x"],"effect":false}`, "", false},
		{"missing schema", strings.Replace(base, `"input_schema":{"type":"object","properties":{"x":{"type":"string","maxLength":5}},"required":["x"],"additionalProperties":false},`, "", 1), "", false},
		{"bad schema root", strings.Replace(base, `"type":"object"`, `"type":"string"`, 1), "", false},
		{"invalid timeout", strings.TrimSuffix(base, "}") + `,"timeout":"soon"}`, "", false},
		{"mcp wildcard", `{"name":"server","kind":"mcp","command":"/bin/server","protocol_version":"v1","mode":"brokered","expose":["read"],"effect":false}`, "server.*", true}, {"kind", strings.Replace(base, `"script"`, `"other"`, 1), "", false}, {"path", strings.Replace(base, `/bin/echo`, `echo`, 1), "", false}, {"env", strings.Replace(base, `env:SOURCE`, `literal`, 1), "", false}, {"effect", strings.Replace(base, `,"effect":false`, ``, 1), "", false}, {"timeout", strings.TrimSuffix(base, "}") + `,"timeout":"11m"}`, "", false}, {"schema", strings.Replace(base, `"maxLength"`, `"pattern"`, 1), "", false}, {"grant", base, "missing", false}, {"mcp protocol", `{"name":"s","kind":"mcp","command":"/bin/x","mode":"brokered","expose":["x"],"effect":false}`, "", false}, {"mcp mode", `{"name":"s","kind":"mcp","command":"/bin/x","protocol_version":"v","mode":"other","expose":["x"],"effect":false}`, "", false}, {"mcp expose", `{"name":"s","kind":"mcp","command":"/bin/x","protocol_version":"v","mode":"brokered","effect":false}`, "", false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			grants := `[]`
			if tt.grant != "" {
				grants = `["` + tt.grant + `"]`
			}
			data := []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake","tools":` + grants + `}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[` + tt.tool + `]}`)
			_, err := Parse(data, testAdapters)
			if (err == nil) != tt.valid {
				t.Fatalf("validation: %v", err)
			}

		})
	}
}

// TestReservedToolEnvironment checks that only new publications reject
// the reserved variables in a tool environment. Stored revisions published before
// the rule stay readable; the runtime withholds those entries.
func TestReservedToolEnvironment(t *testing.T) {
	base := `{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false,"env":{"TOKEN":"env:SOURCE"}}`
	for _, reserved := range reservedEnv {
		for name, tool := range map[string]string{
			"name":       strings.Replace(base, `"TOKEN"`, `"`+reserved+`"`, 1),
			"source":     strings.Replace(base, `env:SOURCE`, `env:`+reserved, 1),
			"mcp name":   `{"name":"s","kind":"mcp","command":"/bin/x","protocol_version":"v","mode":"brokered","expose":["x"],"effect":false,"env":{"` + reserved + `":"env:HOME"}}`,
			"mcp source": `{"name":"s","kind":"mcp","command":"/bin/x","protocol_version":"v","mode":"direct","expose":["x"],"effect":false,"env":{"TOKEN":"env:` + reserved + `"}}`,
		} {
			t.Run(reserved+" "+name, func(t *testing.T) {
				data := []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake"}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[` + tool + `]}`)
				var errs Errors
				if _, _, err := ParseSnapshot(data, testAdapters); !errors.As(err, &errs) || !strings.Contains(err.Error(), reserved+" is reserved") {
					t.Fatalf("publication: %v", err)
				}
				if _, err := Parse(data, testAdapters); err != nil {
					t.Fatalf("stored revision: %v", err)
				}
			})
		}
	}
}

// A revision published before relative check programs were rejected stays readable.
func TestRelativeCheckProgramOnlyStopsPublication(t *testing.T) {
	for _, check := range []string{`{"argv":["./check.sh"]}`, `{"argv":["make"],"lint":{"argv":["bin/lint"]}}`} {
		data := []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo","check":` + check + `}},"profiles":{"p":{"adapter":"fake"}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}}}`)
		if _, _, err := ParseSnapshot(data, testAdapters); err == nil || !strings.Contains(err.Error(), "must be an absolute path or a name on PATH") {
			t.Errorf("publish %s: %v", check, err)
		}
		if _, err := Parse(data, testAdapters); err != nil {
			t.Errorf("stored revision with %s: %v", check, err)
		}
	}
}

func TestToolDecodeSnapshot(t *testing.T) {
	data := []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"dev":{"adapter":"fake","tools":["run"]}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"dev"}]}},"tools":[{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false}]}`)
	cat, snapshot, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Tools) != 1 || cat.Tools[0].Timeout.String() != "30s" || len(cat.Profiles["dev"].Tools) != 1 {
		t.Fatalf("catalog: %+v", cat)
	}
	restored, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if workflows.ToolsDigest(restored.Tools) != workflows.ToolsDigest(cat.Tools) {
		t.Fatal("snapshot lost tool definition")
	}
}

func TestDirectMCPWarnings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	data := `{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake","tools":["docs.read"]}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}},"tools":[{"name":"docs","kind":"mcp","command":"/bin/docs","protocol_version":"v1","mode":"direct","expose":["read"],"effect":false}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := Load(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if warnings := Warnings(catalog); len(warnings) != 1 || warnings[0] != "direct MCP server docs bypasses the broker: calls are not checked or audited by GoWorkerAI" {
		t.Fatalf("warnings = %q", warnings)
	}
}

// submitManifest builds a manifest where profile lead may launch the
// workflows listed in tool, a task.submit definition.
func submitManifest(tool string) []byte {
	return []byte(`{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"},"web":{"root":"/tmp/web"},"idle":{"root":"/tmp/idle"}},
 "profiles":{"lead":{"adapter":"fake","tools":["task.submit"]},"dev":{"adapter":"fake"}},
 "tools":[` + tool + `],
 "workflows":{
  "plan":{"projects":["p"],"steps":[{"id":"plan","type":"agent","profile":"lead"}]},
  "build":{"projects":["p"],"steps":[{"id":"work","type":"agent","profile":"dev"},{"id":"ok","type":"approval","of":["work"]}]},
  "fix":{"projects":["p","web"],"steps":[{"id":"work","type":"agent","profile":"dev"},{"id":"ok","type":"approval","of":["work"]}]},
  "open":{"projects":["p"],"steps":[{"id":"work","type":"agent","profile":"dev"}]},
  "escape":{"projects":["p"],"inputs":{"kind":{"type":"string","max_bytes":20}},"steps":[{"id":"work","type":"agent","profile":"dev"},
   {"id":"route","type":"decision","paths":[{"name":"easy","rules":[{"field":"input.kind","is":"equals","value":"easy"}],"then":"finish"}]},{"id":"ok","type":"approval","of":["work"]}]},
  "nested":{"projects":["p"],"steps":[{"id":"again","type":"agent","profile":"lead"},{"id":"ok","type":"approval","of":["again"]}]}
 }}`)
}

func TestTaskSubmitToolValidation(t *testing.T) {
	cases := []struct {
		name, tool, path, code string
	}{
		{"valid", `{"name":"task.submit","kind":"hub","workflows":["build","fix"],"max_children":20}`, "", ""},
		{"other project", `{"name":"task.submit","kind":"hub","workflows":["build","fix"],"projects":["web"]}`, "", ""},
		{"no projects", `{"name":"task.submit","kind":"hub","workflows":["fix"],"projects":[]}`, "tools[0].projects", CodeInvalidValue},
		{"duplicate project", `{"name":"task.submit","kind":"hub","workflows":["fix"],"projects":["web","web"]}`, "tools[0].projects[1]", CodeInvalidValue},
		{"unknown project", `{"name":"task.submit","kind":"hub","workflows":["fix"],"projects":["ghost"]}`, "tools[0].projects[0]", CodeUnknownProject},
		{"project without a listed workflow", `{"name":"task.submit","kind":"hub","workflows":["fix"],"projects":["idle"]}`, "tools[0].projects[0]", CodeInvalidValue},
		{"projects without workflows", `{"name":"task.submit","kind":"hub","projects":["web"]}`, "tools[0].workflows", CodeRequired},
		{"projects on another tool", `{"name":"task.note","kind":"hub","projects":["web"]}`, "tools[0].projects", CodeUnsupported},
		{"refused without workflows", `{"name":"task.submit","kind":"hub"}`, "", ""},
		{"empty", `{"name":"task.submit","kind":"hub","workflows":[]}`, "tools[0].workflows", CodeInvalidValue},
		{"too many", `{"name":"task.submit","kind":"hub","workflows":["build","build","build","build","build","build","build","build","build","build","build","build","build","build","build","build","build"]}`, "tools[0].workflows", CodeInvalidValue},
		{"duplicate", `{"name":"task.submit","kind":"hub","workflows":["build","build"]}`, "tools[0].workflows[1]", CodeInvalidValue},
		{"unknown", `{"name":"task.submit","kind":"hub","workflows":["missing"]}`, "tools[0].workflows[0]", CodeInvalidValue},
		{"no approval", `{"name":"task.submit","kind":"hub","workflows":["open"]}`, "tools[0].workflows[0]", CodeInvalidValue},
		{"a path without approval", `{"name":"task.submit","kind":"hub","workflows":["escape"]}`, "tools[0].workflows[0]", CodeInvalidValue},
		{"nested grant", `{"name":"task.submit","kind":"hub","workflows":["nested"]}`, "tools[0].workflows[0]", CodeConflict},
		{"schema", `{"name":"task.submit","kind":"hub","workflows":["build"],"input_schema":{"type":"object"}}`, "tools[0].input_schema", CodeConflict},
		{"max children low", `{"name":"task.submit","kind":"hub","workflows":["build"],"max_children":0}`, "tools[0].max_children", CodeInvalidValue},
		{"max children high", `{"name":"task.submit","kind":"hub","workflows":["build"],"max_children":21}`, "tools[0].max_children", CodeInvalidValue},
		{"max children alone", `{"name":"task.submit","kind":"hub","max_children":2}`, "tools[0].workflows", CodeRequired},
		{"other hub tool", `{"name":"task.status","kind":"hub","workflows":["build"]},{"name":"task.submit","kind":"hub"}`, "tools[0].workflows", CodeUnsupported},
		{"script max children", `{"name":"task.submit","kind":"hub"},{"name":"run","kind":"script","argv":["/bin/echo"],"input_schema":{"type":"object"},"effect":false,"max_children":2}`, "tools[1].max_children", CodeUnsupported},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(submitManifest(tt.tool), testAdapters)
			if tt.path == "" {
				if err != nil {
					t.Fatalf("validation: %v", err)
				}
				return
			}
			var errs Errors
			if !errors.As(err, &errs) || !slices.ContainsFunc(errs, func(e *Error) bool { return e.Path == tt.path && e.Code == tt.code }) {
				t.Fatalf("error = %v, want %s at %s", err, tt.code, tt.path)
			}
		})
	}
}

func TestTaskSubmitToolDomain(t *testing.T) {
	cat, err := Parse(submitManifest(`{"name":"task.submit","kind":"hub","workflows":["build","fix"],"max_children":5}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	tool := cat.Tools[0]
	if tool.Effect || tool.ChildLimit() != 5 || !slices.Equal(tool.Workflows, []string{"build", "fix"}) {
		t.Fatalf("tool = %+v", tool)
	}
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"workflow":   map[string]any{"type": "string", "enum": []any{"build", "fix"}},
			"inputs":     map[string]any{"type": "object"},
			"base_task":  map[string]any{"type": "string"},
			"acceptance": map[string]any{"type": "string"},
		},
		"required":             []any{"workflow"},
		"additionalProperties": false,
	}
	if !reflect.DeepEqual(tool.InputSchema, schema) {
		t.Fatalf("schema = %#v", tool.InputSchema)
	}
	// Approvals given before these fields existed must keep matching their digest.
	before := tool
	delete(schema["properties"].(map[string]any), "base_task")
	delete(schema["properties"].(map[string]any), "acceptance")
	before.InputSchema = schema
	data, err := json.Marshal([]workflows.Tool{before})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := workflows.ToolsDigest([]workflows.Tool{tool}), fmt.Sprintf("%x", sha256.Sum256(data)); got != want {
		t.Fatalf("tools digest = %s, want %s", got, want)
	}
	if _, ok := tool.InputSchema["properties"].(map[string]any)["base_task"]; !ok {
		t.Fatal("computing the digest changed the schema")
	}
	if grant, ok := cat.SubmitGrant("lead"); !ok || grant.Name != "task.submit" {
		t.Fatalf("lead grant = %+v %v", grant, ok)
	}
	if _, ok := cat.SubmitGrant("dev"); ok {
		t.Fatal("dev holds no task.submit grant")
	}

	defaults, err := Parse(submitManifest(`{"name":"task.submit","kind":"hub","workflows":["build"]}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if limit := defaults.Tools[0].ChildLimit(); limit != workflows.DefaultMaxChildren {
		t.Fatalf("default child limit = %d", limit)
	}

	wide, err := Parse(submitManifest(`{"name":"task.submit","kind":"hub","workflows":["fix"],"projects":["web"]}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if tool := wide.Tools[0]; !tool.Reaches("p", "web") || !tool.Reaches("p", "p") || tool.Reaches("p", "idle") || tool.InputSchema["properties"].(map[string]any)["project"] == nil {
		t.Fatalf("tool for several projects = %+v", tool)
	}

	refused, err := Parse(submitManifest(`{"name":"task.submit","kind":"hub"}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if tool := refused.Tools[0]; !tool.Effect || tool.InputSchema != nil {
		t.Fatalf("refused tool = %+v", tool)
	}
	if _, ok := refused.SubmitGrant("lead"); ok {
		t.Fatal("task.submit without workflows granted a launch")
	}
}

func TestTaskSubmitToolDigest(t *testing.T) {
	// A definition without workflows or max_children hashes as before they existed.
	plain := []workflows.Tool{{Name: "task.submit", Kind: "hub", Effect: true}}
	data, err := json.Marshal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `[{"name":"task.submit","kind":"hub","effect":true}]` {
		t.Fatalf("canonical bytes = %s", data)
	}
	refused, err := Parse(submitManifest(`{"name":"task.submit","kind":"hub"}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if workflows.ToolsDigest(refused.Tools) != workflows.ToolsDigest(plain) {
		t.Fatal("digest changed for task.submit without workflows")
	}
	digests := map[string]bool{workflows.ToolsDigest(plain): true}
	for _, tool := range []string{
		`{"name":"task.submit","kind":"hub","workflows":["build"]}`,
		`{"name":"task.submit","kind":"hub","workflows":["build","fix"]}`,
		`{"name":"task.submit","kind":"hub","workflows":["build"],"max_children":3}`,
	} {
		cat, err := Parse(submitManifest(tool), testAdapters)
		if err != nil {
			t.Fatal(err)
		}
		digest := workflows.ToolsDigest(cat.Tools)
		if digests[digest] {
			t.Fatalf("digest of %s is not distinct", tool)
		}
		digests[digest] = true
	}
}

const sendSource = `package tool

import (
	"net/http"
	"os"
)

type Input struct {
	To string ` + "`json:\"to\"`" + ` // Who gets it
}

type Output struct {
	ID string ` + "`json:\"id\"`" + `
}

func Run(in Input) (Output, error) {
	_, err := http.Get("https://example.com?key=" + os.Getenv("SEND_TOKEN"))
	return Output{}, err
}
`

func codeManifest(t *testing.T, change func(*Tool)) []byte {
	t.Helper()
	tool := CodeTool("send", "Sends it", functions.Function{Language: functions.Go, Source: sendSource, Outside: true, Examples: []functions.Example{{
		Input: map[string]json.RawMessage{"to": json.RawMessage(`"ana"`)}, Output: map[string]functions.Expect{"id": {Is: functions.Any}},
	}}})
	change(&tool)
	data, err := json.Marshal(tool)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(`{"apiVersion":"goworker/v1","projects":{"app":{"root":"/work/app"}},"tools":[` + string(data) + `],
		"profiles":{"dev":{"adapter":"fake","tools":["send"]}},"workflows":{"fix":{"projects":["app"],"steps":[{"id":"a","type":"agent","profile":"dev"}]}}}`)
}

func TestCodeTool(t *testing.T) {
	cat, err := Parse(codeManifest(t, func(*Tool) {}), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	tool := cat.Tools[0]
	if !tool.Outside || !tool.Acts() || tool.Description != "Sends it" || tool.Timeout == 0 {
		t.Errorf("tool = %+v", tool)
	}
	if want := map[string]string{"SEND_TOKEN": "secret:send_token"}; !reflect.DeepEqual(tool.Env, want) {
		t.Errorf("env = %v", tool.Env)
	}
	if len(tool.Inputs) != 1 || len(tool.Outputs) != 1 || !reflect.DeepEqual(tool.InputSchema["required"], []any{"to"}) {
		t.Errorf("fields = %+v, %+v, %v", tool.Inputs, tool.Outputs, tool.InputSchema)
	}
}

func TestCodeToolRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*Tool)
		want   string
	}{
		"code that does not parse": {func(c *Tool) { c.Source = "package tool\nfunc {" }, "tools[0].source: line 2"},
		"no examples":              {func(c *Tool) { c.Examples = nil }, "examples"},
		"an example of another":    {func(c *Tool) { c.Examples[0].Input = map[string]json.RawMessage{"x": json.RawMessage("1")} }, `no input "x"`},
		"no description":           {func(c *Tool) { c.Description = " " }, "what the tool is for"},
		"network without a word":   {func(c *Tool) { c.Outside = nil }, "outside"},
		"fields of another kind":   {func(c *Tool) { c.Env = map[string]string{"A": "secret:a"} }, "has only"},
		"code in another kind":     {func(c *Tool) { c.Kind, c.Argv, c.Effect = "script", []string{"/bin/x"}, new(false) }, "only supported on tools of kind code"},
		"a name with a dash":       {func(c *Tool) { c.Name = "send-it" }, "letters, digits and _"},
	} {
		if _, err := Parse(codeManifest(t, tt.change), testAdapters); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
}

// A tool that acts outside is refused where the rails forbid it.
func TestCodeToolUnderARail(t *testing.T) {
	data := strings.Replace(string(codeManifest(t, func(*Tool) {})), `"tools":[`, `"rails":{"ceilings":{"effects":"deny"}},"tools":[`, 1)
	if _, _, err := ParseSnapshot([]byte(data), testAdapters); err == nil || !strings.Contains(err.Error(), "acts outside") {
		t.Errorf("error = %v", err)
	}
}

func toolStepManifest(t *testing.T, steps string) []byte {
	t.Helper()
	return []byte(strings.Replace(string(codeManifest(t, func(*Tool) {})), `"projects":["app"],"steps":[{"id":"a","type":"agent","profile":"dev"}]`,
		`"projects":["app"],"inputs":{"who":{"type":"string","max_bytes":100},"many":{"type":"integer"}},"steps":[`+steps+`]`, 1))
}

func TestToolStep(t *testing.T) {
	cat, err := Parse(toolStepManifest(t, `
		{"id":"tell","type":"tool","tool":"send","with":{"to":{"from":"input.many"}},"on_failure":"continue"},
		{"id":"way","type":"decision","paths":[{"name":"bad","rules":[{"field":"tell.ok","is":"equals","value":"false"}],"then":"finish"}],"else":{"then":"continue"}},
		{"id":"a","type":"agent","profile":"dev","from":["tell"]}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	step := cat.Workflows["fix"].Steps[0]
	if step.Kind != workflows.StepTool || step.Tool != "send" || !step.GoOn || step.With["to"].From != "input.many" {
		t.Errorf("step = %+v", step)
	}
	if step.Output == nil || len(step.Output.Fields) != 3 || step.Output.Fields[2].Name != "id" {
		t.Errorf("output = %+v", step.Output)
	}
}

func TestToolStepRefuses(t *testing.T) {
	agent := `{"id":"a","type":"agent","profile":"dev"},`
	for name, tt := range map[string]struct{ steps, want string }{
		"no tool":         {`{"id":"s","type":"tool"}`, "name the tool"},
		"unknown tool":    {`{"id":"s","type":"tool","tool":"other"}`, `no tool "other"`},
		"nothing to give": {`{"id":"s","type":"tool","tool":"send"}`, `say what "to" receives`},
		"unknown name":    {`{"id":"s","type":"tool","tool":"send","with":{"to":{"from":"task.id"},"cc":{"from":"task.id"}}}`, `does not take "cc"`},
		"both":            {`{"id":"s","type":"tool","tool":"send","with":{"to":{"from":"task.id","value":"a"}}}`, "either from or value"},
		"another type":    {`{"id":"s","type":"tool","tool":"send","with":{"to":{"value":3}}}`, "of type string"},
		"unknown input":   {`{"id":"s","type":"tool","tool":"send","with":{"to":{"from":"input.other"}}}`, `no input "other"`},
		"later step":      {`{"id":"s","type":"tool","tool":"send","with":{"to":{"from":"a"}}},` + strings.TrimSuffix(agent, ","), "not declared before"},
		"no such field":   {agent + `{"id":"s","type":"tool","tool":"send","with":{"to":{"from":"a.name"}}}`, `step "a" has no output`},
		"prompt":          {`{"id":"s","type":"tool","tool":"send","prompt":"x","with":{"to":{"from":"task.id"}}}`, "prompt is not allowed in tool steps"},
		"in an agent":     {`{"id":"a","type":"agent","profile":"dev","tool":"send"}`, "tool is not allowed in agent steps"},
		"after a failure": {`{"id":"s","type":"tool","tool":"send","on_failure":"later","with":{"to":{"from":"task.id"}}}`, "want \"stop\" or \"continue\""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(toolStepManifest(t, tt.steps), testAdapters); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
	data := strings.Replace(string(toolStepManifest(t, `{"id":"s","type":"tool","tool":"send","with":{"to":{"from":"task.id"}}}`)), `"tools":["send"]`, `"tools":[]`, 1)
	if _, err := Parse([]byte(data), testAdapters); err != nil {
		t.Errorf("a step needs no grant: %v", err)
	}
	data = strings.Replace(data, `"tools":[`, `"rails":{"ceilings":{"effects":"deny"}},"tools":[`, 1)
	if _, _, err := ParseSnapshot([]byte(data), testAdapters); err == nil || !strings.Contains(err.Error(), "acts outside: the rails forbid it") {
		t.Errorf("rails error = %v", err)
	}
}

func actionManifest(t *testing.T, steps string) []byte {
	t.Helper()
	data := strings.Replace(string(toolStepManifest(t, steps)), `"tools":[`, `"rails":{"git":{"push":"allow"}},"tools":[`, 1)
	return []byte(strings.Replace(data, `"adapter":"fake"`, `"adapter":"fake","access":"edit"`, 1))
}

func TestActionStep(t *testing.T) {
	cat, err := Parse(actionManifest(t, `
		{"id":"a","type":"agent","profile":"dev"},
		{"id":"pr","type":"action","action":"open_pull_request","with":{"into":{"value":"develop"},"draft":{"value":true}},"on_failure":"continue"},
		{"id":"tell","type":"action","action":"send","with":{"to":{"from":"pr.url"}},"approval":"by_rule","ask_when":{"rules":[{"field":"input.many","is":"equals","value":"2"}]}}`), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	steps := cat.Workflows["fix"].Steps
	if pr := steps[1]; pr.Kind != workflows.StepAction || pr.Tool != workflows.ActionOpenPullRequest || pr.Ask != workflows.AskAlways || !pr.GoOn || !pr.TakesWork() || pr.Output == nil {
		t.Errorf("step = %+v", pr)
	}
	if tell := steps[2]; tell.Ask != workflows.AskByRule || len(tell.AskWhen.Rules) != 1 || tell.TakesWork() || tell.Output == nil {
		t.Errorf("step = %+v", tell)
	}
}

func TestActionStepRefuses(t *testing.T) {
	const (
		agent = `{"id":"a","type":"agent","profile":"dev"},`
		pr    = `{"id":"pr","type":"action","action":"open_pull_request"}`
		tell  = `{"id":"tell","type":"action","action":"send","with":{"to":{"from":"task.id"}}%s}`
	)
	telling := func(more string) string { return fmt.Sprintf(tell, more) }
	for name, tt := range map[string]struct{ steps, want string }{
		"no action":              {agent + `{"id":"s","type":"action"}`, "name the built-in action or the tool"},
		"unknown action":         {agent + `{"id":"s","type":"action","action":"fly"}`, `no built-in action "fly"`},
		"missing data":           {agent + `{"id":"s","type":"action","action":"ready_pull_request"}`, `say what "pull_request" receives`},
		"another type":           {agent + `{"id":"s","type":"action","action":"open_pull_request","with":{"draft":{"value":"yes"}}}`, "of type boolean"},
		"unknown data":           {agent + `{"id":"s","type":"action","action":"merge","with":{"onto":{"value":"x"}}}`, `does not take "onto"`},
		"unknown approval":       {telling(`,"approval":"sometimes"`), `unknown approval "sometimes"`},
		"rules without by_rule":  {telling(`,"ask_when":{"rules":[{"field":"input.many","is":"equals","value":"2"}]}`), `ask_when needs approval "by_rule"`},
		"by_rule without rules":  {telling(`,"approval":"by_rule"`), "needs at least one rule"},
		"files in a rule":        {telling(`,"approval":"by_rule","ask_when":{"rules":[{"field":"files","is":"matches","value":"*"}]}`), "cannot ask by the changed files"},
		"unknown field":          {telling(`,"approval":"by_rule","ask_when":{"rules":[{"field":"input.other","is":"equals","value":"b"}]}`), "other"},
		"changed after":          {agent + pr + `,{"id":"b","type":"agent","profile":"dev"}`, `step "b" can change files after this action`},
		"action in an agent":     {`{"id":"a","type":"agent","profile":"dev","action":"send"}`, "action is not allowed in agent steps"},
		"approval in an agent":   {`{"id":"a","type":"agent","profile":"dev","approval":"never"}`, "approval is not allowed in agent steps"},
		"review over an action":  {agent + telling("") + `,{"id":"r","type":"agent","profile":"dev","output":{"fields":[{"name":"verdict","type":"string","required":true,"max_bytes":9,"enum":["approve","changes"]}]},"rework":{"step":"a","when":{"field":"verdict","equals":"changes"}}}`, "would happen twice"},
		"tool name of an action": {agent + `{"id":"s","type":"tool","tool":"merge"}`, `no tool "merge"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := Parse(actionManifest(t, tt.steps), testAdapters); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// The rails decide first whether an action can be in a workflow.
func TestActionStepUnderRails(t *testing.T) {
	t.Parallel()
	const pr = `{"id":"a","type":"agent","profile":"dev"},{"id":"pr","type":"action","action":"open_pull_request"}`
	for _, tt := range []struct{ name, steps, rails, want string }{
		{"push", pr, `{}`, "rails.git.push: allow"},
		{"effects", pr, `{"git":{"push":"allow"},"ceilings":{"effects":"deny"}}`, "the rails forbid it"},
		{"merge stays inside", strings.ReplaceAll(pr, "open_pull_request", "merge"), `{"ceilings":{"effects":"deny"}}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data := strings.Replace(string(toolStepManifest(t, tt.steps)), `"tools":["send"]`, `"tools":[]`, 1)
			data = strings.Replace(data, `"tools":[`, `"rails":`+tt.rails+`,"tools":[`, 1)
			_, _, err := ParseSnapshot([]byte(data), testAdapters)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}
