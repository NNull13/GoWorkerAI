package manifest

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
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
		{"workflow names projects in a projectless config", func(c *configDTO) { c.Projects = nil }, CodeUnknownProject},
		{"invalid id", func(c *configDTO) { c.Projects["bad id"] = Project{Root: "/x"} }, CodeInvalidID},
		{"relative project root", func(c *configDTO) { c.Projects["docs"] = Project{Root: "work/docs"} }, CodeInvalidPath},
		{"file system root", func(c *configDTO) { c.Projects["docs"] = Project{Root: "/"} }, CodeInvalidPath},
		{"base branch", func(c *configDTO) { c.Projects["docs"] = Project{Root: "/d", BaseBranch: "bad..name"} }, CodeInvalidValue},
		{"relative executable", func(c *configDTO) { c.Executables = map[string]string{"codex": "bin/codex"} }, CodeInvalidPath},
		{"fake executable", func(c *configDTO) { c.Executables = map[string]string{"fake": "/bin/true"} }, CodeUnknownAdapter},
		{"unknown check format", func(c *configDTO) {
			c.Projects["docs"] = Project{Root: "/d", Check: Command{Argv: []string{"make"}, Format: "unknown"}}
		}, CodeInvalidValue},
		{"check format without argv", func(c *configDTO) {
			c.Projects["docs"] = Project{Root: "/d", Check: Command{Format: workflows.CheckFormatGoTest}}
		}, CodeInvalidValue},
		{"check timeout without argv", func(c *configDTO) { c.Projects["docs"] = Project{Root: "/d", Check: Command{Timeout: "1m"}} }, CodeInvalidValue},
		{"relative check program", func(c *configDTO) {
			c.Projects["docs"] = Project{Root: "/d", Check: Command{Argv: []string{"./check.sh"}}}
		}, CodeInvalidPath},
		{"relative lint program", func(c *configDTO) {
			c.Projects["docs"] = Project{Root: "/d", Check: Command{Argv: []string{"make"}, Lint: &Command{Argv: []string{"bin/lint"}}}}
		}, CodeInvalidPath},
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
		{"model with newline", func(c *configDTO) { editProfile(c, "dev", func(p *Profile) { p.Model = new("gpt\n5") }) }, CodeInvalidValue},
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
			editWorkflow(c, func(w *Workflow) { w.Projects = []string{"docs"} })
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
		{"decimal enum", func(c *configDTO) {
			editInput(c, "dry_run", func(in *Input) { in.Type, in.Enum = InputDecimal, []string{"1.5"} })
		}, CodeInvalidValue},
		{"decimal with max_bytes", func(c *configDTO) {
			editInput(c, "dry_run", func(in *Input) { in.Type, in.MaxBytes = InputDecimal, 4 })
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
	c, err := parse(mustCanonical(t, validConfig()), testAdapters, true)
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
	if c.Approvals.Timeout != "" || c.Rails != nil {
		t.Errorf("approval timeout default was written: %q %+v", c.Approvals.Timeout, c.Rails)
	}
}

func TestCanonicalRoundTrip(t *testing.T) {
	data := mustCanonical(t, validConfig())
	c, err := parse(data, testAdapters, true)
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

func TestDecimalInputManifest(t *testing.T) {
	t.Parallel()
	c := validConfig()
	editInput(&c, "dry_run", func(in *Input) { in.Type = InputDecimal })
	cat, _, err := ParseSnapshot(mustCanonical(t, c), testAdapters)
	if err != nil || cat.Workflows["fix"].Inputs[0].Type != workflows.InputDecimal {
		t.Fatalf("inputs = %+v, %v", cat.Workflows["fix"].Inputs, err)
	}
}

func TestCanonicalCheckLint(t *testing.T) {
	withLint := func(lint Command) configDTO {
		c := validConfig()
		p := c.Projects["backend"]
		p.Check.Lint = &lint
		c.Projects["backend"] = p
		return c
	}
	explicit := mustCanonical(t, withLint(Command{Argv: []string{"golangci-lint", "run"}, Timeout: "5m"}))
	if spelled := mustCanonical(t, withLint(Command{Argv: []string{"golangci-lint", "run"}, Timeout: "300s"})); !bytes.Equal(explicit, spelled) {
		t.Errorf("equivalent lint timeouts differ:\n%s\n%s", explicit, spelled)
	}
	defaulted := mustCanonical(t, withLint(Command{Argv: []string{"golangci-lint", "run"}}))
	if want := `"lint":{"argv":["golangci-lint","run"],"timeout":"10m0s"}`; !bytes.Contains(defaulted, []byte(want)) {
		t.Errorf("canonical form lacks the defaulted lint timeout %s:\n%s", want, defaulted)
	}
	parsed, err := parse(explicit, testAdapters, true)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if again := mustCanonical(t, parsed); !bytes.Equal(again, explicit) {
		t.Errorf("lint canonical form is not stable:\n%s\n%s", explicit, again)
	}
}

func TestCanonicalIgnoresSpelling(t *testing.T) {
	a := validConfig()
	b := validConfig()
	b.Projects["backend"] = Project{Root: "/work/./backend/", Check: Command{Argv: []string{"go", "test", "./..."}, Timeout: "600s"}}
	editProfile(&b, "dev", func(p *Profile) {
		p.Isolation, p.Access, p.Native.MCP, p.Timeout = IsolationNone, AccessReadOnly, []string{}, "1800s"
	})
	a.Approvals.Timeout = "24h"
	b.Rails = &Rails{Approval: &RailsApproval{Timeout: "1440m"}}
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
	parsed, err := parse(data, testAdapters, true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed, c.normalized()) || !bytes.Equal(mustCanonical(t, parsed), data) {
		t.Fatalf("dispatch limits did not round trip: %s", data)
	}
}

func TestProfileLimits(t *testing.T) {
	turnAdapters := append(Adapters{}, testAdapters...)
	for i := range turnAdapters {
		if turnAdapters[i].Name == adapterCodex {
			turnAdapters[i].MaxTurns = true
		}
	}
	for _, tt := range []struct {
		name, field string
		adapters    Adapters
		code, key   string
	}{
		{"turns valid", `"max_turns": 40`, turnAdapters, "", ""},
		{"turns zero", `"max_turns": 0`, turnAdapters, CodeInvalidValue, "max_turns"},
		{"turns too many", `"max_turns": 501`, turnAdapters, CodeInvalidValue, "max_turns"},
		{"turns unsupported", `"max_turns": 40`, testAdapters, CodeUnsupported, "max_turns"},
		{"output valid", `"max_output_bytes": 1048576`, testAdapters, "", ""},
		{"output too small", `"max_output_bytes": 1023`, testAdapters, CodeInvalidValue, "max_output_bytes"},
		{"output too large", `"max_output_bytes": 16777217`, testAdapters, CodeInvalidValue, "max_output_bytes"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, `"adapter": "codex",`, `"adapter": "codex", `+tt.field+`,`, 1)
			cat, _, err := ParseSnapshot([]byte(data), tt.adapters)
			if tt.code == "" {
				p := cat.Profiles["senior-dev"]
				if err != nil || (p.MaxTurns != 40 && p.MaxOutputBytes != 1048576) {
					t.Fatalf("profile = %+v, %v", p, err)
				}
				return
			}
			var problems Errors
			if errors.As(err, &problems) {
				for _, problem := range problems {
					if problem.Path == "profiles.senior-dev."+tt.key && problem.Code == tt.code {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at profiles.senior-dev.%s", err, tt.code, tt.key)
		})
	}
}

func TestContinuationProfileLimits(t *testing.T) {
	supported := continuationAdapters()
	for _, tt := range []struct {
		name, field string
		adapters    Adapters
		want        string
	}{
		{"negative", `"max_continues": -1`, supported, CodeInvalidValue},
		{"above maximum", `"max_continues": 5`, supported, CodeInvalidValue},
		{"unsupported", `"max_continues": 1`, testAdapters, CodeUnsupported},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, `"adapter": "codex",`, `"adapter": "codex", `+tt.field+`,`, 1)
			_, _, err := ParseSnapshot([]byte(data), tt.adapters)
			var problems Errors
			if errors.As(err, &problems) {
				for _, p := range problems {
					if p.Path == "profiles.senior-dev.max_continues" && p.Code == tt.want {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s", err, tt.want)
		})
	}
}

func continuationAdapters() Adapters {
	adapters := append(Adapters{}, testAdapters...)
	for i := range adapters {
		if adapters[i].Name == adapterCodex {
			adapters[i].StepContinuation = true
		}
	}
	return adapters
}

const continuationStatus = `{"name":"status","type":"string","required":true,"max_bytes":10,"enum":["done","incomplete"]}`

func continuationManifest(limit string, fields string) string {
	data := specJSON
	if limit != "" {
		data = strings.Replace(data, `"adapter": "codex",`, `"adapter": "codex", "max_continues": `+limit+",", 1)
	}
	if fields != "" {
		data = strings.Replace(data, `"profile": "senior-dev"`, `"profile": "senior-dev", "output":{"fields":[`+fields+`]}`, 1)
	}
	return data
}

func TestContinuationSnapshotAndAuthority(t *testing.T) {
	var baseline, known string
	for _, tt := range []struct {
		limit string
		want  int
	}{{"", 0}, {"0", 0}, {"1", 1}, {"4", 4}} {
		cat, snapshot, err := ParseSnapshot([]byte(continuationManifest(tt.limit, continuationStatus)), continuationAdapters())
		if err != nil || cat.Profiles["senior-dev"].MaxContinues != tt.want {
			t.Fatalf("limit %q: profile = %+v, err = %v", tt.limit, cat.Profiles["senior-dev"], err)
		}
		hash, ok := authority.Of(cat, "backend", "fix")
		if !ok {
			t.Fatal("missing workflow authority")
		}
		switch tt.limit {
		case "":
			baseline, known = string(snapshot), hash
			if strings.Contains(baseline, "max_continues") {
				t.Fatalf("default limit present in %s", snapshot)
			}
		case "0":
			if string(snapshot) != baseline || hash != known {
				t.Fatal("explicit zero changed snapshot or authority")
			}
		default:
			if !strings.Contains(string(snapshot), "max_continues") || hash == known {
				t.Fatalf("limit %s missing from snapshot or authority", tt.limit)
			}
			known = hash
		}
	}
}

func TestContinuationStepValidation(t *testing.T) {
	for _, tt := range []struct {
		name, limit, fields, workflowFresh, stepFresh, want string
	}{
		{name: "valid", limit: "1", fields: continuationStatus},
		{name: "reversed enum", limit: "1", fields: strings.Replace(continuationStatus, `"done","incomplete"`, `"incomplete","done"`, 1)},
		{name: "disabled", limit: "0", workflowFresh: "true"},
		{name: "missing output", limit: "1", want: "output.fields"},
		{name: "missing status", limit: "1", fields: `{"name":"summary","type":"string","max_bytes":20}`, want: "output.fields"},
		{name: "wrong type", limit: "1", fields: strings.Replace(continuationStatus, "string", "boolean", 1), want: "output.fields"},
		{name: "optional status", limit: "1", fields: strings.Replace(continuationStatus, "true", "false", 1), want: "output.fields"},
		{name: "wrong size", limit: "1", fields: strings.Replace(continuationStatus, "10", "11", 1), want: "output.fields"},
		{name: "missing enum member", limit: "1", fields: strings.Replace(continuationStatus, `,"incomplete"`, "", 1), want: "output.fields"},
		{name: "extra enum member", limit: "1", fields: strings.Replace(continuationStatus, `"incomplete"`, `"incomplete","extra"`, 1), want: "output.fields"},
		{name: "workflow fresh", limit: "1", fields: continuationStatus, workflowFresh: "true", want: "fresh_session"},
		{name: "workflow fresh with step false", limit: "1", fields: continuationStatus, workflowFresh: "true", stepFresh: "false", want: "fresh_session"},
		{name: "step fresh", limit: "1", fields: continuationStatus, workflowFresh: "false", stepFresh: "true", want: "fresh_session"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := continuationManifest(tt.limit, tt.fields)
			if tt.workflowFresh != "" {
				data = strings.Replace(data, `"fix": {`, `"fix": {"fresh_session":`+tt.workflowFresh+",", 1)
			}
			if tt.stepFresh != "" {
				data = strings.Replace(data, `"profile": "senior-dev"`, `"profile": "senior-dev","fresh_session":`+tt.stepFresh, 1)
			}
			_, _, err := ParseSnapshot([]byte(data), continuationAdapters())
			if tt.want == "" && err == nil {
				return
			}
			var problems Errors
			if errors.As(err, &problems) && tt.want != "" {
				for _, p := range problems {
					if p.Code == CodeInvalidValue && p.Path == "workflows.fix.steps[0]."+tt.want {
						return
					}
				}
			}
			t.Fatalf("error = %v, want invalid field %q", err, tt.want)
		})
	}
}

func TestContinuationPromptFromManifest(t *testing.T) {
	const summary = `{"name":"summary","type":"string","required":true,"max_bytes":100}`
	for _, limit := range []string{"0", "1"} {
		cat, _, err := ParseSnapshot([]byte(continuationManifest(limit, continuationStatus+","+summary)), continuationAdapters())
		if err != nil {
			t.Fatal(err)
		}
		step := cat.Workflows["fix"].Steps[0]
		prompt := workflows.Prompt("Implement the requested change.", step, nil, nil, "")
		if got := strings.Contains(prompt, `{"status":"incomplete"}`); got != (limit == "1") {
			t.Fatalf("limit %s: prompt = %s", limit, prompt)
		}
	}
}

func TestMaxRevisions(t *testing.T) {
	for _, tt := range []struct {
		name, field, insertAfter, path, code, message string
	}{
		{"zero", "0", `"id": "review"`, "steps[2]", CodeInvalidValue, "from 1 to 5"},
		{"too many", "6", `"id": "review"`, "steps[2]", CodeInvalidValue, "from 1 to 5"},
		{"fraction", "1.5", `"id": "review"`, "steps[2]", CodeInvalidType, "integer"},
		{"agent step", "1", `"id": "implement"`, "steps[0]", CodeInvalidValue, "only valid on an approval step"},
		{"check step", "1", `"id": "test"`, "steps[1]", CodeInvalidValue, "only valid on an approval step"},
		{"valid", "5", `"id": "review"`, "", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := strings.Replace(specJSON, tt.insertAfter, tt.insertAfter+`, "max_revisions": `+tt.field, 1)
			cat, _, err := ParseSnapshot([]byte(data), testAdapters)
			if tt.code == "" {
				if err != nil || cat.Workflows["fix"].Steps[2].MaxRevisions != 5 {
					t.Fatalf("catalog = %+v, %v", cat, err)
				}
				return
			}
			var problems Errors
			if errors.As(err, &problems) {
				for _, problem := range problems {
					if problem.Path == "workflows.fix."+tt.path+".max_revisions" &&
						problem.Code == tt.code && strings.Contains(problem.Message, tt.message) {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at %s containing %q", err, tt.code, tt.path, tt.message)
		})
	}
}

func TestMaxRevisionsDefaultsToUnset(t *testing.T) {
	cat, _, err := ParseSnapshot([]byte(specJSON), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if step := cat.Workflows["fix"].Steps[2]; step.MaxRevisions != 0 || step.RevisionLimit() != 2 {
		t.Fatalf("approval step = %+v", step)
	}
}

func TestMaxRevisionsYAML(t *testing.T) {
	manifestYAML := strings.Replace(specYAML, "of: [implement, test]}", "of: [implement, test], max_revisions: 3}", 1)
	path := writeFile(t, t.TempDir(), "valid.yaml", manifestYAML)
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Parse(snapshot, testAdapters)
	if err != nil || cat.Workflows["fix"].Steps[2].RevisionLimit() != 3 {
		t.Fatalf("catalog = %+v, %v", cat, err)
	}
}

func TestFreshSessionManifest(t *testing.T) {
	data := strings.Replace(specJSON, `"id": "implement"`, `"id": "implement", "fresh_session": true`, 1)
	data = strings.Replace(data, `"workflows": {"fix": {`, `"workflows": {"fix": {"fresh_session": true,`, 1)
	cat, _, err := ParseSnapshot([]byte(data), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	w := cat.Workflows["fix"]
	if !w.FreshSession || !w.Steps[0].FreshSession {
		t.Fatalf("workflow = %+v", w)
	}
	for _, tt := range []struct{ id, path string }{{"test", "steps[1]"}, {"review", "steps[2]"}} {
		data := strings.Replace(specJSON, `"id": "`+tt.id+`"`, `"id": "`+tt.id+`", "fresh_session": false`, 1)
		_, _, err := ParseSnapshot([]byte(data), testAdapters)
		found := false
		var problems Errors
		if errors.As(err, &problems) {
			for _, p := range problems {
				if p.Path == "workflows.fix."+tt.path+".fresh_session" && p.Code == CodeInvalidValue {
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("%s: %v", tt.id, err)
		}
	}
}

const outputFields = `"output": {"fields": [
	{"name": "verdict", "type": "string", "required": true, "max_bytes": 16, "enum": ["ok", "fail"]},
	{"name": "issues", "type": "integer"}
], "max_bytes": 2048}`

func withOutput(after, output string) string {
	return strings.Replace(specJSON, after, after+`, `+output, 1)
}

func TestOutputValid(t *testing.T) {
	cat, _, err := ParseSnapshot([]byte(withOutput(`"id": "implement"`, outputFields)), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	out := cat.Workflows["fix"].Steps[0].Output
	if out == nil || out.MaxBytes != 2048 || len(out.Fields) != 2 || out.Fields[0].Name != "verdict" ||
		!out.Fields[0].Required || out.Fields[0].MaxBytes != 16 || out.Fields[1].Type != "integer" {
		t.Fatalf("output = %+v", out)
	}
	if other := cat.Workflows["fix"].Steps[1].Output; other != nil {
		t.Fatalf("check step output = %+v", other)
	}
}

func TestOutputYAML(t *testing.T) {
	manifestYAML := strings.Replace(specYAML, "profile: senior-dev}",
		"profile: senior-dev, output: {fields: [{name: verdict, type: string, max_bytes: 8}]}}", 1)
	path := writeFile(t, t.TempDir(), "valid.yaml", manifestYAML)
	snapshot, err := LoadSnapshot(path, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := Parse(snapshot, testAdapters)
	if out := cat.Workflows["fix"].Steps[0].Output; err != nil || out == nil || out.Limit() != 16384 {
		t.Fatalf("output = %+v, %v", out, err)
	}
}

func TestOutputErrors(t *testing.T) {
	for _, tt := range []struct {
		name, after, output, path, code, message string
	}{
		{"bad type", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "float"}]}`,
			"steps[0].output.fields[0].type", CodeInvalidValue, "unknown input type"},
		{"missing type", `"id": "implement"`, `"output": {"fields": [{"name": "a"}]}`,
			"steps[0].output.fields[0].type", CodeRequired, "type is required"},
		{"string without max_bytes", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "string"}]}`,
			"steps[0].output.fields[0].max_bytes", CodeRequired, "max_bytes"},
		{"duplicate field", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}, {"name": "a", "type": "boolean"}]}`,
			"steps[0].output.fields[1].name", CodeInvalidValue, "more than once"},
		{"no fields", `"id": "implement"`, `"output": {}`,
			"steps[0].output.fields", CodeRequired, "at least one field"},
		{"check step", `"id": "test"`, outputFields,
			"steps[1].output", CodeInvalidValue, "only valid on an agent step"},
		{"approval step", `"id": "review"`, outputFields,
			"steps[2].output", CodeInvalidValue, "only valid on an agent step"},
		{"max_bytes over limit", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}], "max_bytes": 65537}`,
			"steps[0].output.max_bytes", CodeTooLarge, "65536"},
		{"negative max_bytes", `"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}], "max_bytes": -1}`,
			"steps[0].output.max_bytes", CodeTooLarge, "65536"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := ParseSnapshot([]byte(withOutput(tt.after, tt.output)), testAdapters)
			var problems Errors
			if errors.As(err, &problems) {
				for _, problem := range problems {
					if problem.Path == "workflows.fix."+tt.path && problem.Code == tt.code &&
						strings.Contains(problem.Message, tt.message) {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at %s containing %q", err, tt.code, tt.path, tt.message)
		})
	}
}

func TestOutputMaxBytesAtLimit(t *testing.T) {
	data := withOutput(`"id": "implement"`, `"output": {"fields": [{"name": "a", "type": "boolean"}], "max_bytes": 65536}`)
	if _, _, err := ParseSnapshot([]byte(data), testAdapters); err != nil {
		t.Fatal(err)
	}
}

func TestStepContextValidation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		step    string
		context string
		code    string
	}{
		{"both sources", "implement", `{"touches":[],"touches_input":"issue"}`, CodeConflict},
		{"unknown input", "implement", `{"touches_input":"unknown"}`, CodeInvalidValue},
		{"empty input name", "implement", `{"touches_input":""}`, CodeInvalidValue},
		{"non-string input", "implement", `{"touches_input":"priority"}`, CodeInvalidValue},
		{"invalid evidence", "implement", `{"evidence":"other"}`, CodeInvalidValue},
		{"empty evidence", "implement", `{"evidence":""}`, CodeInvalidValue},
		{"path is not cleaned", "implement", `{"touches":["src/../README.md"]}`, CodeInvalidPath},
		{"check", "test", `{}`, CodeInvalidValue},
		{"approval", "review", `{}`, CodeInvalidValue},
		{"bad list type", "implement", `{"touches":"src/"}`, CodeInvalidType},
		{"unknown field", "implement", `{"touch":"src/"}`, CodeUnknownField},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := mustCanonical(t, validConfig())
			id := `"id":"` + tt.step + `"`
			data := strings.Replace(string(base), id, id+`,"context":`+tt.context, 1)
			_, _, err := ParseSnapshot([]byte(data), testAdapters)
			requireCode(t, err, tt.code)
		})
	}
}

func TestStepContextSnapshotAndAuthority(t *testing.T) {
	c := validConfig()
	prior, err := Parse(mustCanonical(t, c), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	editWorkflow(&c, func(w *Workflow) {
		w.Steps[0].Context = &StepContext{Touches: []string{"src/", "README.md"}, Evidence: new("references")}
		w.Steps[2].Context = &StepContext{TouchesInput: new("issue")}
	})
	data := mustCanonical(t, c)
	next, roundTrip, err := ParseSnapshot(data, testAdapters)
	if err != nil || !bytes.Equal(data, roundTrip) {
		t.Fatalf("ParseSnapshot = %s, %v, want %s", roundTrip, err, data)
	}
	steps := next.Workflows["fix"].Steps
	if want := (&workflows.StepContext{Touches: []string{"src/", "README.md"}, Evidence: workflows.EvidenceReferences}); !reflect.DeepEqual(steps[0].Context, want) {
		t.Fatalf("literal context = %+v, want %+v", steps[0].Context, want)
	}
	if steps[2].Context.TouchesInput != "issue" {
		t.Fatalf("dynamic context = %+v", steps[2].Context)
	}
	if changes := authority.Changes(prior, next); len(changes) != 0 {
		t.Fatalf("context changed authority: %v", changes)
	}

	n := c.normalized()
	domain, err := n.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	c.Workflows["fix"].Steps[0].Context.Touches[0] = "changed/"
	*c.Workflows["fix"].Steps[0].Context.Evidence = "full"
	*c.Workflows["fix"].Steps[2].Context.TouchesInput = "mode"
	if !bytes.Equal(mustCanonical(t, n), data) {
		t.Fatal("normalized context aliases original context")
	}
	n.Workflows["fix"].Steps[0].Context.Touches[0] = "changed/"
	if got := domain.Workflows["fix"].Steps[0].Context.Touches[0]; got != "src/" {
		t.Fatalf("domain context aliases normalized context: %s", got)
	}
}

func TestCheckFormatSnapshotAndAuthority(t *testing.T) {
	c := validConfig()
	oldData := mustCanonical(t, c)
	prior, err := Parse(oldData, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	project := c.Projects["backend"]
	project.Check.Format = workflows.CheckFormatGoTest
	c.Projects["backend"] = project
	data := mustCanonical(t, c)
	next, roundTrip, err := ParseSnapshot(data, testAdapters)
	if err != nil || !bytes.Equal(data, roundTrip) ||
		!bytes.Contains(data, []byte(`"format":"go_test"`)) || bytes.Contains(oldData, []byte(`"format"`)) ||
		next.Projects["backend"].Check.Format != workflows.CheckFormatGoTest {
		t.Fatalf("check format snapshot = %s, %v", roundTrip, err)
	}
	if changes := authority.Changes(prior, next); !slices.Contains(changes, "project/backend") ||
		!slices.Contains(changes, "workflow/fix/backend") {
		t.Fatalf("check format authority changes = %v", changes)
	}
}

func TestReviseStep(t *testing.T) {
	const twoProfiles = `"profiles": {"reader": {"access": "read_only", "adapter": "codex"},`
	base := strings.Replace(specJSON, `"profiles": {`, twoProfiles, 1)
	base = strings.Replace(base, `{"id": "test", "type": "check"},`,
		`{"id": "test", "type": "check"}, {"type": "agent", "id": "audit", "profile": "reader"},`, 1)
	base = strings.Replace(base, `"of": ["implement", "test"], "id": "review", "type": "approval"`,
		`"of": ["implement", "test"], "id": "review", "type": "approval", "revise": "REVISE"`, 1)
	for _, tt := range []struct {
		name, revise, path, code, message string
	}{
		{"valid", "implement", "", "", ""},
		{"unknown", "nope", "steps[3].revise", CodeUnknownStep, "unknown step"},
		{"check step", "test", "steps[3].revise", CodeInvalidValue, "agent step"},
		{"read only", "audit", "", "", ""},
		{"itself", "review", "steps[3].revise", CodeForwardRef, "before"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cat, _, err := ParseSnapshot([]byte(strings.Replace(base, "REVISE", tt.revise, 1)), testAdapters)
			if tt.code == "" {
				if err != nil || cat.Workflows["fix"].Steps[3].Revise != tt.revise {
					t.Fatalf("catalog = %+v, %v", cat, err)
				}
				return
			}
			var problems Errors
			if errors.As(err, &problems) {
				for _, p := range problems {
					if p.Path == "workflows.fix."+tt.path && p.Code == tt.code && strings.Contains(p.Message, tt.message) {
						return
					}
				}
			}
			t.Fatalf("error = %v, want %s at %s containing %q", err, tt.code, tt.path, tt.message)
		})
	}
	data := strings.Replace(specJSON, `"id": "implement"`, `"id": "implement", "revise": "implement"`, 1)
	_, _, err := ParseSnapshot([]byte(data), testAdapters)
	if err == nil || !strings.Contains(err.Error(), "only valid on an approval step") {
		t.Fatalf("revise on an agent step: %v", err)
	}
}

func TestAllowEmptyIsAgentOnly(t *testing.T) {
	data := strings.Replace(specJSON, `"profile": "senior-dev"`, `"profile": "senior-dev","allow_empty":true`, 1)
	cat, err := Parse([]byte(data), testAdapters)
	if err != nil {
		t.Fatalf("allow_empty on an agent step: %v", err)
	}
	if !cat.Workflows["fix"].Steps[0].AllowEmpty {
		t.Error("allow_empty did not reach the workflow step")
	}
	var bad Step
	bad.Type, bad.AllowEmpty = StepApproval, new(true)
	var errs Errors
	configDTO{}.validateStep(&errs, Workflow{}, 0, flatStep{Step: bad, path: "step"}, map[string]int{"": 0}, ways{})
	found := false
	for _, e := range errs {
		found = found || e.Path == "step.allow_empty"
	}
	if !found {
		t.Errorf("approval step with allow_empty: errors = %v", errs)
	}
}

func TestModelListValidation(t *testing.T) {
	for _, tt := range []struct {
		name     string
		model    *string
		models   []string
		strategy string
		code     string
	}{
		{name: "single named model", models: []string{"a"}},
		{name: "fallback", models: []string{"a", "b"}},
		{name: "rotate", models: []string{"a", "b", "c", "d"}, strategy: "rotate"},
		{name: "both fields", model: new("a"), models: []string{"a", "b"}, code: CodeConflict},
		{name: "empty scalar with list", model: new(""), models: []string{"a"}, code: CodeConflict},
		{name: "empty list", models: []string{}, code: CodeInvalidValue},
		{name: "empty model", models: []string{"a", ""}, code: CodeInvalidValue},
		{name: "duplicate", models: []string{"a", "a"}, code: CodeConflict},
		{name: "five models", models: []string{"a", "b", "c", "d", "e"}, code: CodeTooLarge},
		{name: "long model", models: []string{strings.Repeat("a", MaxModelBytes+1)}, code: CodeTooLarge},
		{name: "invalid text", models: []string{"a\nb"}, code: CodeInvalidValue},
		{name: "adapter syntax", models: []string{"-a"}, code: CodeInvalidValue},
		{name: "unknown strategy", models: []string{"a", "b"}, strategy: "other", code: CodeInvalidValue},
		{name: "strategy on singleton", models: []string{"a"}, strategy: "fallback", code: CodeInvalidValue},
		{name: "strategy on scalar", model: new("a"), strategy: "rotate", code: CodeInvalidValue},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			editProfile(&cfg, "dev", func(p *Profile) {
				p.Model, p.Models, p.ModelStrategy = tt.model, tt.models, tt.strategy
			})
			adapters := slices.Clone(testAdapters)
			for i := range adapters {
				adapters[i].ValidModel = func(model string) bool { return !strings.HasPrefix(model, "-") }
			}
			_, err := cfg.Canonical(adapters)
			if tt.code != "" {
				requireCode(t, err, tt.code)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAlternatesValidation(t *testing.T) {
	adapters := slices.Clone(testAdapters)
	other := adapters[0]
	other.Name = "other"
	other.ValidModel = func(model string) bool { return !strings.HasPrefix(model, "-") }
	limited := other
	limited.Name, limited.StepContinuation = "limited", false
	adapters = append(adapters, other, limited)
	on := func(names ...string) []Alternate {
		var list []Alternate
		for _, name := range names {
			adapter, model, _ := strings.Cut(name, "/")
			list = append(list, Alternate{Adapter: adapter, Model: model})
		}
		return list
	}
	for _, tt := range []struct {
		name       string
		alternates []Alternate
		strategy   string
		edit       func(*Profile)
		code       string
	}{
		{name: "by priority", alternates: on("other")},
		{name: "by turns", alternates: on("other/sonnet", "other/opus"), strategy: "rotate"},
		{name: "empty list", alternates: []Alternate{}, code: CodeInvalidValue},
		{name: "too many", alternates: on("other/a", "other/b", "other/c", "other/d"), code: CodeTooLarge},
		{name: "without an adapter", alternates: on(""), code: CodeRequired},
		{name: "unknown adapter", alternates: on("nobody"), code: CodeUnknownAdapter},
		{name: "same choice twice", alternates: on("other/a", "other/a"), code: CodeConflict},
		{name: "refused model", alternates: on("other/-a"), code: CodeInvalidValue},
		{name: "with a list of models", alternates: on("other"), edit: func(p *Profile) { p.Model, p.Models = nil, []string{"a", "b"} }, code: CodeConflict},
		{name: "one that cannot do what the profile asks", alternates: on("limited"), edit: func(p *Profile) { p.MaxContinues = new(1) }, code: CodeUnsupported},
		{name: "unknown strategy", alternates: on("other"), strategy: "random", code: CodeInvalidValue},
		{name: "strategy alone", strategy: "rotate", code: CodeInvalidValue},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validConfig()
			editProfile(&cfg, "dev", func(p *Profile) {
				p.Alternates, p.AdapterStrategy = tt.alternates, tt.strategy
				if tt.edit != nil {
					tt.edit(p)
				}
			})
			data, err := cfg.Canonical(adapters)
			if tt.code != "" {
				requireCode(t, err, tt.code)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := Parse(data, adapters)
			if err != nil {
				t.Fatal(err)
			}
			if got := catalog.Profiles["dev"].Choices(); len(got) != 1+len(tt.alternates) || got[1].Adapter != "other" || got[1].Model != tt.alternates[0].Model {
				t.Fatalf("choices = %+v", got)
			}
		})
	}
}

func TestProfileEffort(t *testing.T) {
	before, err := Parse(mustCanonical(t, validConfig()), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	for _, effort := range append([]string{"", "ultra", "High"}, workflows.Efforts...) {
		t.Run(effort, func(t *testing.T) {
			cfg := validConfig()
			editProfile(&cfg, "dev", func(p *Profile) { p.Effort = effort })
			data, err := cfg.Canonical(testAdapters)
			if effort != "" && !slices.Contains(workflows.Efforts, effort) {
				requireCode(t, err, CodeInvalidValue)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			after, err := Parse(data, testAdapters)
			if err != nil || after.Profiles["dev"].Effort != effort {
				t.Fatalf("effort = %q, %v, want %q", after.Profiles["dev"].Effort, err, effort)
			}
			if changes := authority.Changes(before, after); len(changes) != 0 {
				t.Fatalf("effort changed the authority: %v", changes)
			}
		})
	}
}

func TestModelListKeepsWorkflowAuthority(t *testing.T) {
	cfg := validConfig()
	editProfile(&cfg, "dev", func(p *Profile) { p.Model = new("a") })
	scalar, err := Parse(mustCanonical(t, cfg), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	editProfile(&cfg, "dev", func(p *Profile) {
		p.Model = nil
		p.Models = []string{"a", "b"}
	})
	multi, err := Parse(mustCanonical(t, cfg), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	a, ok := authority.Of(scalar, "backend", "fix")
	b, found := authority.Of(multi, "backend", "fix")
	if !ok || !found || a != b {
		t.Fatalf("authority for scalar = %q, list = %q", a, b)
	}
	p := multi.Profiles["dev"]
	if p.Model != "a" || p.ModelStrategy != workflows.ModelFallback || !slices.Equal(p.Models, []string{"a", "b"}) {
		t.Fatalf("runtime profile = %+v", p)
	}
}

func TestCanonicalCheckMaxParallel(t *testing.T) {
	number := func(n int) *int { return &n }
	with := func(limit *int) []byte {
		c := validConfig()
		p := c.Projects["backend"]
		p.MaxParallel = number(3)
		p.Check.MaxParallel = limit
		c.Projects["backend"] = p
		return mustCanonical(t, c)
	}
	omitted := with(nil)
	if bytes.Contains(omitted, []byte(`"check":{"argv":["go","test","./..."],"timeout":"10m0s","max_parallel"`)) {
		t.Errorf("omitted check.max_parallel appears in the canonical form:\n%s", omitted)
	}
	explicit := with(number(2))
	if want := `"check":{"argv":["go","test","./..."],"timeout":"10m0s","max_parallel":2}`; !bytes.Contains(explicit, []byte(want)) {
		t.Errorf("canonical form lacks %s:\n%s", want, explicit)
	}
	if bytes.Equal(omitted, explicit) {
		t.Error("an explicit limit does not change the canonical form")
	}
	parsed, err := parse(explicit, testAdapters, true)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if again := mustCanonical(t, parsed); !bytes.Equal(again, explicit) {
		t.Errorf("canonical form is not stable:\n%s\n%s", explicit, again)
	}
}

func TestVersionOnlyManifest(t *testing.T) {
	t.Parallel()
	data := []byte(`{"apiVersion":"goworker/v1"}`)
	cat, canonical, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Projects)+len(cat.Profiles)+len(cat.Team)+len(cat.Workflows) != 0 {
		t.Fatalf("version-only catalog contains entries: %+v", cat)
	}
	if _, err := Parse(canonical, testAdapters); err != nil {
		t.Fatalf("reload version-only catalog: %v", err)
	}
	if warnings := Warnings(cat); len(warnings) != 0 {
		t.Fatalf("version-only warnings = %v", warnings)
	}
	_, _, err = ParseSnapshot([]byte(`{}`), testAdapters)
	requireManifestProblem(t, err, "apiVersion", CodeRequired, "")
}
