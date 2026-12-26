package manifest

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows/authority"
)

const railsManifest = `apiVersion: goworker/v1
projects:
  backend:
    root: /work/backend
    rails:
      paths: {deny: ["internal/storage/**"]}
      diff: {max_lines: 600}
profiles:
  dev: {adapter: fake, access: edit}
workflows:
  fix:
    projects: [backend]
    rails:
      approval: {policy: always}
      commands: {deny: ["git push*"]}
    steps:
      - {id: implement, type: agent, profile: dev}
      - {id: review, type: approval, of: [implement]}
rails:
  approval: {policy: by_risk, timeout: 72h}
  git:
    protected_branches: [master]
    integrate: {into: [develop], method: squash}
    push: deny
    force_push: deny
  paths: {deny: [".env*"], require_approval: [go.mod]}
  diff: {max_lines: 3000, require_approval_over_lines: 300, max_deleted_files: 10}
  secrets: {patterns: [builtin, "AKIA[0-9A-Z]{16}"]}
  ceilings: {access: edit_and_run, network: false, effects: deny}
  budgets: {tokens_per_day: 8000000, tasks_per_day: 40, children_per_objective: 20, wakes_per_objective: 12}
  criteria: Ask a human for schema changes.
`

func TestLoadRails(t *testing.T) {
	cat, err := Load(writeFile(t, t.TempDir(), "goworker.yaml", railsManifest), testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	r := workflows.EffectiveRails(cat, "backend", "fix")
	if r.Approval.Policy != workflows.ApprovalAlways || r.Approval.Timeout != 72*time.Hour {
		t.Errorf("approval = %+v", r.Approval)
	}
	if !slices.Equal(r.Paths.Deny, []string{".github/workflows/**", ".env*", "**/*.pem", "internal/storage/**"}) || r.Diff.MaxLines != 600 || r.Diff.RequireApprovalOverLines != 300 {
		t.Errorf("paths %+v diff %+v", r.Paths, r.Diff)
	}
	in := r.Git.Integrate
	if in == nil || !slices.Equal(in.Into, []string{"develop"}) || in.Method != workflows.IntegrateSquash || !in.RequireCheck ||
		!slices.Equal(r.Git.ProtectedBranches, []string{"main", "master"}) || r.Git.Push != workflows.RailDeny {
		t.Errorf("git = %+v %+v", r.Git, in)
	}
	if r.Ceilings.Access != AccessEditAndRun || r.Ceilings.Network == nil || *r.Ceilings.Network || r.Ceilings.Effects != workflows.RailDeny {
		t.Errorf("ceilings = %+v", r.Ceilings)
	}
	if !slices.Equal(r.Commands.Deny, []string{"git push*"}) || r.Budgets.WakesPerObjective != 12 || r.Criteria == "" {
		t.Errorf("rails = %+v", r)
	}
}

func TestApprovalsTimeoutIsRailsAlias(t *testing.T) {
	alias := validConfig()
	alias.Approvals.Timeout = "90m"
	rails := validConfig()
	rails.Rails = &Rails{Approval: &RailsApproval{Timeout: "1h30m"}}
	a, b := mustCanonical(t, alias), mustCanonical(t, rails)
	if string(a) != string(b) || !strings.Contains(string(a), `"rails":{"approval":{"timeout":"1h30m0s"}}`) || strings.Contains(string(a), `"approvals"`) {
		t.Fatalf("canonical alias:\n%s\n%s", a, b)
	}
	cat, err := Parse(a, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	if got := workflows.EffectiveRails(cat, "backend", "fix").Approval.Timeout; got != 90*time.Minute {
		t.Fatalf("timeout = %s", got)
	}

	both := validConfig()
	both.Approvals.Timeout = "1h"
	both.Rails = &Rails{Approval: &RailsApproval{Timeout: "2h"}}
	requireCodeAt(t, both.Validate(testAdapters), CodeConflict, "approvals.timeout")

	for _, timeout := range []string{"soon", "721h", "500ms"} {
		bad := validConfig()
		bad.Approvals.Timeout = timeout
		requireCodeAt(t, bad.Validate(testAdapters), CodeInvalidDuration, "approvals.timeout")
	}
}

func TestRailsDecodeErrors(t *testing.T) {
	for name, tt := range map[string]struct{ yaml, code, path string }{
		"unknown field":           {"rails: {paths: {allow: [x]}}", CodeUnknownField, "rails.paths.allow"},
		"wrong type":              {"rails: {diff: {max_lines: many}}", CodeInvalidType, "rails.diff.max_lines"},
		"inherit_defaults type":   {"rails: {inherit_defaults: nope}", CodeInvalidType, "rails.inherit_defaults"},
		"list not string":         {"rails: {git: {protected_branches: master}}", CodeInvalidType, "rails.git.protected_branches"},
		"unknown integrate field": {"rails: {git: {integrate: {into: [develop], fast_forward: true}}}", CodeUnknownField, "rails.git.integrate.fast_forward"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decode([]byte(tt.yaml), formatYAML)
			requireCodeAt(t, err, tt.code, tt.path)
		})
	}
}

func TestRailsValidationErrors(t *testing.T) {
	top := func(r Rails) func(*configDTO) { return func(c *configDTO) { c.Rails = &r } }
	tests := []struct {
		name   string
		mutate func(*configDTO)
		code   string
		path   string
	}{
		{"policy", top(Rails{Approval: &RailsApproval{Policy: "sometimes"}}), CodeInvalidValue, "rails.approval.policy"},
		{"timeout", top(Rails{Approval: &RailsApproval{Timeout: "721h"}}), CodeInvalidDuration, "rails.approval.timeout"},
		{"malformed timeout", top(Rails{Approval: &RailsApproval{Timeout: "soon"}}), CodeInvalidDuration, "rails.approval.timeout"},
		{"branch", top(Rails{Git: &RailsGit{ProtectedBranches: []string{"bad..name"}}}), CodeInvalidValue, "rails.git.protected_branches[0]"},
		{"branch empty component", top(Rails{Git: &RailsGit{ProtectedBranches: []string{"a//b"}}}), CodeInvalidValue, "rails.git.protected_branches[0]"},
		{"branch dot component", top(Rails{Git: &RailsGit{ProtectedBranches: []string{"a/.b"}}}), CodeInvalidValue, "rails.git.protected_branches[0]"},
		{"branch lock component", top(Rails{Git: &RailsGit{ProtectedBranches: []string{"a.lock/b"}}}), CodeInvalidValue, "rails.git.protected_branches[0]"},
		{"branch trailing dot", top(Rails{Git: &RailsGit{ProtectedBranches: []string{"release."}}}), CodeInvalidValue, "rails.git.protected_branches[0]"},
		{"integrate branch", top(Rails{Git: &RailsGit{Integrate: &RailsIntegrate{Into: []string{"dev/"}}}}), CodeInvalidValue, "rails.git.integrate.into[0]"},
		{"duplicate branch", top(Rails{Git: &RailsGit{ProtectedBranches: []string{"master", "master"}}}), CodeInvalidValue, "rails.git.protected_branches[1]"},
		{"push", top(Rails{Git: &RailsGit{Push: "maybe"}}), CodeInvalidValue, "rails.git.push"},
		{"force push", top(Rails{Git: &RailsGit{ForcePush: "yes"}}), CodeInvalidValue, "rails.git.force_push"},
		{"integrate into", top(Rails{Git: &RailsGit{Integrate: &RailsIntegrate{}}}), CodeRequired, "rails.git.integrate.into"},
		{"integrate method", top(Rails{Git: &RailsGit{Integrate: &RailsIntegrate{Into: []string{"develop"}, Method: "rebase"}}}), CodeInvalidValue, "rails.git.integrate.method"},
		{"absolute path", top(Rails{Paths: &RailsPaths{Deny: []string{"/etc/**"}}}), CodeInvalidPath, "rails.paths.deny[0]"},
		{"parent path", top(Rails{Paths: &RailsPaths{RequireApproval: []string{"../x"}}}), CodeInvalidPath, "rails.paths.require_approval[0]"},
		{"bad glob", top(Rails{Paths: &RailsPaths{Deny: []string{"a/[b"}}}), CodeInvalidPath, "rails.paths.deny[0]"},
		{"empty path", top(Rails{Paths: &RailsPaths{Deny: []string{""}}}), CodeInvalidValue, "rails.paths.deny[0]"},
		{"diff limit", top(Rails{Diff: &RailsDiff{MaxLines: new(0)}}), CodeInvalidValue, "rails.diff.max_lines"},
		{"secret regexp", top(Rails{Secrets: &RailsSecrets{Patterns: []string{"("}}}), CodeInvalidValue, "rails.secrets.patterns[0]"},
		{"ceiling access", top(Rails{Ceilings: &RailsCeilings{Access: "root"}}), CodeInvalidValue, "rails.ceilings.access"},
		{"ceiling effects", top(Rails{Ceilings: &RailsCeilings{Effects: "some"}}), CodeInvalidValue, "rails.ceilings.effects"},
		{"command", top(Rails{Commands: &RailsCommands{Deny: []string{" git"}}}), CodeInvalidValue, "rails.commands.deny[0]"},
		{"wakes", top(Rails{Budgets: &RailsBudgets{WakesPerObjective: new(51)}}), CodeInvalidValue, "rails.budgets.wakes_per_objective"},
		{"tasks", top(Rails{Budgets: &RailsBudgets{TasksPerDay: new(-1)}}), CodeInvalidValue, "rails.budgets.tasks_per_day"},
		{"criteria", top(Rails{Criteria: strings.Repeat("x", MaxCriteriaBytes+1)}), CodeTooLarge, "rails.criteria"},
		{"project level", func(c *configDTO) {
			p := c.Projects["backend"]
			p.Rails = &Rails{Diff: &RailsDiff{MaxDeletedFiles: new(0)}}
			c.Projects["backend"] = p
		}, CodeInvalidValue, "projects.backend.rails.diff.max_deleted_files"},
		{"workflow level", func(c *configDTO) {
			editWorkflow(c, func(w *Workflow) { w.Rails = &Rails{Approval: &RailsApproval{Policy: "auto"}} })
		}, CodeInvalidValue, "workflows.fix.rails.approval.policy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.mutate(&c)
			requireCodeAt(t, c.Validate(testAdapters), tt.code, tt.path)
		})
	}
}

// A path pattern that matches no file stops a publication, while a revision
// that already has one stays readable.
func TestRailPathsThatMatchNothing(t *testing.T) {
	for _, tt := range []struct{ pattern, want string }{
		{"./secrets/**", "secrets/**"},
		{"secrets/", "secrets/**"},
		{"./secrets/", "secrets/**"},
		{"a//b.go", "a/b.go"},
		{"a/./b.go", "a/b.go"},
		{"./", "**"},
		{"secrets/**", ""},
		{"**/*.pem", ""},
		{".env*", ""},
		{".github/workflows/**", ""},
	} {
		t.Run(tt.pattern, func(t *testing.T) {
			rails := `"rails":{"paths":{"require_approval":["` + tt.pattern + `"]}}`
			for at, data := range map[string]string{
				"rails":             `{"apiVersion":"goworker/v1",` + rails + `,"projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake"}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}}}`,
				"projects.p.rails":  `{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo",` + rails + `}},"profiles":{"p":{"adapter":"fake"}},"workflows":{"w":{"projects":["p"],"steps":[{"id":"a","type":"agent","profile":"p"}]}}}`,
				"workflows.w.rails": `{"apiVersion":"goworker/v1","projects":{"p":{"root":"/tmp/repo"}},"profiles":{"p":{"adapter":"fake"}},"workflows":{"w":{"projects":["p"],` + rails + `,"steps":[{"id":"a","type":"agent","profile":"p"}]}}}`,
			} {
				_, _, err := ParseSnapshot([]byte(data), testAdapters)
				if tt.want == "" {
					if err != nil {
						t.Errorf("publish in %s: %v", at, err)
					}
					continue
				}
				requireCodeAt(t, err, CodeInvalidPath, at+".paths.require_approval[0]")
				if !strings.Contains(err.Error(), `write "`+tt.want+`"`) {
					t.Errorf("publish in %s: %v, want the pattern %q", at, err, tt.want)
				}
				if _, err := Parse([]byte(data), testAdapters); err != nil {
					t.Errorf("stored revision with it in %s: %v", at, err)
				}
			}
		})
	}
}

func TestRailsCeilingsAtPublish(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*configDTO)
		path   string
		text   string
	}{
		{"access above ceiling", func(c *configDTO) {
			editProfile(c, "fake", func(p *Profile) { p.Access = AccessEdit })
			editWorkflow(c, func(w *Workflow) { w.Rails = &Rails{Ceilings: &RailsCeilings{Access: AccessReadOnly}} })
		}, "workflows.fix.steps[2]", `access "edit" above the rails ceiling "read_only"`},
		{"network forbidden by project", func(c *configDTO) {
			editProfile(c, "dev", func(p *Profile) { p.Access, p.Network = AccessEditAndRun, true })
			p := c.Projects["backend"]
			p.Rails = &Rails{Ceilings: &RailsCeilings{Network: new(false)}}
			c.Projects["backend"] = p
		}, "workflows.fix.steps[0]", "uses the network"},
		{"effect tool", func(c *configDTO) {
			c.Tools = []Tool{{Name: "run", Kind: "script", Argv: []string{"/bin/echo"}, InputSchema: map[string]any{"type": "object"}, Effect: new(true)}}
			editProfile(c, "dev", func(p *Profile) { p.Tools = []string{"run"} })
			c.Rails = &Rails{Ceilings: &RailsCeilings{Effects: workflows.RailDeny}}
		}, "workflows.fix.steps[0]", `granted "run", which acts outside`},
		{"integrate into protected", func(c *configDTO) {
			c.Rails = &Rails{Git: &RailsGit{Integrate: &RailsIntegrate{Into: []string{"master"}}}}
		}, "workflows.fix.rails", `protected branch "master"`},
		{"integrate into a built-in protected branch", func(c *configDTO) {
			c.Rails = &Rails{Git: &RailsGit{ProtectedBranches: []string{"release"}, Integrate: &RailsIntegrate{Into: []string{"main"}}}}
		}, "workflows.fix.rails", `protected branch "main"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.mutate(&c)
			err := c.Validate(testAdapters)
			requireCodeAt(t, err, CodeRailCeiling, tt.path)
			if !strings.Contains(err.Error(), tt.text) {
				t.Fatalf("error %v does not mention %q", err, tt.text)
			}
			// Stored revisions stay loadable: Parse skips publication rules.
			data, mErr := marshalCanonical(c.normalized())
			if mErr != nil {
				t.Fatal(mErr)
			}
			if _, err := Parse(data, testAdapters); err != nil {
				t.Fatalf("Parse of a stored revision: %v", err)
			}
		})
	}

	allowed := validConfig()
	editProfile(&allowed, "fake", func(p *Profile) { p.Access = AccessEdit })
	allowed.Rails = &Rails{
		Ceilings: &RailsCeilings{Access: AccessEdit, Network: new(false)},
		Git:      &RailsGit{ProtectedBranches: []string{"master"}, Integrate: &RailsIntegrate{Into: []string{"develop"}}},
	}
	if err := allowed.Validate(testAdapters); err != nil {
		t.Fatalf("profiles within the ceilings: %v", err)
	}
	optOut := validConfig()
	optOut.Rails = &Rails{InheritDefaults: new(false), Git: &RailsGit{Integrate: &RailsIntegrate{Into: []string{"main"}}}}
	if err := optOut.Validate(testAdapters); err != nil {
		t.Fatalf("integrate after inherit_defaults false: %v", err)
	}
}

func requireCodeAt(t *testing.T, err error, code, path string) {
	t.Helper()
	var errs Errors
	if !errors.As(err, &errs) {
		t.Fatalf("got %T %v, want Errors with %s at %s", err, err, code, path)
	}
	for _, e := range errs {
		if e.Code == code && e.Path == path {
			return
		}
	}
	t.Fatalf("got %v, want %s at %s", err, code, path)
}

// A published snapshot must reload with the same rails, including the
// inherit_defaults opt-out.
func TestRailsSurviveSnapshotRoundTrip(t *testing.T) {
	c := validConfig()
	c.Rails = &Rails{
		InheritDefaults: new(false),
		Git:             &RailsGit{ProtectedBranches: []string{}, Integrate: &RailsIntegrate{Into: []string{"master"}, RequireCheck: new(false)}},
		Paths:           &RailsPaths{Deny: []string{}},
		Secrets:         &RailsSecrets{Patterns: []string{}},
	}
	editWorkflow(&c, func(w *Workflow) {
		w.Rails = &Rails{Approval: &RailsApproval{Policy: workflows.ApprovalAlways, Timeout: "2h"}, Ceilings: &RailsCeilings{Network: new(false)}}
	})
	data, err := marshalCanonical(c.normalized())
	if err != nil {
		t.Fatal(err)
	}
	published, snapshot, err := ParseSnapshot(data, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Parse(snapshot, testAdapters)
	if err != nil {
		t.Fatal(err)
	}
	want := workflows.EffectiveRails(published, "backend", "fix")
	if got := workflows.EffectiveRails(stored, "backend", "fix"); !reflect.DeepEqual(got, want) {
		t.Fatalf("stored rails = %+v\npublished rails = %+v", got, want)
	}
	if *want.InheritDefaults || len(want.Paths.Deny) != 0 || len(want.Git.ProtectedBranches) != 0 || len(want.Secrets.Patterns) != 0 {
		t.Fatalf("inherit_defaults false kept the defaults: %+v", want)
	}
	if widened := workflows.RailsWidened(published, stored); len(widened) > 0 {
		t.Fatalf("reloading widened %v", widened)
	}
}

func TestValidateApprovalPolicyAndJudge(t *testing.T) {
	const at = "workflows.fix.steps[3]"
	judged := func(w *Workflow) {
		w.Steps[2].Output = &Output{Fields: []OutputField{
			{Name: "verdict", Type: InputString, Required: true, MaxBytes: 10, Enum: []string{"approve", "changes"}},
			{Name: "needs_human", Type: InputBoolean},
			{Name: "risk_reasons", Type: InputString, MaxBytes: 500},
		}}
		w.Steps[3].Judge, w.Steps[3].Policy = "summarize", workflows.ApprovalByRisk
	}
	for _, tt := range []struct {
		name, path, code, message string
		edit                      func(*Workflow)
	}{
		{"valid", "", "", "", func(*Workflow) {}},
		{"unknown policy", at + ".policy", CodeInvalidValue, `unknown policy "sometimes"`, func(w *Workflow) { w.Steps[3].Policy = "sometimes" }},
		{"policy on an agent step", "workflows.fix.steps[2].policy", CodeInvalidValue, "only valid on an approval step", func(w *Workflow) { w.Steps[2].Policy = workflows.ApprovalNever }},
		{"judge on an agent step", "workflows.fix.steps[2].judge", CodeInvalidValue, "only valid on an approval step", func(w *Workflow) { w.Steps[2].Judge = "implement" }},
		{"unknown judge", at + ".judge", CodeUnknownStep, `unknown step "audit"`, func(w *Workflow) { w.Steps[3].Judge = "audit" }},
		{"check judge", at + ".judge", CodeInvalidValue, "agent step with an output", func(w *Workflow) { w.Steps[3].Judge = "test" }},
		{"judge without output", at + ".judge", CodeInvalidValue, "agent step with an output", func(w *Workflow) { w.Steps[2].Output = nil }},
		{"judge without verdict", at + ".judge", CodeInvalidValue, `declare a "verdict" string field`, func(w *Workflow) { w.Steps[2].Output.Fields = w.Steps[2].Output.Fields[1:] }},
		{"needs_human not boolean", at + ".judge", CodeInvalidValue, `"needs_human" must be a boolean`, func(w *Workflow) {
			w.Steps[2].Output.Fields[1] = OutputField{Name: "needs_human", Type: InputString, MaxBytes: 5}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig()
			editWorkflow(&c, judged)
			editWorkflow(&c, tt.edit)
			err := c.Validate(testAdapters)
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			requireManifestProblem(t, err, tt.path, tt.code, tt.message)
		})
	}
}

func TestJudgeReachesTheCatalogAndAuthority(t *testing.T) {
	manifest := func(gate string) string {
		return `{"apiVersion":"goworker/v1","projects":{"app":{"root":"/work/app"}},
		"profiles":{"dev":{"adapter":"fake","access":"edit"},"reviewer":{"adapter":"fake"}},
		"workflows":{"fix":{"projects":["app"],"steps":[{"id":"implement","type":"agent","profile":"dev"},
		{"id":"review","type":"agent","profile":"reviewer","output":{"fields":[{"name":"verdict","type":"string","max_bytes":10}]}},
		{"id":"gate","type":"approval","of":["implement","review"]` + gate + `}]}}}`
	}
	stepOf := func(gate string) (string, workflows.Step) {
		t.Helper()
		cat, err := Parse([]byte(manifest(gate)), testAdapters)
		if err != nil {
			t.Fatal(err)
		}
		digest, _ := authority.Of(cat, "app", "fix")
		return digest, cat.Workflows["fix"].Steps[2]
	}
	plain, _ := stepOf("")
	judged, step := stepOf(`,"judge":"review","policy":"never"`)
	if step.Judge != "review" || step.Policy != workflows.ApprovalNever {
		t.Fatalf("gate = %+v", step)
	}
	if judged == plain {
		t.Fatal("a judge must change workflow authority")
	}
	if policy, _ := stepOf(`,"judge":"review","policy":"always"`); policy != judged {
		t.Fatal("the approval policy must stay out of workflow authority, like the rails")
	}
}
