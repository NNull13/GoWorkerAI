package edit

import (
	"encoding/json"
	"strings"
	"testing"
)

// sample is a small published configuration.
const sample = `{
  "apiVersion": "goworker/v1", "max_slots": 1,
  "projects": {"app": {"root": "/app", "check": {"argv": ["go", "test"], "timeout": "5m"}}},
  "team": {"ana": {"profile": "ana", "role": "Writer", "description": "Writes"}, "rev": {"profile": "rev", "role": "Reviewer", "description": "Reads"}},
  "profiles": {"ana": {"adapter": "codex", "access": "edit", "tools": ["notes", "task.submit"]}, "rev": {"adapter": "claude", "access": "read_only"}},
  "tools": [
    {"name": "task.submit", "kind": "hub", "workflows": ["fix"]},
    {"name": "notes", "kind": "mcp", "command": "/bin/notes", "env": {"KEY": "secret:notes"}, "expose": ["read", "write"]}
  ],
  "workflows": {"fix": {"projects": ["app"], "inputs": {"task": {"type": "string", "max_bytes": 100}}, "steps": [
    {"id": "do", "type": "agent", "role": "Writer"},
    {"id": "ways", "type": "parallel", "branches": [{"name": "one", "steps": [{"id": "look", "type": "agent", "profile": "rev"}]}]},
    {"id": "ok", "type": "approval", "of": ["do"]}
  ]}},
  "triggers": {"night": {"source": "schedule", "cron": "0 3 * * *", "project": "app", "target": {"workflow": "fix", "inputs": {"task": "x"}}}}
}`

func readSample(t *testing.T) Document {
	t.Helper()
	d, err := Read([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func changesOf(t *testing.T, args ...string) []Change {
	t.Helper()
	var out []Change
	for _, arg := range args {
		c, ok := ParseChange(arg)
		if !ok {
			t.Fatalf("%q is not a change", arg)
		}
		out = append(out, c)
	}
	return out
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// at returns what is at a path of names of a document.
func at(d Document, path ...string) any {
	var value any = d
	for _, name := range path {
		object, _ := value.(Document)
		value = object[name]
	}
	return value
}

func TestParseChange(t *testing.T) {
	t.Parallel()
	tests := []struct {
		arg  string
		want Change
		ok   bool
	}{
		{"role=Writer", Change{"role", "=", "Writer"}, true},
		{"tools+=a=b", Change{"tools", "+=", "a=b"}, true},
		{"rails.paths.deny-=.env", Change{"rails.paths.deny", "-=", ".env"}, true},
		{"prompt=two\nlines", Change{"prompt", "=", "two\nlines"}, true},
		{"model=", Change{"model", "=", ""}, true},
		{"tools.task.submit.max_children=4", Change{"tools.task.submit.max_children", "=", "4"}, true},
		{"ana", Change{}, false},
		{"--yes", Change{}, false},
		{"https://a.test/?x=1", Change{}, false},
		{"/tmp/a=b", Change{}, false},
		{"rails.=x", Change{}, false},
	}
	for _, tt := range tests {
		if got, ok := ParseChange(tt.arg); got != tt.want || ok != tt.ok {
			t.Errorf("ParseChange(%q) = %+v, %t; want %+v, %t", tt.arg, got, ok, tt.want, tt.ok)
		}
	}
}

func TestSetFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		at   []string
		want string
	}{
		{"number", []string{"max_slots=3"}, []string{"max_slots"}, `3`},
		{"text that looks like a number", []string{"profiles.ana.model=5"}, []string{"profiles", "ana", "model"}, `"5"`},
		{"yes or no", []string{"profiles.ana.network=true"}, []string{"profiles", "ana", "network"}, `true`},
		{"new objects on the way", []string{"rails.paths.deny=.env, secrets/**"}, []string{"rails"}, `{"paths":{"deny":[".env","secrets/**"]}}`},
		{"an empty list is not an absent one", []string{"rails.paths.deny=[]"}, []string{"rails", "paths", "deny"}, `[]`},
		{"list as YAML", []string{"profiles.ana.models=[a, 'b,c']"}, []string{"profiles", "ana", "models"}, `["a","b,c"]`},
		{"adds once", []string{"profiles.ana.tools+=notes,other"}, []string{"profiles", "ana", "tools"}, `["notes","task.submit","other"]`},
		{"takes out", []string{"profiles.ana.tools-=notes"}, []string{"profiles", "ana", "tools"}, `["task.submit"]`},
		{"the last one takes the list out", []string{"profiles.ana.tools-=notes,task.submit"}, []string{"profiles", "ana", "tools"}, `null`},
		{"removes", []string{"projects.app.check="}, []string{"projects", "app"}, `{"root":"/app"}`},
		{"removes an item", []string{"tools.notes="}, []string{"tools"}, `[{"kind":"hub","name":"task.submit","workflows":["fix"]}]`},
		{"a name with a dot", []string{"tools.task.submit.max_children=4"}, []string{"tools"}, `[{"kind":"hub","max_children":4,"name":"task.submit","workflows":["fix"]},{"command":"/bin/notes","env":{"KEY":"secret:notes"},"expose":["read","write"],"kind":"mcp","name":"notes"}]`},
		{"command keeps its timeout", []string{"projects.app.check=npm test"}, []string{"projects", "app", "check"}, `{"argv":["npm","test"],"timeout":"5m"}`},
		{"command for a shell", []string{"projects.app.setup=npm ci && npm run build"}, []string{"projects", "app", "setup"}, `{"argv":["sh","-c","npm ci \u0026\u0026 npm run build"],"timeout":"10m"}`},
		{"script of the project", []string{"projects.app.setup=scripts/setup.sh"}, []string{"projects", "app", "setup", "argv"}, `["sh","-c","scripts/setup.sh"]`},
		{"alternates", []string{"profiles.ana.alternates=claude:opus,antigravity"}, []string{"profiles", "ana", "alternates"}, `[{"adapter":"claude","model":"opus"},{"adapter":"antigravity"}]`},
		{"text input", []string{"workflows.fix.inputs.note=string"}, []string{"workflows", "fix", "inputs", "note"}, `{"max_bytes":8000,"type":"string"}`},
		{"other input", []string{"workflows.fix.inputs.many=integer", "workflows.fix.inputs.many.required=true"}, []string{"workflows", "fix", "inputs", "many"}, `{"required":true,"type":"integer"}`},
		{"free value", []string{"triggers.night.sample={n: 1.5, ok: true}"}, []string{"triggers", "night", "sample"}, `{"n":1.5,"ok":true}`},
		{"free value inside", []string{"triggers.night.sample.a.b=2"}, []string{"triggers", "night", "sample"}, `{"a":{"b":2}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := readSample(t)
			if err := SetFields(d, changesOf(t, tt.args...)); err != nil {
				t.Fatal(err)
			}
			if got := asJSON(t, at(d, tt.at...)); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestSetFieldsOfSteps(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"by its name", []string{"steps.do.prompt=Hi, you", "steps.do.output.fields.sum.type=string"}, `[{"id":"do","output":{"fields":[{"name":"sum","type":"string"}]},"prompt":"Hi, you","role":"Writer","type":"agent"}`},
		{"inside a branch", []string{"steps.ways.branches.one.steps.look.prompt=Look"}, `{"branches":[{"name":"one","steps":[{"id":"look","profile":"rev","prompt":"Look","type":"agent"}]}]`},
		{"by its place", []string{"steps.0.prompt=Hi"}, `[{"id":"do","prompt":"Hi"`},
		{"order", []string{"steps=ok,do"}, `[{"id":"ok","of":["do"],"type":"approval"},{"id":"do","role":"Writer","type":"agent"}]`},
		{"new one", []string{"steps.more.role=Writer"}, `{"id":"more","role":"Writer","type":"agent"}]`},
		{"new one as YAML", []string{"steps+={id: act, type: tool, tool: notes, with: {text: {value: hi}}}"}, `{"id":"act","tool":"notes","type":"tool","with":{"text":{"value":"hi"}}}]`},
		{"value of a tool", []string{"steps.act.type=tool", "steps.act.with.n=3"}, `{"id":"act","type":"tool","with":{"n":{"value":3}}}]`},
		{"takes out", []string{"steps-=ways"}, `[{"id":"do","role":"Writer","type":"agent"},{"id":"ok","of":["do"],"type":"approval"}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := readSample(t)
			if err := SetWorkflow(d, "fix", changesOf(t, tt.args...)); err != nil {
				t.Fatal(err)
			}
			if got := asJSON(t, at(d, "workflows", "fix", "steps")); !strings.Contains(got, tt.want) {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestSetFieldsRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct{ arg, want string }{
		{"slots=2", `the configuration has no field "slots"; it has: apiVersion, approvals`},
		{"profiles.ana.acces=edit", `profiles.ana has no field "acces"; it has: access`},
		{"max_slots=many", "max_slots is a whole number"},
		{"profiles.ana.network=yes", "profiles.ana.network is true or false"},
		{"max_slots+=1", "max_slots is not a list"},
		{"profiles.ana.tools-=none", `profiles.ana.tools has no "none"`},
		{"tools.nothing=", `tools has no "nothing"`},
		{"tools+={name: notes, kind: mcp}", `tools already has "notes"`},
		{"rails=strict", "rails has fields: set them one by one"},
		{"rails=[a]", "rails is an object, not a list"},
		{"rails={a", "rails: yaml"},
		{"max_slots.more=1", "max_slots has no fields"},
		{"workflows.fix.steps=do,lost", `workflows.fix.steps has no "lost" to put in order`},
	}
	for _, tt := range tests {
		err := SetFields(readSample(t), changesOf(t, tt.arg))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error = %v, want %q", tt.arg, err, tt.want)
		}
	}
}

func TestReadDefinition(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"role: Writer\nmax_parallel: 2\n", `{"role": "Writer", "max_parallel": 2}`} {
		d, err := ReadDefinition([]byte(text))
		if got := asJSON(t, d); err != nil || got != `{"max_parallel":2,"role":"Writer"}` {
			t.Errorf("ReadDefinition(%q) = %s, %v", text, got, err)
		}
	}
	for _, text := range []string{"- a\n", "a: [", "? [x]\n: y\n"} {
		if d, err := ReadDefinition([]byte(text)); err == nil {
			t.Errorf("ReadDefinition(%q) = %v, want an error", text, d)
		}
	}
}

func TestCommandText(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"go test ./...", "npm ci && npm test", ""} {
		d := Document{}
		if text != "" {
			d = command(nil, text)
		}
		if got := CommandText(d); got != text {
			t.Errorf("CommandText = %q, want %q", got, text)
		}
	}
}
