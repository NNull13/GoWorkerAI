package manifest

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// validConfig returns a fresh valid config on every call, so tests may
// mutate it freely.
func validConfig() configDTO {
	return configDTO{
		APIVersion: APIVersion,
		Projects: map[string]Project{
			"backend": {Root: "/work/backend", Check: Command{Argv: []string{"go", "test", "./..."}}},
			"docs":    {Root: "/work/docs"},
		},
		Profiles: map[string]Profile{
			"dev":  {Adapter: adapterCodex, Instructions: "Fix the bug."},
			"fake": {Adapter: adapterFake},
		},
		Workflows: map[string]Workflow{
			"fix": {
				Projects: []string{"backend"},
				Inputs: map[string]Input{
					"issue":    {Type: InputString, Required: true, MaxBytes: 32},
					"priority": {Type: InputInteger, Enum: []string{"1", "2", "3"}},
					"dry_run":  {Type: InputBoolean},
					"mode":     {Type: InputString, MaxBytes: 16, Enum: []string{"fast", "safe"}},
				},
				Steps: []Step{
					{ID: "implement", Type: StepAgent, Profile: "dev"},
					{ID: "test", Type: StepCheck},
					{ID: "summarize", Type: StepAgent, Profile: "fake", Prompt: "Summarize.", From: []string{"implement", "test"}},
					{ID: "review", Type: StepApproval, Of: []string{"implement", "test"}},
				},
			},
		},
	}
}

func editProfile(c *configDTO, id string, edit func(*Profile)) {
	p := c.Profiles[id]
	edit(&p)
	c.Profiles[id] = p
}

func editWorkflow(c *configDTO, edit func(*Workflow)) {
	w := c.Workflows["fix"]
	edit(&w)
	c.Workflows["fix"] = w
}

func editInput(c *configDTO, name string, edit func(*Input)) {
	editWorkflow(c, func(w *Workflow) {
		in := w.Inputs[name]
		edit(&in)
		w.Inputs[name] = in
	})
}

// requireCode fails the test unless err is Errors holding code.
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want %s", code)
	}
	var errs Errors
	if !errors.As(err, &errs) {
		t.Fatalf("got %T %v, want config.Errors", err, err)
	}
	if !errs.Has(code) {
		t.Fatalf("got %v, want code %s", err, code)
	}
}

func mustCanonical(t *testing.T, c configDTO) []byte {
	t.Helper()
	data, err := c.Canonical(testAdapters)
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	return data
}

func TestValidConfig(t *testing.T) {
	if err := validConfig().Validate(testAdapters); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateRejects(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*configDTO)
		code   string
	}{
		{"missing api version", func(c *configDTO) { c.APIVersion = "" }, CodeRequired},
		{"unsupported api version", func(c *configDTO) { c.APIVersion = "goworker/v2" }, CodeUnsupportedVersion},
		{"unsupported language", func(c *configDTO) { c.Language = "fr" }, CodeInvalidValue},
		{"no projects", func(c *configDTO) { c.Projects = nil }, CodeRequired},
		{"no workflows", func(c *configDTO) { c.Workflows = nil }, CodeRequired},
		{"invalid id", func(c *configDTO) { c.Projects["bad id"] = Project{Root: "/x"} }, CodeInvalidID},
		{"relative project root", func(c *configDTO) { c.Projects["docs"] = Project{Root: "work/docs"} }, CodeInvalidPath},
		{"file system root", func(c *configDTO) { c.Projects["docs"] = Project{Root: "/"} }, CodeInvalidPath},
		{"relative executable", func(c *configDTO) { c.Executables = map[string]string{"codex": "bin/codex"} }, CodeInvalidPath},
		{"fake executable", func(c *configDTO) { c.Executables = map[string]string{"fake": "/bin/true"} }, CodeUnknownAdapter},
		{"check timeout without argv", func(c *configDTO) { c.Projects["docs"] = Project{Root: "/d", Check: Command{Timeout: "1m"}} }, CodeInvalidValue},
		{"empty argument", func(c *configDTO) {
			c.Projects["docs"] = Project{Root: "/d", Check: Command{Argv: []string{"make", ""}}}
		}, CodeInvalidValue},
		{"unknown adapter", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Adapter = "claude" }) }, CodeUnknownAdapter},
		{"missing adapter", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Adapter = "" }) }, CodeRequired},
		{"native shell", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Native.Shell = "workspace" }) }, CodeUnsupported},
		{"codex edit", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Access = AccessEdit }) }, CodeUnsupported},
		{"codex read-only network", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Network = true }) }, CodeUnsupported},
		{"unknown access", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Access = "full" }) }, CodeInvalidValue},
		{"native mcp", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Native.MCP = []string{"github"} }) }, CodeUnsupported},
		{"container isolation", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Isolation = "container" }) }, CodeUnsupported},
		{"both instructions", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.InstructionsFile = "dev.md" }) }, CodeConflict},
		{"instructions file escapes", func(c *configDTO) {
			editProfile(c, "dev", func(p *Profile) { p.Instructions, p.InstructionsFile = "", "../dev.md" })
		}, CodeInvalidPath},
		{"absolute instructions file", func(c *configDTO) {
			editProfile(c, "dev", func(p *Profile) { p.Instructions, p.InstructionsFile = "", "/etc/dev.md" })
		}, CodeInvalidPath},
		{"instructions too large", func(c *configDTO) {
			editProfile(c, "dev", func(p *Profile) { p.Instructions = strings.Repeat("a", MaxInstructionsBytes+1) })
		}, CodeTooLarge},
		{"model with newline", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Model = "gpt\n5" }) }, CodeInvalidValue},
		{"zero timeout", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Timeout = "0s" }) }, CodeInvalidDuration},
		{"negative timeout", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Timeout = "-1m" }) }, CodeInvalidDuration},
		{"timeout too long", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Timeout = "25h" }) }, CodeInvalidDuration},
		{"malformed timeout", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Timeout = "soon" }) }, CodeInvalidDuration},
		{"approval timeout too long", func(c *configDTO) { c.Approvals.Timeout = "721h" }, CodeInvalidDuration},
		{"unknown project", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Projects = []string{"ghost"} }) }, CodeUnknownProject},
		{"no workflow projects", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Projects = nil }) }, CodeRequired},
		{"repeated project", func(c *configDTO) {
			editWorkflow(c, func(w *Workflow) { w.Projects = []string{"backend", "backend"} })
		}, CodeInvalidValue},
		{"check without command", func(c *configDTO) {
			editWorkflow(c, func(w *Workflow) { w.Projects = []string{"backend", "docs"} })
		}, CodeRequired},
		{"no steps", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps = nil }) }, CodeRequired},
		{"unknown profile", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[0].Profile = "ghost" }) }, CodeUnknownProfile},
		{"agent without profile", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[0].Profile = "" }) }, CodeRequired},
		{"forward ref", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[2].From = []string{"review"} }) }, CodeForwardRef},
		{"self ref", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[3].Of = []string{"review"} }) }, CodeForwardRef},
		{"unknown step", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[3].Of = []string{"ghost"} }) }, CodeUnknownStep},
		{"repeated ref", func(c *configDTO) {
			editWorkflow(c, func(w *Workflow) { w.Steps[3].Of = []string{"test", "test"} })
		}, CodeInvalidValue},
		{"duplicate step", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[1].ID = "implement" }) }, CodeDuplicateStep},
		{"missing step id", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[1].ID = "" }) }, CodeRequired},
		{"unknown step type", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[1].Type = "deploy" }) }, CodeInvalidValue},
		{"check with profile", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[1].Profile = "dev" }) }, CodeInvalidValue},
		{"agent with of", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[0].Of = []string{"test"} }) }, CodeInvalidValue},
		{"approval without of", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[3].Of = nil }) }, CodeRequired},
		{"approval with prompt", func(c *configDTO) { editWorkflow(c, func(w *Workflow) { w.Steps[3].Prompt = "ok?" }) }, CodeInvalidValue},
		{"string without max_bytes", func(c *configDTO) { editInput(c, "issue", func(in *Input) { in.MaxBytes = 0 }) }, CodeRequired},
		{"max_bytes too large", func(c *configDTO) { editInput(c, "issue", func(in *Input) { in.MaxBytes = MaxInputBytes + 1 }) }, CodeTooLarge},
		{"integer with max_bytes", func(c *configDTO) { editInput(c, "priority", func(in *Input) { in.MaxBytes = 4 }) }, CodeInvalidValue},
		{"non-canonical integer enum", func(c *configDTO) { editInput(c, "priority", func(in *Input) { in.Enum = []string{"01"} }) }, CodeInvalidValue},
		{"boolean enum", func(c *configDTO) { editInput(c, "dry_run", func(in *Input) { in.Enum = []string{"true"} }) }, CodeInvalidValue},
		{"enum over max_bytes", func(c *configDTO) {
			editInput(c, "mode", func(in *Input) { in.Enum = []string{"much-too-long-value"} })
		}, CodeInvalidValue},
		{"duplicate enum", func(c *configDTO) { editInput(c, "mode", func(in *Input) { in.Enum = []string{"fast", "fast"} }) }, CodeInvalidValue},
		{"unknown input type", func(c *configDTO) { editInput(c, "dry_run", func(in *Input) { in.Type = "float" }) }, CodeInvalidValue},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.mutate(&c)
			requireCode(t, c.Validate(testAdapters), tt.code)
		})
	}
}

func TestValidateReportsPaths(t *testing.T) {
	c := validConfig()
	editWorkflow(&c, func(w *Workflow) { w.Steps[2].From = []string{"implement", "review"} })
	err := c.Validate(testAdapters)
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want *Error", err)
	}
	if e.Code != CodeForwardRef || e.Path != "workflows.fix.steps[2].from[1]" {
		t.Fatalf("got %s at %q, want %s at workflows.fix.steps[2].from[1]", e.Code, e.Path, CodeForwardRef)
	}
}

func TestNormalizationDefaults(t *testing.T) {
	c, err := parse(mustCanonical(t, validConfig()), testAdapters)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	dev := c.Profiles["dev"]
	if dev.Isolation != IsolationNone || dev.Access != AccessReadOnly || dev.Network || dev.Timeout != DefaultProfileTimeout.String() {
		t.Errorf("codex profile defaults = %+v", dev)
	}
	if got := c.Profiles["fake"].Access; got != AccessReadOnly {
		t.Errorf("fake access = %q, want %q", got, AccessReadOnly)
	}
	if got := c.Projects["backend"].Check.Timeout; got != DefaultCheckTimeout.String() {
		t.Errorf("check timeout = %q, want %q", got, DefaultCheckTimeout)
	}
	if got := c.Projects["docs"].Check; !reflect.DeepEqual(got, Command{}) {
		t.Errorf("docs check = %+v, want zero", got)
	}
	if got := c.Approvals.Timeout; got != DefaultApprovalTimeout.String() {
		t.Errorf("approvals timeout = %q, want %q", got, DefaultApprovalTimeout)
	}
}

func TestCanonicalRoundTrip(t *testing.T) {
	data := mustCanonical(t, validConfig())
	c, err := parse(data, testAdapters)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if want := validConfig().normalized(); !reflect.DeepEqual(c, want) {
		t.Errorf("Parse(Canonical()) =\n%+v\nwant\n%+v", c, want)
	}
	if again := mustCanonical(t, c); !bytes.Equal(again, data) {
		t.Errorf("canonical form is not stable:\n%s\n%s", data, again)
	}
}

func TestCanonicalIgnoresSpelling(t *testing.T) {
	a := validConfig()
	b := validConfig()
	b.Projects["backend"] = Project{Root: "/work/./backend/", Check: Command{Argv: []string{"go", "test", "./..."}, Timeout: "600s"}}
	editProfile(&b, "dev", func(p *Profile) {
		p.Isolation, p.Access, p.Native.MCP, p.Timeout = IsolationNone, AccessReadOnly, []string{}, "1800s"
	})
	b.Approvals.Timeout = "1440m"
	if x, y := mustCanonical(t, a), mustCanonical(t, b); !bytes.Equal(x, y) {
		t.Errorf("equivalent configs differ:\n%s\n%s", x, y)
	}
}

func TestCanonicalDoesNotMutate(t *testing.T) {
	c := validConfig()
	mustCanonical(t, c)
	if err := c.Validate(testAdapters); err != nil {
		t.Fatal(err)
	}
	if p := c.Profiles["dev"]; p.Isolation != "" || p.Access != "" || p.Timeout != "" {
		t.Errorf("profile was modified: %+v", p)
	}
}

func TestCanonicalRejectsInvalid(t *testing.T) {
	c := validConfig()
	c.APIVersion = ""
	_, err := c.Canonical(testAdapters)
	requireCode(t, err, CodeRequired)

	c = validConfig()
	editProfile(&c, "dev", func(p *Profile) { p.Instructions, p.InstructionsFile = "", "dev.md" })
	if err := c.Validate(testAdapters); err != nil {
		t.Fatalf("Validate accepts an unmaterialized manifest, got %v", err)
	}
	_, err = c.Canonical(testAdapters)
	requireCode(t, err, CodeInvalidValue)
}

func TestParseRejects(t *testing.T) {
	tests := []struct {
		name string
		data string
		code string
	}{
		{"unmaterialized instructions", `{"apiVersion":"goworker/v1","projects":{"b":{"root":"/b"}},` +
			`"profiles":{"p":{"adapter":"fake","instructions_file":"p.md"}},` +
			`"workflows":{"w":{"projects":["b"],"steps":[{"id":"a","type":"agent","profile":"p"}]}}}`, CodeInvalidValue},
		{"duplicate key", `{"apiVersion":"goworker/v1","apiVersion":"goworker/v1"}`, CodeDuplicateKey},
		{"unknown field", `{"apiVersion":"goworker/v1","layout":{}}`, CodeUnknownField},
		{"case-insensitive field", `{"APIVERSION":"goworker/v1"}`, CodeUnknownField},
		{"yaml", "apiVersion: goworker/v1\n", CodeSyntax},
		{"empty", "", CodeSyntax},
		{"too large", strings.Repeat(" ", MaxSnapshotBytes+1), CodeTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.data), testAdapters)
			requireCode(t, err, tt.code)
		})
	}
}

func TestErrorsFormatting(t *testing.T) {
	errs := Errors{
		{Code: CodeRequired, Path: "apiVersion", Message: "apiVersion is required"},
		{Code: CodeSyntax, Message: "bad"},
	}
	want := "2 configuration errors:\n\tREQUIRED at apiVersion: apiVersion is required\n\tSYNTAX: bad"
	if got := errs.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestParseSnapshotPreservesCanonicalBytes(t *testing.T) {
	want := mustCanonical(t, validConfig())
	expanded := append([]byte(" \n"), want...)
	got, snapshot, err := ParseSnapshot(expanded, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(snapshot, want) {
		t.Fatalf("snapshot = %s, want %s", snapshot, want)
	}
	wantCatalog, err := Parse(want, testAdapters)
	if err != nil || !reflect.DeepEqual(got, wantCatalog) {
		t.Fatalf("catalog = %+v, want %+v, Parse error: %v", got, wantCatalog, err)
	}
	_, _, err = ParseSnapshot([]byte(`{"apiVersion":"bad"}`), testAdapters)
	requireCode(t, err, CodeUnsupportedVersion)
}

func TestLanguageIsOptionalAndOmittedWhenAbsent(t *testing.T) {
	if data := mustCanonical(t, validConfig()); bytes.Contains(data, []byte(`"language"`)) {
		t.Fatalf("canonical form without a language contains it: %s", data)
	}
	for _, language := range []string{"en", "es"} {
		c := validConfig()
		c.Language = language
		data := mustCanonical(t, c)
		if !bytes.Contains(data, []byte(`"language":"`+language+`"`)) {
			t.Fatalf("canonical form lost language %q: %s", language, data)
		}
		cat, err := Parse(data, testAdapters)
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if cat.Language != language {
			t.Errorf("catalog language = %q, want %q", cat.Language, language)
		}
	}
}

func TestLanguageErrorPath(t *testing.T) {
	c := validConfig()
	c.Language = "fr"
	var e *Error
	if err := c.Validate(testAdapters); !errors.As(err, &e) || e.Path != "language" {
		t.Fatalf("Validate = %v, want an error at path language", err)
	}
}

func TestCanonicalDispatchLimits(t *testing.T) {
	c := validConfig()
	for _, key := range []string{`"max_slots"`, `"max_parallel"`} {
		if bytes.Contains(mustCanonical(t, c), []byte(key)) {
			t.Fatalf("canonical snapshot contains omitted key %s", key)
		}
	}
	c.MaxSlots = new(64)
	p := c.Projects["backend"]
	p.MaxParallel = new(1)
	c.Projects["backend"] = p
	data := mustCanonical(t, c)
	parsed, err := parse(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed, c.normalized()) || !bytes.Equal(mustCanonical(t, parsed), data) {
		t.Fatalf("dispatch limits did not round trip: %s", data)
	}
}
