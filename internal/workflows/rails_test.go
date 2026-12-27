package workflows

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"
)

func railsCatalog(top, project, workflow Rails) Catalog {
	return Catalog{
		Rails:     top,
		Projects:  map[string]Project{"repo": {Root: "/repo", Rails: project}},
		Workflows: map[string]Workflow{"flow": {Projects: []string{"repo"}, Rails: workflow}},
	}
}

func TestEffectiveRailsInheritance(t *testing.T) {
	defaults := DefaultRails()
	tests := []struct {
		name                   string
		top, project, workflow Rails
		want                   func(*Rails)
	}{
		{name: "defaults when nothing is set", want: func(*Rails) {}},
		{
			name:     "lists add across levels",
			top:      Rails{Paths: PathRails{Deny: []string{"a/**"}}, Commands: CommandRails{Deny: []string{"git push*"}}},
			project:  Rails{Paths: PathRails{Deny: []string{"b/**", "a/**"}}},
			workflow: Rails{Paths: PathRails{Deny: []string{"c/**"}, RequireApproval: []string{"go.mod"}}},
			want: func(r *Rails) {
				r.Paths = PathRails{Deny: append(slices.Clone(defaults.Paths.Deny), "a/**", "b/**", "c/**"), RequireApproval: []string{"go.mod"}}
				r.Commands.Deny = []string{"git push*"}
			},
		},
		{
			name:     "lowest level that sets a scalar wins",
			top:      Rails{Approval: ApprovalRails{Policy: ApprovalNever, Timeout: time.Hour}, Diff: DiffRails{MaxLines: 3000}, Budgets: BudgetRails{TasksPerDay: 40}},
			project:  Rails{Approval: ApprovalRails{Policy: ApprovalAlways}, Diff: DiffRails{MaxLines: 600}},
			workflow: Rails{Diff: DiffRails{MaxLines: 900}, Criteria: "ask"},
			want: func(r *Rails) {
				r.Approval = ApprovalRails{Policy: ApprovalAlways, Timeout: time.Hour}
				r.Diff.MaxLines = 900
				r.Budgets.TasksPerDay = 40
				r.Criteria = "ask"
			},
		},
		{
			name:     "ceilings and git scalars",
			top:      Rails{Ceilings: CeilingRails{Access: AccessEdit, Network: new(false)}, Git: GitRails{Push: RailAllow}},
			workflow: Rails{Ceilings: CeilingRails{Network: new(true), Effects: RailDeny}, Git: GitRails{ForcePush: RailDeny, Integrate: &IntegrateRule{Into: []string{"develop"}, Method: IntegrateSquash, RequireCheck: true}}},
			want: func(r *Rails) {
				r.Ceilings = CeilingRails{Access: AccessEdit, Network: new(true), Effects: RailDeny}
				r.Git.Push = RailAllow
				r.Git.Integrate = &IntegrateRule{Into: []string{"develop"}, Method: IntegrateSquash, RequireCheck: true}
			},
		},
		{
			name:    "a set list adds to the built-in default",
			project: Rails{Git: GitRails{ProtectedBranches: []string{"release"}}, Paths: PathRails{Deny: []string{}}, Secrets: SecretRails{Patterns: []string{"AKIA[0-9A-Z]{16}"}}},
			want: func(r *Rails) {
				r.Git.ProtectedBranches = []string{"main", "master", "release"}
				r.Secrets.Patterns = []string{SecretsBuiltin, "AKIA[0-9A-Z]{16}"}
			},
		},
		{
			name:    "inherit_defaults false drops the built-in lists",
			top:     Rails{InheritDefaults: new(false), Paths: PathRails{Deny: []string{"a/**"}}},
			project: Rails{Git: GitRails{ProtectedBranches: []string{"release"}}},
			want: func(r *Rails) {
				r.InheritDefaults = new(false)
				r.Git.ProtectedBranches = []string{"release"}
				r.Paths.Deny = []string{"a/**"}
				r.Secrets.Patterns = nil
			},
		},
		{
			name:     "the lowest level that sets inherit_defaults wins",
			top:      Rails{InheritDefaults: new(false)},
			workflow: Rails{InheritDefaults: new(true)},
			want:     func(*Rails) {},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := defaults
			want.InheritDefaults = new(true)
			tt.want(&want)
			got := EffectiveRails(railsCatalog(tt.top, tt.project, tt.workflow), "repo", "flow")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("EffectiveRails =\n%+v\nwant\n%+v", got, want)
			}
		})
	}
}

func TestDefaultRails(t *testing.T) {
	r := EffectiveRails(Catalog{}, "repo", "flow")
	if r.Approval.Policy != ApprovalByRisk || r.Approval.Timeout != DefaultApprovalTimeout ||
		!slices.Equal(r.Git.ProtectedBranches, []string{"main", "master"}) || r.Git.Push != RailDeny || r.Git.ForcePush != RailDeny ||
		!slices.Equal(r.Paths.Deny, []string{".github/workflows/**", ".env*", "**/*.pem"}) || !slices.Equal(r.Secrets.Patterns, []string{SecretsBuiltin}) ||
		r.Paths.RequireApproval != nil || r.Git.Integrate != nil || r.InheritDefaults == nil || !*r.InheritDefaults {
		t.Fatalf("default rails = %+v", r)
	}
	data, err := json.Marshal(r.Approval)
	if err != nil || string(data) != `{"policy":"by_risk","timeout":"24h0m0s"}` {
		t.Fatalf("approval JSON = %s, %v", data, err)
	}
}

func TestRailsWidened(t *testing.T) {
	base := Rails{
		Approval: ApprovalRails{Policy: ApprovalByRisk, Timeout: 2 * time.Hour},
		Git:      GitRails{ProtectedBranches: []string{"release"}, Integrate: &IntegrateRule{Into: []string{"develop"}, Method: IntegrateMerge, RequireCheck: true}},
		Paths:    PathRails{Deny: []string{"a"}, RequireApproval: []string{"go.mod"}},
		Diff:     DiffRails{MaxLines: 100, RequireApprovalOverLines: 50, MaxDeletedFiles: 5},
		Secrets:  SecretRails{Patterns: []string{SecretsBuiltin, "AKIA"}},
		Ceilings: CeilingRails{Access: AccessEdit, Network: new(false), Effects: RailDeny},
		Commands: CommandRails{Deny: []string{"rm -rf*"}},
		Budgets:  BudgetRails{TokensPerDay: 1000, TasksPerDay: 10, ChildrenPerObjective: 5, WakesPerObjective: 3},
	}
	tests := []struct {
		name string
		edit func(*Rails)
		want []string
	}{
		{"unchanged", func(*Rails) {}, nil},
		{"narrowing everything", func(r *Rails) {
			r.Approval = ApprovalRails{Policy: ApprovalAlways, Timeout: time.Hour}
			r.Git.ProtectedBranches = []string{"release", "develop2"}
			r.Git.Integrate = nil
			r.Paths = PathRails{Deny: []string{"a", "b"}, RequireApproval: []string{"go.mod", "go.sum"}}
			r.Diff = DiffRails{MaxLines: 50, RequireApprovalOverLines: 10, MaxDeletedFiles: 1}
			r.Secrets.Patterns = []string{"AKIA", "x"}
			r.InheritDefaults = new(true)
			r.Ceilings = CeilingRails{Access: AccessReadOnly, Network: new(false), Effects: RailDeny}
			r.Commands.Deny = []string{"rm -rf*", "git push*"}
			r.Budgets = BudgetRails{TokensPerDay: 10, TasksPerDay: 1, ChildrenPerObjective: 1, WakesPerObjective: 1}
			r.Criteria = "changed guidance"
		}, nil},
		{"policy by_risk to never", func(r *Rails) { r.Approval.Policy = ApprovalNever }, []string{"approval.policy"}},
		{"longer approval timeout", func(r *Rails) { r.Approval.Timeout = 3 * time.Hour }, []string{"approval.timeout"}},
		{"unprotected branch", func(r *Rails) { r.Git.ProtectedBranches = []string{} }, []string{"git.protected_branches"}},
		{"integrate into more branches", func(r *Rails) {
			r.Git.Integrate = &IntegrateRule{Into: []string{"develop", "staging"}, Method: IntegrateMerge, RequireCheck: true}
		}, []string{"git.integrate"}},
		{"integrate without check", func(r *Rails) {
			r.Git.Integrate = &IntegrateRule{Into: []string{"develop"}, Method: IntegrateSquash}
		}, []string{"git.integrate"}},
		{"push and force push allowed", func(r *Rails) { r.Git.Push, r.Git.ForcePush = RailAllow, RailAllow }, []string{"git.force_push", "git.push"}},
		{"dropped path rules", func(r *Rails) { r.Paths = PathRails{} }, []string{"paths.deny", "paths.require_approval"}},
		{"raised and removed limits", func(r *Rails) { r.Diff = DiffRails{MaxLines: 200, MaxDeletedFiles: 5} }, []string{"diff.max_lines", "diff.require_approval_over_lines"}},
		{"dropped secret pattern", func(r *Rails) { r.Secrets.Patterns = []string{} }, []string{"secrets.patterns"}},
		{"omitting a built-in entry keeps it", func(r *Rails) { r.Secrets.Patterns = []string{"AKIA"} }, nil},
		{"inherit_defaults false", func(r *Rails) { r.InheritDefaults = new(false) },
			[]string{"git.protected_branches", "inherit_defaults", "paths.deny"}},
		{"higher ceilings", func(r *Rails) {
			r.Ceilings = CeilingRails{Access: AccessEditAndRun, Network: new(true), Effects: RailAllow}
		}, []string{"ceilings.access", "ceilings.effects", "ceilings.network"}},
		{"removed ceilings", func(r *Rails) { r.Ceilings = CeilingRails{} }, []string{"ceilings.access", "ceilings.effects", "ceilings.network"}},
		{"dropped command rule", func(r *Rails) { r.Commands.Deny = nil }, []string{"commands.deny"}},
		{"raised budgets", func(r *Rails) {
			r.Budgets = BudgetRails{TokensPerDay: 2000, TasksPerDay: 11, ChildrenPerObjective: 6, WakesPerObjective: 4}
		},
			[]string{"budgets.children_per_objective", "budgets.tasks_per_day", "budgets.tokens_per_day", "budgets.wakes_per_objective"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next := base
			next.Git.Integrate = new(*base.Git.Integrate)
			tt.edit(&next)
			// Daily budgets are counted per level, so they stay at the top.
			top := Rails{Budgets: BudgetRails{TokensPerDay: next.Budgets.TokensPerDay, TasksPerDay: next.Budgets.TasksPerDay}}
			got := RailsWidened(railsCatalog(base, Rails{}, Rails{}), railsCatalog(top, Rails{}, next))
			var want []string
			for _, field := range tt.want {
				want = append(want, "rails/flow/repo/"+field)
			}
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Fatalf("RailsWidened = %q, want %q", got, want)
			}
		})
	}
}

func TestRailsWidenedSkipsNewAuthorityAndCountsDefaults(t *testing.T) {
	prior := railsCatalog(Rails{}, Rails{}, Rails{})
	next := railsCatalog(Rails{}, Rails{InheritDefaults: new(false)}, Rails{})
	next.Workflows["other"] = Workflow{Projects: []string{"repo"}, Rails: Rails{Approval: ApprovalRails{Policy: ApprovalNever}}}
	want := []string{"rails/flow/repo/git.protected_branches", "rails/flow/repo/inherit_defaults", "rails/flow/repo/paths.deny", "rails/flow/repo/secrets.patterns"}
	if got := RailsWidened(prior, next); !slices.Equal(got, want) {
		t.Fatalf("RailsWidened = %q", got)
	}
	if got := RailsWidened(Catalog{}, next); got != nil {
		t.Fatalf("first publication = %q", got)
	}
}

func TestAccessAbove(t *testing.T) {
	for _, tt := range []struct {
		access, ceiling string
		want            bool
	}{
		{AccessEditAndRun, "", false},
		{AccessEditAndRun, AccessEdit, true},
		{AccessEdit, AccessEdit, false},
		{AccessEdit, AccessReadOnly, true},
		{AccessReadOnly, AccessReadOnly, false},
	} {
		if got := AccessAbove(tt.access, tt.ceiling); got != tt.want {
			t.Errorf("AccessAbove(%q, %q) = %v", tt.access, tt.ceiling, got)
		}
	}
}

func TestRailsWidenedBudgetsPerScope(t *testing.T) {
	t.Parallel()
	catalog := func(top, project int) Catalog {
		return Catalog{
			Rails:     Rails{Budgets: BudgetRails{TasksPerDay: top}},
			Projects:  map[string]Project{"repo": {Rails: Rails{Budgets: BudgetRails{TasksPerDay: project}}}},
			Workflows: map[string]Workflow{"demo": {Projects: []string{"repo"}}},
		}
	}
	for _, tt := range []struct {
		name        string
		prior, next Catalog
		want        bool
	}{
		{"same limits", catalog(10, 5), catalog(10, 5), false},
		{"lower limit", catalog(10, 5), catalog(10, 4), false},
		{"new limit", catalog(10, 0), catalog(10, 50), false},
		{"total raised under a project limit", catalog(10, 5), catalog(11, 5), true},
		{"project limit removed", catalog(10, 5), catalog(10, 0), true},
		{"total moved to the project", catalog(10, 0), catalog(0, 10), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var want []string
			if tt.want {
				want = []string{"rails/demo/repo/budgets.tasks_per_day"}
			}
			if got := RailsWidened(tt.prior, tt.next); !slices.Equal(got, want) {
				t.Errorf("RailsWidened = %q, want %q", got, want)
			}
		})
	}
}

func TestRailsWidenedInParallelBranches(t *testing.T) {
	t.Parallel()
	catalog := func(policy string) Catalog {
		cat := railsCatalog(Rails{}, Rails{}, Rails{})
		flow := cat.Workflows["flow"]
		flow.Steps = []Step{{ID: "join", Kind: StepParallel, Parallel: []ParallelBranch{{Name: "one", Steps: []Step{{ID: "gate", Kind: StepApproval, Policy: policy}}}}}}
		cat.Workflows["flow"] = flow
		return cat
	}
	if got, want := RailsWidened(catalog(ApprovalAlways), catalog(ApprovalNever)), []string{"rails/flow/repo/steps.gate.policy"}; !slices.Equal(got, want) {
		t.Errorf("looser approval in a branch = %q, want %q", got, want)
	}
	if got := RailsWidened(catalog(ApprovalNever), catalog(ApprovalAlways)); got != nil {
		t.Errorf("stricter approval in a branch = %q", got)
	}
}
