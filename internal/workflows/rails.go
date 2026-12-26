package workflows

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Approval policies, from the narrowest to the widest.
const (
	ApprovalAlways  = "always"
	ApprovalByRisk  = "by_risk"
	ApprovalNever   = "never"
	RailAllow       = "allow"
	RailDeny        = "deny"
	SecretsBuiltin  = "builtin"
	IntegrateMerge  = "merge"
	IntegrateSquash = "squash"
)

// DefaultApprovalPolicy applies when no rails level sets approval.policy.
const DefaultApprovalPolicy = ApprovalByRisk

// DefaultApprovalTimeout applies when no rails level sets approval.timeout.
const DefaultApprovalTimeout = 24 * time.Hour

// Rails are the guardrails of a workflow on a project. A rails level (top,
// project or workflow) leaves a field unset with its zero value; EffectiveRails
// merges the levels and fills unset fields from DefaultRails. In effective
// rails a zero limit means no limit and an empty ceiling means no ceiling.
//
// Rails are deliberately not part of workflow authority: narrowing them never
// invalidates admitted tasks, and RailsWidened reports the widenings that need
// confirmation at publish.
type Rails struct {
	Approval ApprovalRails `json:"approval"`
	Git      GitRails      `json:"git"`
	Paths    PathRails     `json:"paths"`
	Diff     DiffRails     `json:"diff"`
	Secrets  SecretRails   `json:"secrets"`
	Ceilings CeilingRails  `json:"ceilings"`
	Commands CommandRails  `json:"commands"`
	Budgets  BudgetRails   `json:"budgets"`
	// Criteria is guidance for reviewers; it grants nothing.
	Criteria string `json:"criteria,omitempty"`
	// InheritDefaults false drops the built-in protected branches, path deny
	// patterns and secret patterns. Nil inherits them; effective rails always
	// set it.
	InheritDefaults *bool `json:"inherit_defaults,omitempty"`
}

// ApprovalRails decide when a human must approve and how long a pending
// approval waits.
type ApprovalRails struct {
	Policy  string        `json:"policy,omitempty"`
	Timeout time.Duration `json:"-"`
}

// MarshalJSON renders the timeout as a Go duration string.
func (a ApprovalRails) MarshalJSON() ([]byte, error) {
	value := struct {
		Policy  string `json:"policy,omitempty"`
		Timeout string `json:"timeout,omitempty"`
	}{Policy: a.Policy}
	if a.Timeout > 0 {
		value.Timeout = a.Timeout.String()
	}
	return json.Marshal(value)
}

// GitRails bound what the hub may do with the repository.
type GitRails struct {
	// ProtectedBranches are never written automatically. Only a person who
	// confirms the branch by name delivers into one.
	ProtectedBranches []string `json:"protected_branches,omitempty"`
	// Integrate allows auto-approved work into the listed branches. Nil keeps
	// the work on the task branch.
	Integrate *IntegrateRule `json:"integrate,omitempty"`
	Push      string         `json:"push,omitempty"`
	ForcePush string         `json:"force_push,omitempty"`
}

// IntegrateRule names the branches approved work may be integrated into.
type IntegrateRule struct {
	Into         []string `json:"into"`
	Method       string   `json:"method"`
	RequireCheck bool     `json:"require_check"`
}

// PathRails list repository path patterns.
type PathRails struct {
	Deny            []string `json:"deny,omitempty"`
	RequireApproval []string `json:"require_approval,omitempty"`
}

// DiffRails bound the size of a change.
type DiffRails struct {
	MaxLines                 int `json:"max_lines,omitempty"`
	RequireApprovalOverLines int `json:"require_approval_over_lines,omitempty"`
	MaxDeletedFiles          int `json:"max_deleted_files,omitempty"`
}

// SecretRails list secret patterns that block a change.
type SecretRails struct {
	Patterns []string `json:"patterns,omitempty"`
}

// CeilingRails cap the profiles a workflow may use.
type CeilingRails struct {
	Access string `json:"access,omitempty"`
	// Network nil means no ceiling.
	Network *bool  `json:"network,omitempty"`
	Effects string `json:"effects,omitempty"`
}

// CommandRails list command prefixes agents must not run.
type CommandRails struct {
	Deny []string `json:"deny,omitempty"`
}

// BudgetRails bound the work done without a human.
type BudgetRails struct {
	TokensPerDay         int `json:"tokens_per_day,omitempty"`
	TasksPerDay          int `json:"tasks_per_day,omitempty"`
	ChildrenPerObjective int `json:"children_per_objective,omitempty"`
	WakesPerObjective    int `json:"wakes_per_objective,omitempty"`
}

// Children returns how many tasks a parent may launch when its tool allows limit.
func (b BudgetRails) Children(limit int) int { return lowerLimit(limit, b.ChildrenPerObjective) }

// Wakes returns how many times a coordinator may wake when its step allows limit.
func (b BudgetRails) Wakes(limit int) int { return lowerLimit(limit, b.WakesPerObjective) }

// BudgetLevelAll is the level of a budget set by the top of the rails.
const BudgetLevelAll = "all"

// Budget names of a BudgetLimit.
const (
	BudgetTokensPerDay = "tokens_per_day"
	BudgetTasksPerDay  = "tasks_per_day"
)

// BudgetLimit is one daily budget that applies to a workflow on a project.
type BudgetLimit struct {
	Budget string
	// Level is BudgetLevelAll, project/<id> or workflow/<id>: where the limit
	// is set and whose work counts against it.
	Level string
	// Project and Workflow filter the counted work; empty counts any.
	Project, Workflow string
	Limit             int
}

// BudgetLimits lists the daily budgets of a workflow on a project. Unlike
// other rails scalars the levels do not replace each other: the top limit
// counts all work, a project's the work of that project and a workflow's the
// work of that workflow, and every one of them must have room.
func BudgetLimits(cat Catalog, project, workflow string) []BudgetLimit {
	var limits []BudgetLimit
	add := func(b BudgetRails, level, onProject, ofWorkflow string) {
		if b.TokensPerDay > 0 {
			limits = append(limits, BudgetLimit{BudgetTokensPerDay, level, onProject, ofWorkflow, b.TokensPerDay})
		}
		if b.TasksPerDay > 0 {
			limits = append(limits, BudgetLimit{BudgetTasksPerDay, level, onProject, ofWorkflow, b.TasksPerDay})
		}
	}
	add(cat.Rails.Budgets, BudgetLevelAll, "", "")
	add(cat.Projects[project].Rails.Budgets, "project/"+project, project, "")
	flow, _ := cat.FindWorkflow(workflow)
	if strings.HasPrefix(workflow, "parallel/") {
		parts := strings.SplitN(workflow, "/", 5)
		if len(parts) == 5 {
			workflow = parts[1]
		}
	}
	add(flow.Rails.Budgets, "workflow/"+workflow, "", workflow)
	return limits
}

// budgetsWidened names the daily budgets that next removes or raises in some
// level of prior.
func budgetsWidened(prior, next []BudgetLimit) []string {
	var fields []string
	for _, p := range prior {
		kept := slices.ContainsFunc(next, func(n BudgetLimit) bool {
			return n.Budget == p.Budget && n.Level == p.Level && n.Limit <= p.Limit
		})
		if field := "budgets." + p.Budget; !kept && !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	return fields
}

// DefaultRails returns the built-in rails used for every field no level sets.
func DefaultRails() Rails {
	return Rails{
		Approval: ApprovalRails{Policy: DefaultApprovalPolicy, Timeout: DefaultApprovalTimeout},
		Git:      GitRails{ProtectedBranches: []string{"main", "master"}, Push: RailDeny, ForcePush: RailDeny},
		Paths:    PathRails{Deny: []string{".github/workflows/**", ".env*", "**/*.pem"}},
		Secrets:  SecretRails{Patterns: []string{SecretsBuiltin}},
	}
}

// EffectiveRails merges the top, project and workflow rails of cat with
// ResolveRails.
func EffectiveRails(cat Catalog, project, workflow string) Rails {
	flow, _ := cat.FindWorkflow(workflow)
	return ResolveRails(cat.Rails, cat.Projects[project].Rails, flow.Rails)
}

// ResolveRails merges rails levels ordered from the top to the lowest level
// and applies DefaultRails. Lists are the union of every level and of the
// built-in lists, unless the resolved InheritDefaults is false; a scalar takes
// the value of the lowest level that sets it, else its built-in value.
func ResolveRails(levels ...Rails) Rails {
	return MergeRails(levels...).withDefaults()
}

// MergeRails merges rails levels ordered from the top to the lowest level
// without applying defaults.
func MergeRails(levels ...Rails) Rails {
	var r Rails
	for _, l := range levels {
		r.Approval.Policy = pick(r.Approval.Policy, l.Approval.Policy)
		r.Approval.Timeout = pick(r.Approval.Timeout, l.Approval.Timeout)
		r.Git.ProtectedBranches = union(r.Git.ProtectedBranches, l.Git.ProtectedBranches)
		if l.Git.Integrate != nil {
			rule := *l.Git.Integrate
			rule.Into = slices.Clone(rule.Into)
			r.Git.Integrate = &rule
		}
		r.Git.Push = pick(r.Git.Push, l.Git.Push)
		r.Git.ForcePush = pick(r.Git.ForcePush, l.Git.ForcePush)
		r.Paths.Deny = union(r.Paths.Deny, l.Paths.Deny)
		r.Paths.RequireApproval = union(r.Paths.RequireApproval, l.Paths.RequireApproval)
		r.Diff.MaxLines = pick(r.Diff.MaxLines, l.Diff.MaxLines)
		r.Diff.RequireApprovalOverLines = pick(r.Diff.RequireApprovalOverLines, l.Diff.RequireApprovalOverLines)
		r.Diff.MaxDeletedFiles = pick(r.Diff.MaxDeletedFiles, l.Diff.MaxDeletedFiles)
		r.Secrets.Patterns = union(r.Secrets.Patterns, l.Secrets.Patterns)
		r.Ceilings.Access = pick(r.Ceilings.Access, l.Ceilings.Access)
		if l.Ceilings.Network != nil {
			r.Ceilings.Network = new(*l.Ceilings.Network)
		}
		r.Ceilings.Effects = pick(r.Ceilings.Effects, l.Ceilings.Effects)
		r.Commands.Deny = union(r.Commands.Deny, l.Commands.Deny)
		r.Budgets.TokensPerDay = pick(r.Budgets.TokensPerDay, l.Budgets.TokensPerDay)
		r.Budgets.TasksPerDay = pick(r.Budgets.TasksPerDay, l.Budgets.TasksPerDay)
		r.Budgets.ChildrenPerObjective = pick(r.Budgets.ChildrenPerObjective, l.Budgets.ChildrenPerObjective)
		r.Budgets.WakesPerObjective = pick(r.Budgets.WakesPerObjective, l.Budgets.WakesPerObjective)
		r.Criteria = pick(r.Criteria, l.Criteria)
		if l.InheritDefaults != nil {
			r.InheritDefaults = new(*l.InheritDefaults)
		}
	}
	return r
}

func (r Rails) withDefaults() Rails {
	d := DefaultRails()
	r.Approval.Policy = pick(d.Approval.Policy, r.Approval.Policy)
	r.Approval.Timeout = pick(d.Approval.Timeout, r.Approval.Timeout)
	r.Git.Push = pick(d.Git.Push, r.Git.Push)
	r.Git.ForcePush = pick(d.Git.ForcePush, r.Git.ForcePush)
	inherit := inheritsDefaults(r)
	r.InheritDefaults = new(inherit)
	if inherit {
		r.Git.ProtectedBranches = union(d.Git.ProtectedBranches, r.Git.ProtectedBranches)
		r.Paths.Deny = union(d.Paths.Deny, r.Paths.Deny)
		r.Secrets.Patterns = union(d.Secrets.Patterns, r.Secrets.Patterns)
	}
	return r
}

func inheritsDefaults(r Rails) bool {
	return r.InheritDefaults == nil || *r.InheritDefaults
}

// pick returns next when it is set, else current.
func pick[T comparable](current, next T) T {
	var zero T
	if next != zero {
		return next
	}
	return current
}

func union(a, b []string) []string {
	if b == nil {
		return a
	}
	out := slices.Clone(a)
	for _, v := range b {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

var (
	approvalRank = map[string]int{ApprovalAlways: 0, ApprovalByRisk: 1, ApprovalNever: 2}
	accessRank   = map[string]int{AccessReadOnly: 0, AccessEdit: 1, AccessEditAndRun: 2, "": 3}
)

// AccessAbove reports whether access exceeds the ceiling; an empty ceiling
// allows every access level.
func AccessAbove(access, ceiling string) bool {
	return accessRank[access] > accessRank[ceiling]
}

// RailsWidened lists the effective rails that next widens compared with
// prior, as rails/<workflow>/<project>/<field>. A less strict policy of an
// approval step, its own or inherited from the rails, is reported as
// steps.<id>.policy. Workflow and project pairs
// missing from prior are new authority and are reported by authority.Changes.
// Narrowing reports nothing.
func RailsWidened(prior, next Catalog) []string {
	var changes []string
	for id, w := range next.Workflows {
		old, ok := prior.Workflows[id]
		if !ok {
			continue
		}
		for _, project := range w.Projects {
			if !old.AllowsProject(project) {
				continue
			}
			scope := "rails/" + id + "/" + project + "/"
			fields := widenedFields(EffectiveRails(prior, project, id), EffectiveRails(next, project, id))
			fields = append(fields, budgetsWidened(BudgetLimits(prior, project, id), BudgetLimits(next, project, id))...)
			for _, field := range fields {
				changes = append(changes, scope+field)
			}
			for _, step := range w.Steps {
				before, _, ok := old.Step(step.ID)
				if ok && step.Kind == StepApproval && before.Kind == StepApproval &&
					approvalRank[GatePolicy(next, project, id, step)] > approvalRank[GatePolicy(prior, project, id, before)] {
					changes = append(changes, scope+"steps."+step.ID+".policy")
				}
			}
		}
	}
	slices.Sort(changes)
	return changes
}

func widenedFields(prior, next Rails) []string {
	var fields []string
	add := func(field string, widened bool) {
		if widened {
			fields = append(fields, field)
		}
	}
	add("inherit_defaults", inheritsDefaults(prior) && !inheritsDefaults(next))
	add("approval.policy", approvalRank[next.Approval.Policy] > approvalRank[prior.Approval.Policy])
	add("approval.timeout", next.Approval.Timeout > prior.Approval.Timeout)
	add("git.protected_branches", dropped(prior.Git.ProtectedBranches, next.Git.ProtectedBranches))
	add("git.integrate", integrateWidened(prior.Git.Integrate, next.Git.Integrate))
	add("git.push", prior.Git.Push == RailDeny && next.Git.Push != RailDeny)
	add("git.force_push", prior.Git.ForcePush == RailDeny && next.Git.ForcePush != RailDeny)
	add("paths.deny", dropped(prior.Paths.Deny, next.Paths.Deny))
	add("paths.require_approval", dropped(prior.Paths.RequireApproval, next.Paths.RequireApproval))
	add("diff.max_lines", limitWidened(prior.Diff.MaxLines, next.Diff.MaxLines))
	add("diff.require_approval_over_lines", limitWidened(prior.Diff.RequireApprovalOverLines, next.Diff.RequireApprovalOverLines))
	add("diff.max_deleted_files", limitWidened(prior.Diff.MaxDeletedFiles, next.Diff.MaxDeletedFiles))
	add("secrets.patterns", dropped(prior.Secrets.Patterns, next.Secrets.Patterns))
	add("ceilings.access", accessRank[next.Ceilings.Access] > accessRank[prior.Ceilings.Access])
	add("ceilings.network", prior.Ceilings.Network != nil && !*prior.Ceilings.Network && (next.Ceilings.Network == nil || *next.Ceilings.Network))
	add("ceilings.effects", prior.Ceilings.Effects == RailDeny && next.Ceilings.Effects != RailDeny)
	add("commands.deny", dropped(prior.Commands.Deny, next.Commands.Deny))
	add("budgets.children_per_objective", limitWidened(prior.Budgets.ChildrenPerObjective, next.Budgets.ChildrenPerObjective))
	add("budgets.wakes_per_objective", limitWidened(prior.Budgets.WakesPerObjective, next.Budgets.WakesPerObjective))
	return fields
}

// dropped reports whether next lacks an entry of prior.
func dropped(prior, next []string) bool {
	return slices.ContainsFunc(prior, func(v string) bool { return !slices.Contains(next, v) })
}

// limitWidened compares limits where zero means no limit.
func limitWidened(prior, next int) bool {
	return prior > 0 && (next == 0 || next > prior)
}

func integrateWidened(prior, next *IntegrateRule) bool {
	switch {
	case next == nil:
		return false
	case prior == nil:
		return true
	}
	return dropped(next.Into, prior.Into) || (prior.RequireCheck && !next.RequireCheck)
}
