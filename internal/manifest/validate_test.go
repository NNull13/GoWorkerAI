package manifest

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func TestValidateDispatchLimits(t *testing.T) {
	for _, limit := range []int{-1, 0, 65} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			c := validConfig()
			c.MaxSlots = &limit
			var e *Error
			if err := c.Validate(testAdapters); !errors.As(err, &e) || e.Code != CodeInvalidValue || e.Path != "max_slots" {
				t.Fatalf("max_slots error = %v", err)
			}
			c.MaxSlots = nil
			p := c.Projects["backend"]
			p.MaxParallel = &limit
			c.Projects["backend"] = p
			if err := c.Validate(testAdapters); !errors.As(err, &e) || e.Code != CodeInvalidValue || e.Path != "projects.backend.max_parallel" {
				t.Fatalf("max_parallel error = %v", err)
			}
		})
	}
}

func TestValidateImplicitCheck(t *testing.T) {
	for _, tc := range []struct {
		name, field, code, message string
		edit                       func(*Workflow)
	}{
		{"valid", "", "", "", func(*Workflow) {}},
		{"read-only profile", "steps[0].check", CodeInvalidValue, "access", func(w *Workflow) {
			w.Steps[0].Profile = "fake"
		}},
		{"missing project command", "steps[0].check", CodeRequired, `project "docs" has no check command`, func(w *Workflow) {
			w.Projects = append(w.Projects, "docs")
		}},
		{"next explicit check", "steps[0].check", CodeConflict, "explicit check", func(w *Workflow) {
			w.Steps[1] = Step{ID: "summarize", Type: StepCheck}
		}},
		{"overlong id", "steps[0].check", CodeInvalidID, "must match", func(w *Workflow) {
			w.Steps[0].ID = strings.Repeat("x", 59)
			w.Steps[2].Of[0] = w.Steps[0].ID
		}},
		{"id collision", "steps[0].check", CodeDuplicateStep, `"implement.check"`, func(w *Workflow) {
			w.Steps[1].ID = "implement.check"
		}},
		{"approval check", "steps[2].check", CodeInvalidValue, "not allowed", func(w *Workflow) {
			w.Steps[2].Check = new(true)
		}},
		{"false with retries", "steps[0].max_fix_attempts", CodeInvalidValue, "max_fix_attempts", func(w *Workflow) {
			w.Steps[0].Check = new(false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			editProfile(&c, "dev", func(p *Profile) { p.Access = AccessEditAndRun })
			editWorkflow(&c, func(w *Workflow) {
				w.Steps = slices.Delete(w.Steps, 1, 2)
				w.Steps[0].Check = new(true)
				w.Steps[0].MaxFixAttempts = new(2)
				w.Steps[1].From = nil
				w.Steps[2].Of = []string{"implement"}
				tc.edit(w)
			})
			err := c.Validate(testAdapters)
			if tc.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireManifestProblem(t, err, "workflows.fix."+tc.field, tc.code, tc.message)
		})
	}
}

func requireManifestProblem(t *testing.T, err error, path, code, message string) {
	t.Helper()
	var problems Errors
	if errors.As(err, &problems) {
		for _, problem := range problems {
			if problem.Path == path && problem.Code == code && strings.Contains(problem.Message, message) {
				return
			}
		}
	}
	t.Fatalf("error = %v, want %s at %s containing %q", err, code, path, message)
}

const teamRoleManifest = `{
  "apiVersion":"goworker/v1",
  "projects":{"app":{"root":"/work/app","check":{"argv":["go","test","./..."]}}},
  "tools":[{"name":"task.submit","kind":"hub","workflows":["fix"]}],
  "profiles":{
    "coord":{"adapter":"fake","tools":["task.submit"]},
    "codex-edit":{"adapter":"codex","access":"edit_and_run"},
    "fake-edit":{"adapter":"fake","access":"edit"},
    "codex-read":{"adapter":"codex"},
    "fake-read":{"adapter":"fake"}
  },
  "team":{
    "pilot":{"profile":"coord","role":"coordinator","description":"Queues work."},
    "ada":{"profile":"codex-edit","role":"editor","description":"Edits."},
    "grace":{"profile":"fake-edit","role":"editor","description":"Edits."},
    "lin":{"profile":"codex-read","role":"reviewer","description":"Reviews."},
    "sam":{"profile":"fake-read","role":"reviewer","description":"Reviews."}
  },
  "workflows":{"fix":{"projects":["app"],"steps":[
    {"id":"implement","type":"agent","role":"editor","check":true,"max_fix_attempts":2},
    {"id":"audit","type":"agent","role":"reviewer","cross_provider":true},
    {"id":"gate","type":"approval","of":["implement","audit"],"revise":"implement"}
  ]}}
}`

func TestValidateRoleSteps(t *testing.T) {
	for _, tc := range []struct {
		name, old, new, path, code, message string
	}{
		{"valid", "", "", "", "", ""},
		{"unknown role", `"role":"editor","check"`, `"role":"missing","check"`, "workflows.fix.steps[0].role", CodeInvalidValue, "unknown team role"},
		{"both profile and role", `"role":"editor","check"`, `"role":"editor","profile":"codex-edit","check"`, "workflows.fix.steps[0].role", CodeConflict, "mutually exclusive"},
		{"neither profile nor role", `,"role":"editor","check":true,"max_fix_attempts":2`, "", "workflows.fix.steps[0].profile", CodeRequired, "exactly one"},
		{"role on approval", `"type":"approval"`, `"type":"approval","role":"editor"`, "workflows.fix.steps[2].role", CodeInvalidValue, "not allowed"},
		{"cross-provider on approval", `"type":"approval"`, `"type":"approval","cross_provider":false`, "workflows.fix.steps[2].cross_provider", CodeInvalidValue, "not allowed"},
		{"cross-provider without role", `"type":"agent","role":"reviewer"`, `"type":"agent","profile":"codex-read"`, "workflows.fix.steps[1].cross_provider", CodeInvalidValue, "requires a role"},
		{"no earlier editor", `"role":"editor","check":true,"max_fix_attempts":2`, `"profile":"fake-read"`, "workflows.fix.steps[1].cross_provider", CodeInvalidValue, "earlier edit-capable"},
		{"one editor has no reviewer", `"profile":"fake-read","role":"reviewer"`, `"profile":"codex-read","role":"reviewer"`, "workflows.fix.steps[1].cross_provider", CodeInvalidValue, `no cross-provider reviewer for member "ada"`},
		{"check requires every member to edit", `"profile":"fake-edit","role":"editor"`, `"profile":"fake-read","role":"editor"`, "workflows.fix.steps[0].check", CodeInvalidValue, `member "grace"`},
		{"revise requires every member to edit", `"profile":"fake-edit","role":"editor"`, `"profile":"fake-read","role":"editor"`, "workflows.fix.steps[2].revise", CodeInvalidValue, `member "grace"`},
		{"nested submit grant via role", `"profile":"fake-edit","role":"editor"`, `"profile":"coord","role":"editor"`, "tools[0].workflows[0]", CodeConflict, `profile "coord"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Replace(teamRoleManifest, tc.old, tc.new, 1)
			cat, _, err := ParseSnapshot([]byte(data), testAdapters)
			if tc.code != "" {
				requireManifestProblem(t, err, tc.path, tc.code, tc.message)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			steps := cat.Workflows["fix"].Steps
			if len(steps) != 4 || steps[0].Role != "editor" || steps[0].Profile != "" ||
				steps[2].Role != "reviewer" || !steps[2].CrossProvider || steps[3].Revise != "implement" {
				t.Fatalf("steps = %+v", steps)
			}
		})
	}
}

func TestValidateCrossProviderFromFixedProfile(t *testing.T) {
	data := strings.Replace(teamRoleManifest, `"type":"agent","role":"editor"`, `"type":"agent","profile":"codex-edit"`, 1)
	if _, err := Parse([]byte(data), testAdapters); err != nil {
		t.Fatal(err)
	}
	data = strings.Replace(data, `"profile":"fake-read","role":"reviewer"`, `"profile":"codex-read","role":"reviewer"`, 1)
	_, err := Parse([]byte(data), testAdapters)
	requireManifestProblem(t, err, "workflows.fix.steps[1].cross_provider", CodeInvalidValue, `no cross-provider reviewer for profile "codex-edit"`)
}

func TestValidateCheckLint(t *testing.T) {
	lint := func(cmd Command) Command {
		return Command{Argv: []string{"go", "test", "./..."}, Lint: &cmd}
	}
	tests := []struct {
		name     string
		check    Command
		wantPath string
	}{
		{"valid", lint(Command{Argv: []string{"golangci-lint", "run"}, Timeout: "5m"}), ""},
		{"default timeout", lint(Command{Argv: []string{"golangci-lint", "run"}}), ""},
		{"missing argv", lint(Command{Timeout: "5m"}), "projects.backend.check.lint.argv"},
		{"bad timeout", lint(Command{Argv: []string{"golangci-lint"}, Timeout: "soon"}), "projects.backend.check.lint.timeout"},
		{"format", lint(Command{Argv: []string{"golangci-lint"}, Format: workflows.CheckFormatGoTest}), "projects.backend.check.lint"},
		{"nested lint", lint(Command{Argv: []string{"golangci-lint"}, Lint: &Command{Argv: []string{"vet"}}}), "projects.backend.check.lint"},
		{"timeout without argv", lint(Command{Timeout: "5m"}), "projects.backend.check.lint.argv"},
		{"without check argv", Command{Lint: &Command{Argv: []string{"golangci-lint"}}}, "projects.backend.check.lint"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			p := c.Projects["backend"]
			p.Check = tt.check
			c.Projects["backend"] = p
			err := c.Validate(testAdapters)
			var e *Error
			switch {
			case tt.wantPath == "" && err != nil:
				t.Fatalf("Validate = %v", err)
			case tt.wantPath != "" && (!errors.As(err, &e) || e.Path != tt.wantPath):
				t.Fatalf("Validate = %v, want an error at %s", err, tt.wantPath)
			}
		})
	}
}

func TestValidateCheckMaxParallel(t *testing.T) {
	number := func(n int) *int { return &n }
	tests := []struct {
		name     string
		project  *int
		check    Command
		wantPath string
	}{
		{"omitted", nil, Command{Argv: []string{"go", "test"}}, ""},
		{"one", nil, Command{Argv: []string{"go", "test"}, MaxParallel: number(1)}, ""},
		{"within the project limit", number(3), Command{Argv: []string{"go", "test"}, MaxParallel: number(3)}, ""},
		{"above the project limit", number(2), Command{Argv: []string{"go", "test"}, MaxParallel: number(3)}, "projects.backend.check.max_parallel"},
		{"above the default project limit", nil, Command{Argv: []string{"go", "test"}, MaxParallel: number(2)}, "projects.backend.check.max_parallel"},
		{"zero", number(2), Command{Argv: []string{"go", "test"}, MaxParallel: number(0)}, "projects.backend.check.max_parallel"},
		{"negative", number(2), Command{Argv: []string{"go", "test"}, MaxParallel: number(-1)}, "projects.backend.check.max_parallel"},
		{"without argv", number(2), Command{MaxParallel: number(1)}, "projects.backend.check.max_parallel"},
		{"on lint", number(2), Command{Argv: []string{"go", "test"}, Lint: &Command{Argv: []string{"golangci-lint"}, MaxParallel: number(1)}}, "projects.backend.check.lint"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			p := c.Projects["backend"]
			p.MaxParallel = tt.project
			p.Check = tt.check
			c.Projects["backend"] = p
			err := c.Validate(testAdapters)
			var e *Error
			switch {
			case tt.wantPath == "" && err != nil:
				t.Fatalf("Validate = %v", err)
			case tt.wantPath != "" && (!errors.As(err, &e) || e.Path != tt.wantPath):
				t.Fatalf("Validate = %v, want an error at %s", err, tt.wantPath)
			}
		})
	}
}
