package manifest

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

// Rails bounds the work at one level: the top level of the manifest, a
// project or a workflow. Lists add to the levels above; a scalar replaces the
// value of the levels above. Fields no level sets take the built-in defaults.
type Rails struct {
	Approval *RailsApproval `json:"approval,omitempty" yaml:"approval,omitempty"`
	Git      *RailsGit      `json:"git,omitempty" yaml:"git,omitempty"`
	Paths    *RailsPaths    `json:"paths,omitempty" yaml:"paths,omitempty"`
	Diff     *RailsDiff     `json:"diff,omitempty" yaml:"diff,omitempty"`
	Secrets  *RailsSecrets  `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	Ceilings *RailsCeilings `json:"ceilings,omitempty" yaml:"ceilings,omitempty"`
	Commands *RailsCommands `json:"commands,omitempty" yaml:"commands,omitempty"`
	Budgets  *RailsBudgets  `json:"budgets,omitempty" yaml:"budgets,omitempty"`
	Criteria string         `json:"criteria,omitempty" yaml:"criteria,omitempty"`
	// InheritDefaults false drops the built-in protected branches, path deny
	// patterns and secret patterns. Like a scalar, the lowest level that sets
	// it wins.
	InheritDefaults *bool `json:"inherit_defaults,omitempty" yaml:"inherit_defaults,omitempty"`
}

// RailsApproval sets the approval policy and timeout.
type RailsApproval struct {
	Policy  string `json:"policy,omitempty" yaml:"policy,omitempty"`
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

// RailsGit bounds the hub's Git actions.
type RailsGit struct {
	ProtectedBranches []string        `json:"protected_branches,omitzero" yaml:"protected_branches,omitempty"`
	Integrate         *RailsIntegrate `json:"integrate,omitempty" yaml:"integrate,omitempty"`
	Push              string          `json:"push,omitempty" yaml:"push,omitempty"`
	ForcePush         string          `json:"force_push,omitempty" yaml:"force_push,omitempty"`
}

// RailsIntegrate names the branches approved work may be integrated into.
type RailsIntegrate struct {
	Into         []string `json:"into,omitzero" yaml:"into,omitempty"`
	Method       string   `json:"method,omitempty" yaml:"method,omitempty"`
	RequireCheck *bool    `json:"require_check,omitempty" yaml:"require_check,omitempty"`
}

// RailsPaths lists repository path patterns.
type RailsPaths struct {
	Deny            []string `json:"deny,omitzero" yaml:"deny,omitempty"`
	RequireApproval []string `json:"require_approval,omitzero" yaml:"require_approval,omitempty"`
}

// RailsDiff bounds the size of a change.
type RailsDiff struct {
	MaxLines                 *int `json:"max_lines,omitempty" yaml:"max_lines,omitempty"`
	RequireApprovalOverLines *int `json:"require_approval_over_lines,omitempty" yaml:"require_approval_over_lines,omitempty"`
	MaxDeletedFiles          *int `json:"max_deleted_files,omitempty" yaml:"max_deleted_files,omitempty"`
}

// RailsSecrets lists secret patterns: builtin or a regular expression.
type RailsSecrets struct {
	Patterns []string `json:"patterns,omitzero" yaml:"patterns,omitempty"`
}

// RailsCeilings cap the access, network and effect tools of profiles.
type RailsCeilings struct {
	Access  string `json:"access,omitempty" yaml:"access,omitempty"`
	Network *bool  `json:"network,omitempty" yaml:"network,omitempty"`
	Effects string `json:"effects,omitempty" yaml:"effects,omitempty"`
}

// RailsCommands lists command prefixes agents must not run.
type RailsCommands struct {
	Deny []string `json:"deny,omitzero" yaml:"deny,omitempty"`
}

// RailsBudgets bound the work done without a human.
type RailsBudgets struct {
	TokensPerDay         *int `json:"tokens_per_day,omitempty" yaml:"tokens_per_day,omitempty"`
	TasksPerDay          *int `json:"tasks_per_day,omitempty" yaml:"tasks_per_day,omitempty"`
	ChildrenPerObjective *int `json:"children_per_objective,omitempty" yaml:"children_per_objective,omitempty"`
	WakesPerObjective    *int `json:"wakes_per_objective,omitempty" yaml:"wakes_per_objective,omitempty"`
}

// Rails limits.
const (
	MaxRailPatterns     = 128
	MaxRailPatternBytes = 512
	MaxCriteriaBytes    = 4 << 10
	MaxDiffLines        = 1_000_000
	MaxTokensPerDay     = 1_000_000_000
	MaxTasksPerDay      = 10_000
	MaxChildren         = 1_000
	MaxWakes            = 50
)

var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)

// normalized returns a deep copy with durations in canonical form. Lists are
// kept as written.
func (r *Rails) normalized() *Rails {
	if r == nil {
		return nil
	}
	n := *r
	if r.InheritDefaults != nil {
		n.InheritDefaults = new(*r.InheritDefaults)
	}
	if r.Approval != nil {
		a := *r.Approval
		if a.Timeout != "" {
			a.Timeout = normalizeDuration(a.Timeout, 0)
		}
		n.Approval = &a
	}
	if r.Git != nil {
		g := *r.Git
		g.ProtectedBranches = slices.Clone(g.ProtectedBranches)
		if g.Integrate != nil {
			in := *g.Integrate
			in.Into = slices.Clone(in.Into)
			if in.RequireCheck != nil {
				in.RequireCheck = new(*in.RequireCheck)
			}
			g.Integrate = &in
		}
		n.Git = &g
	}
	if r.Paths != nil {
		n.Paths = &RailsPaths{Deny: slices.Clone(r.Paths.Deny), RequireApproval: slices.Clone(r.Paths.RequireApproval)}
	}
	if r.Diff != nil {
		n.Diff = &RailsDiff{cloneInt(r.Diff.MaxLines), cloneInt(r.Diff.RequireApprovalOverLines), cloneInt(r.Diff.MaxDeletedFiles)}
	}
	if r.Secrets != nil {
		n.Secrets = &RailsSecrets{Patterns: slices.Clone(r.Secrets.Patterns)}
	}
	if r.Ceilings != nil {
		c := *r.Ceilings
		if c.Network != nil {
			c.Network = new(*c.Network)
		}
		n.Ceilings = &c
	}
	if r.Commands != nil {
		n.Commands = &RailsCommands{Deny: slices.Clone(r.Commands.Deny)}
	}
	if r.Budgets != nil {
		b := r.Budgets
		n.Budgets = &RailsBudgets{cloneInt(b.TokensPerDay), cloneInt(b.TasksPerDay), cloneInt(b.ChildrenPerObjective), cloneInt(b.WakesPerObjective)}
	}
	return &n
}

func cloneInt(v *int) *int {
	if v == nil {
		return nil
	}
	return new(*v)
}

// validate checks one rails level at path.
func (r *Rails) validate(errs *Errors, at string) {
	if r == nil {
		return
	}
	if a := r.Approval; a != nil {
		p := joinPath(at, "approval")
		switch a.Policy {
		case "", workflows.ApprovalAlways, workflows.ApprovalByRisk, workflows.ApprovalNever:
		default:
			errs.add(CodeInvalidValue, joinPath(p, "policy"), "unknown policy %q, want %q, %q or %q",
				a.Policy, workflows.ApprovalAlways, workflows.ApprovalByRisk, workflows.ApprovalNever)
		}
		if a.Timeout != "" {
			checkDuration(errs, joinPath(p, "timeout"), a.Timeout, MaxApprovalTimeout)
		}
	}
	if g := r.Git; g != nil {
		p := joinPath(at, "git")
		checkBranches(errs, joinPath(p, "protected_branches"), g.ProtectedBranches)
		checkAllowDeny(errs, joinPath(p, "push"), g.Push)
		checkAllowDeny(errs, joinPath(p, "force_push"), g.ForcePush)
		if in := g.Integrate; in != nil {
			ip := joinPath(p, "integrate")
			if len(in.Into) == 0 {
				errs.add(CodeRequired, joinPath(ip, "into"), "integrate needs at least one branch")
			}
			checkBranches(errs, joinPath(ip, "into"), in.Into)
			switch in.Method {
			case "", workflows.IntegrateMerge, workflows.IntegrateSquash:
			default:
				errs.add(CodeInvalidValue, joinPath(ip, "method"), "unknown method %q, want %q or %q",
					in.Method, workflows.IntegrateMerge, workflows.IntegrateSquash)
			}
		}
	}
	if ps := r.Paths; ps != nil {
		p := joinPath(at, "paths")
		checkPathPatterns(errs, joinPath(p, "deny"), ps.Deny)
		checkPathPatterns(errs, joinPath(p, "require_approval"), ps.RequireApproval)
	}
	if d := r.Diff; d != nil {
		p := joinPath(at, "diff")
		checkLimit(errs, joinPath(p, "max_lines"), d.MaxLines, MaxDiffLines)
		checkLimit(errs, joinPath(p, "require_approval_over_lines"), d.RequireApprovalOverLines, MaxDiffLines)
		checkLimit(errs, joinPath(p, "max_deleted_files"), d.MaxDeletedFiles, MaxDiffLines)
	}
	if s := r.Secrets; s != nil {
		p := joinPath(joinPath(at, "secrets"), "patterns")
		checkPatterns(errs, p, s.Patterns, func(i int, v string) {
			if v == workflows.SecretsBuiltin {
				return
			}
			if _, err := regexp.Compile(v); err != nil {
				errs.add(CodeInvalidValue, indexPath(p, i), "pattern must be %q or a regular expression: %v", workflows.SecretsBuiltin, err)
			}
		})
	}
	if c := r.Ceilings; c != nil {
		p := joinPath(at, "ceilings")
		switch c.Access {
		case "", AccessReadOnly, AccessEdit, AccessEditAndRun:
		default:
			errs.add(CodeInvalidValue, joinPath(p, "access"), "unknown access %q, want %q, %q or %q",
				c.Access, AccessReadOnly, AccessEdit, AccessEditAndRun)
		}
		checkAllowDeny(errs, joinPath(p, "effects"), c.Effects)
	}
	if c := r.Commands; c != nil {
		p := joinPath(joinPath(at, "commands"), "deny")
		checkPatterns(errs, p, c.Deny, func(i int, v string) {
			if strings.TrimSpace(v) != v || strings.TrimSuffix(v, "*") == "" {
				errs.add(CodeInvalidValue, indexPath(p, i), "command prefix must not be blank or padded")
			}
		})
	}
	if b := r.Budgets; b != nil {
		p := joinPath(at, "budgets")
		checkLimit(errs, joinPath(p, "tokens_per_day"), b.TokensPerDay, MaxTokensPerDay)
		checkLimit(errs, joinPath(p, "tasks_per_day"), b.TasksPerDay, MaxTasksPerDay)
		checkLimit(errs, joinPath(p, "children_per_objective"), b.ChildrenPerObjective, MaxChildren)
		checkLimit(errs, joinPath(p, "wakes_per_objective"), b.WakesPerObjective, MaxWakes)
	}
	checkText(errs, joinPath(at, "criteria"), r.Criteria, MaxCriteriaBytes, false)
}

func checkAllowDeny(errs *Errors, at, v string) {
	if v != "" && v != workflows.RailAllow && v != workflows.RailDeny {
		errs.add(CodeInvalidValue, at, "must be %q or %q", workflows.RailAllow, workflows.RailDeny)
	}
}

func checkLimit(errs *Errors, at string, v *int, limit int) {
	if v != nil && (*v < 1 || *v > limit) {
		errs.add(CodeInvalidValue, at, "must be between 1 and %d", limit)
	}
}

// checkPatterns bounds a list and reports blank or repeated entries before
// handing each entry to check.
func checkPatterns(errs *Errors, at string, values []string, check func(int, string)) {
	if len(values) > MaxRailPatterns {
		errs.add(CodeTooLarge, at, "%d entries, more than %d", len(values), MaxRailPatterns)
	}
	seen := make(map[string]bool, len(values))
	for i, v := range values {
		entry := indexPath(at, i)
		before := len(*errs)
		checkText(errs, entry, v, MaxRailPatternBytes, true)
		switch {
		case len(*errs) > before:
			continue
		case v == "":
			errs.add(CodeInvalidValue, entry, "entry must not be empty")
		case seen[v]:
			errs.add(CodeInvalidValue, entry, "%q is listed more than once", v)
		default:
			check(i, v)
		}
		seen[v] = true
	}
}

func checkBranches(errs *Errors, at string, branches []string) {
	checkPatterns(errs, at, branches, func(i int, v string) {
		if !validBranch(v) {
			errs.add(CodeInvalidValue, indexPath(at, i), "invalid branch name %q", v)
		}
	})
}

// validBranch accepts the branch names git check-ref-format --branch accepts,
// restricted to letters, digits and . _ / -.
func validBranch(v string) bool {
	if !branchPattern.MatchString(v) || strings.Contains(v, "..") || strings.HasSuffix(v, ".") {
		return false
	}
	for part := range strings.SplitSeq(v, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func checkPathPatterns(errs *Errors, at string, patterns []string) {
	checkPatterns(errs, at, patterns, func(i int, v string) {
		clean := strings.ReplaceAll(v, "**", "*")
		if strings.HasPrefix(v, "/") || slices.Contains(strings.Split(v, "/"), "..") {
			errs.add(CodeInvalidPath, indexPath(at, i), "pattern %q must be relative to the repository and contain no ..", v)
		} else if _, err := path.Match(clean, ""); err != nil {
			errs.add(CodeInvalidPath, indexPath(at, i), "invalid pattern %q", v)
		}
	})
}

// catalog maps a level and fails on a malformed timeout, like the other
// durations of Catalog.
func (r *Rails) catalog(at string) (workflows.Rails, error) {
	if r != nil && r.Approval != nil {
		if _, err := parseDuration(joinPath(joinPath(at, "approval"), "timeout"), r.Approval.Timeout, 0); err != nil {
			return workflows.Rails{}, err
		}
	}
	return r.domain(), nil
}

// domain maps a validated level. A malformed timeout is left unset; the
// validation of the same level reports it.
func (r *Rails) domain() workflows.Rails {
	if r == nil {
		return workflows.Rails{}
	}
	var d workflows.Rails
	if a := r.Approval; a != nil {
		d.Approval.Policy = a.Policy
		d.Approval.Timeout, _ = parseDuration("", a.Timeout, 0)
	}
	if g := r.Git; g != nil {
		d.Git = workflows.GitRails{ProtectedBranches: slices.Clone(g.ProtectedBranches), Push: g.Push, ForcePush: g.ForcePush}
		if in := g.Integrate; in != nil {
			rule := workflows.IntegrateRule{Into: slices.Clone(in.Into), Method: in.Method, RequireCheck: in.RequireCheck == nil || *in.RequireCheck}
			if rule.Method == "" {
				rule.Method = workflows.IntegrateMerge
			}
			d.Git.Integrate = &rule
		}
	}
	if p := r.Paths; p != nil {
		d.Paths = workflows.PathRails{Deny: slices.Clone(p.Deny), RequireApproval: slices.Clone(p.RequireApproval)}
	}
	if x := r.Diff; x != nil {
		d.Diff = workflows.DiffRails{MaxLines: intOr0(x.MaxLines), RequireApprovalOverLines: intOr0(x.RequireApprovalOverLines), MaxDeletedFiles: intOr0(x.MaxDeletedFiles)}
	}
	if s := r.Secrets; s != nil {
		d.Secrets.Patterns = slices.Clone(s.Patterns)
	}
	if c := r.Ceilings; c != nil {
		d.Ceilings = workflows.CeilingRails{Access: c.Access, Effects: c.Effects}
		if c.Network != nil {
			d.Ceilings.Network = new(*c.Network)
		}
	}
	if c := r.Commands; c != nil {
		d.Commands.Deny = slices.Clone(c.Deny)
	}
	if b := r.Budgets; b != nil {
		d.Budgets = workflows.BudgetRails{TokensPerDay: intOr0(b.TokensPerDay), TasksPerDay: intOr0(b.TasksPerDay), ChildrenPerObjective: intOr0(b.ChildrenPerObjective), WakesPerObjective: intOr0(b.WakesPerObjective)}
	}
	d.Criteria = r.Criteria
	if r.InheritDefaults != nil {
		d.InheritDefaults = new(*r.InheritDefaults)
	}
	return d
}

func intOr0(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// validateRailPaths rejects, at publication, path patterns that match no file,
// so a rule that protects nothing is not taken for one that does.
func (c configDTO) validateRailPaths(errs *Errors) {
	check := func(r *Rails, at string) {
		if r == nil || r.Paths == nil {
			return
		}
		at = joinPath(at, "paths")
		checkUsablePaths(errs, joinPath(at, "deny"), r.Paths.Deny)
		checkUsablePaths(errs, joinPath(at, "require_approval"), r.Paths.RequireApproval)
	}
	check(c.Rails, "rails")
	for _, id := range sortedKeys(c.Projects) {
		check(c.Projects[id].Rails, joinPath(joinPath("projects", id), "rails"))
	}
	for _, id := range sortedKeys(c.Workflows) {
		check(c.Workflows[id].Rails, joinPath(joinPath("workflows", id), "rails"))
	}
}

func checkUsablePaths(errs *Errors, at string, patterns []string) {
	for i, v := range patterns {
		if v == "" || strings.HasPrefix(v, "/") {
			continue // checkPathPatterns reports it.
		}
		usable := path.Clean(v)
		if strings.HasSuffix(v, "/") || usable == "." {
			usable = path.Join(usable, "**")
		}
		if usable != v {
			errs.add(CodeInvalidPath, indexPath(at, i), "pattern %q matches no file; write %q", v, usable)
		}
	}
}

// validateRailsCeilings rejects, at publication, workflows whose effective
// rails forbid a profile they use or integrate into a protected branch.
func (c configDTO) validateRailsCeilings(errs *Errors) {
	effects := make(map[string]bool)
	for _, t := range c.Tools {
		if d, err := t.domain(); err == nil && d.Acts() {
			effects[t.Name] = true
		}
	}
	top := c.Rails.domain()
	for _, id := range sortedKeys(c.Workflows) {
		w := c.Workflows[id]
		wpath := joinPath("workflows", id)
		for _, project := range w.Projects {
			p, ok := c.Projects[project]
			if !ok {
				continue
			}
			r := workflows.ResolveRails(top, p.Rails.domain(), w.Rails.domain())
			if in := r.Git.Integrate; in != nil {
				for _, branch := range in.Into {
					if slices.Contains(r.Git.ProtectedBranches, branch) {
						errs.add(CodeRailCeiling, joinPath(wpath, "rails"), "on project %q, integrate.into names protected branch %q", project, branch)
					}
				}
			}
			for _, s := range w.withBranches(wpath) {
				spath := s.path
				if s.Type == StepApproval && s.in != (workflows.Branch{}) && s.Policy != "" &&
					workflows.StricterPolicy(r.Approval.Policy, s.Policy) != s.Policy {
					errs.add(CodeRailCeiling, joinPath(spath, "policy"), "on project %q, policy %q inside a path is looser than %q, the one of the workflow", project, s.Policy, r.Approval.Policy)
				}
				builtin, _ := workflows.BuiltinAction(s.Action)
				if (s.Type == StepTool || s.Type == StepAction) && r.Ceilings.Effects == workflows.RailDeny && (effects[s.Tool+s.Action] || builtin.Acts()) {
					errs.add(CodeRailCeiling, spath, "on project %q, the step uses %q, which acts outside: the rails forbid it", project, s.Tool+s.Action)
				}
				if s.Action == workflows.ActionOpenPullRequest && r.Git.Push != workflows.RailAllow {
					errs.add(CodeRailCeiling, joinPath(spath, "action"), "on project %q, opening a pull request pushes the work of the task: allow it with rails.git.push: allow", project)
				}
				if s.Type != StepAgent {
					continue
				}
				for _, candidate := range c.stepCandidates(s.Step) {
					profile, ok := c.Profiles[candidate.profile]
					if !ok {
						continue
					}
					who := "profile " + candidate.profile
					if candidate.member != "" {
						who = "member " + candidate.member + " (profile " + candidate.profile + ")"
					}
					if workflows.AccessAbove(profile.Access, r.Ceilings.Access) {
						errs.add(CodeRailCeiling, spath, "on project %q, %s has access %q above the rails ceiling %q", project, who, profile.Access, r.Ceilings.Access)
					}
					if profile.Network && r.Ceilings.Network != nil && !*r.Ceilings.Network {
						errs.add(CodeRailCeiling, spath, "on project %q, %s uses the network, which the rails forbid", project, who)
					}
					if r.Ceilings.Effects == workflows.RailDeny {
						for _, grant := range profile.Tools {
							name, _, _ := strings.Cut(grant, ".")
							if effects[grant] || effects[name] {
								errs.add(CodeRailCeiling, spath, "on project %q, %s is granted %q, which acts outside: the rails forbid it", project, who, grant)
							}
						}
					}
				}
			}
		}
	}
}
