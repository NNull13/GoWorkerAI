package workflows

import (
	"encoding/json"
	"slices"
	"strings"
)

// Risk fact levels, from the most to the least severe.
const (
	// RiskBlock facts are never approved automatically.
	RiskBlock = "block"
	// RiskRequire facts always need a person.
	RiskRequire = "require"
	// RiskElevated facts need a person under by_risk.
	RiskElevated = "elevated"
)

// Outcomes of the risk gate.
const (
	GateApprove        = "approve"
	GateHuman          = "human"
	GateRequestChanges = "request_changes"
)

// RailBlocked is the inbox reason of an approval whose change a rail blocks:
// only a person, with a written reason, can approve it.
const RailBlocked = "rail_blocked"

// Codes of the reasons a RiskDecision gives.
const (
	CodeRailsRequire    = "rails_require"
	CodeJudgeNeedsHuman = "judge_needs_human"
	CodeJudgeVerdict    = "judge_verdict"
	CodePolicyAlways    = "policy_always"
	CodeElevatedRisk    = "elevated_risk"
	CodeCheckNotPassed  = "check_not_passed"
	CodeUnconfined      = "unconfined"
	CodeAutonomyPaused  = "autonomy_paused"
)

// Judge verdicts and handoff fields the gate reads.
const (
	VerdictApprove   = "approve"
	FieldVerdict     = "verdict"
	FieldNeedsHuman  = "needs_human"
	FieldRiskReasons = "risk_reasons"
)

// RiskFact is one observation about a change that the rails rate.
type RiskFact struct {
	Level string `json:"level"`
	// Rule names the rail, such as paths.deny or secrets.
	Rule   string `json:"rule"`
	Detail string `json:"detail,omitempty"`
}

func (f RiskFact) String() string {
	if f.Detail == "" {
		return f.Level + " " + f.Rule
	}
	return f.Level + " " + f.Rule + ": " + f.Detail
}

// Judgement is what a judge step's typed handoff says about the change.
type Judgement struct {
	Verdict     string `json:"verdict"`
	NeedsHuman  bool   `json:"needs_human"`
	RiskReasons string `json:"risk_reasons,omitempty"`
}

// ReadJudgement reads the verdict, needs_human and risk_reasons fields of a
// typed handoff. A missing verdict reads as empty, which never approves.
func ReadJudgement(handoff string) Judgement {
	var fields struct {
		Verdict     string `json:"verdict"`
		NeedsHuman  bool   `json:"needs_human"`
		RiskReasons string `json:"risk_reasons"`
	}
	_ = json.Unmarshal([]byte(handoff), &fields)
	return Judgement{Verdict: fields.Verdict, NeedsHuman: fields.NeedsHuman, RiskReasons: fields.RiskReasons}
}

// RiskInput is everything the gate decision depends on.
type RiskInput struct {
	Policy string
	Facts  []RiskFact
	// Judge is nil when the approval step names no judge.
	Judge *Judgement
	// CheckPassed reports that a check passed on the reviewed workspace.
	CheckPassed bool
	// Confined reports that every agent step ran without network or effect
	// tools and the change stays inside the paths the edit steps touch.
	Confined bool
	// CanRevise reports that the gate can still send the work back.
	CanRevise bool
}

// RiskDecision is the outcome of the gate and the reasons a person would
// read: why the gate asks for a person, sends the work back, or fails.
type RiskDecision struct {
	Outcome string   `json:"outcome"`
	Why     []string `json:"why,omitempty"`
	// Codes holds the stable code of each Why entry, in the same order.
	Codes []string `json:"codes,omitempty"`
}

// Because adds a reason with its code.
func (d *RiskDecision) Because(code, why string) {
	d.Codes, d.Why = append(d.Codes, code), append(d.Why, why)
}

// decision builds an outcome whose reasons share one code.
func decision(outcome, code string, why ...string) RiskDecision {
	d := RiskDecision{Outcome: outcome}
	for _, w := range why {
		d.Because(code, w)
	}
	return d
}

// DecideRisk applies the gate precedence: a rails block is never approved
// automatically and goes back to the work while revisions remain, else waits
// for a person; rails that
// require a person, a judge that asks for one or does not approve, and the
// always policy go to a person; by_risk approves only a clean, checked
// change that its judge approves or, without a judge, a confined run; never
// approves everything the first three rules let through.
func DecideRisk(in RiskInput) RiskDecision {
	if blocks := factsAt(in.Facts, RiskBlock); len(blocks) > 0 {
		if in.CanRevise {
			return decision(GateRequestChanges, RailBlocked, blocks...)
		}
		return decision(GateHuman, RailBlocked, blocks...)
	}
	if required := factsAt(in.Facts, RiskRequire); len(required) > 0 {
		return decision(GateHuman, CodeRailsRequire, required...)
	}
	if j := in.Judge; j != nil {
		if j.NeedsHuman {
			why := "the judge asks for a person"
			if reasons := strings.TrimSpace(j.RiskReasons); reasons != "" {
				why += ": " + reasons
			}
			return decision(GateHuman, CodeJudgeNeedsHuman, why)
		}
		if j.Verdict != VerdictApprove {
			return decision(GateHuman, CodeJudgeVerdict, "the judge verdict is "+quoteVerdict(j.Verdict))
		}
	}
	switch in.Policy {
	case ApprovalNever:
		return RiskDecision{Outcome: GateApprove}
	case ApprovalByRisk:
	default:
		return decision(GateHuman, CodePolicyAlways, "the approval policy is "+ApprovalAlways)
	}
	d := decision(GateHuman, CodeElevatedRisk, factsAt(in.Facts, RiskElevated)...)
	if !in.CheckPassed {
		d.Because(CodeCheckNotPassed, "no check passed on the reviewed workspace")
	}
	if in.Judge == nil && !in.Confined {
		d.Because(CodeUnconfined, "no judge, and the run was not confined")
	}
	if len(d.Why) == 0 {
		d.Outcome = GateApprove
	}
	return d
}

func factsAt(facts []RiskFact, level string) []string {
	var out []string
	for _, f := range facts {
		if f.Level == level {
			out = append(out, f.String())
		}
	}
	return out
}

func quoteVerdict(v string) string {
	if v == "" {
		return "missing"
	}
	data, _ := json.Marshal(v)
	return string(data)
}

// GatePolicy returns the approval policy of an approval step: its own
// policy, else the effective rails approval policy.
func GatePolicy(cat Catalog, project, workflow string, step Step) string {
	if step.Policy != "" {
		return step.Policy
	}
	return EffectiveRails(cat, project, workflow).Approval.Policy
}

// StricterPolicy returns the stricter of two approval policies.
func StricterPolicy(a, b string) string {
	if approvalRank[b] < approvalRank[a] {
		return b
	}
	return a
}

// StricterRails combines the rails the risk gate and a delivery read from a
// and b: protected branch, path and secret lists are joined, each diff limit
// takes the lower one set, and integration needs both. The other fields come
// from a.
func StricterRails(a, b Rails) Rails {
	a.Git.ProtectedBranches = union(a.Git.ProtectedBranches, b.Git.ProtectedBranches)
	a.Git.Integrate = stricterIntegrate(a.Git.Integrate, b.Git.Integrate)
	a.Paths.Deny = union(a.Paths.Deny, b.Paths.Deny)
	a.Paths.RequireApproval = union(a.Paths.RequireApproval, b.Paths.RequireApproval)
	a.Secrets.Patterns = union(a.Secrets.Patterns, b.Secrets.Patterns)
	a.Diff.MaxLines = lowerLimit(a.Diff.MaxLines, b.Diff.MaxLines)
	a.Diff.RequireApprovalOverLines = lowerLimit(a.Diff.RequireApprovalOverLines, b.Diff.RequireApprovalOverLines)
	a.Diff.MaxDeletedFiles = lowerLimit(a.Diff.MaxDeletedFiles, b.Diff.MaxDeletedFiles)
	a.Budgets.ChildrenPerObjective = lowerLimit(a.Budgets.ChildrenPerObjective, b.Budgets.ChildrenPerObjective)
	a.Budgets.WakesPerObjective = lowerLimit(a.Budgets.WakesPerObjective, b.Budgets.WakesPerObjective)
	return a
}

// stricterIntegrate keeps the branches both rules allow, with the method of a
// and the check if either requires it. It returns nil when none is left.
func stricterIntegrate(a, b *IntegrateRule) *IntegrateRule {
	if a == nil || b == nil {
		return nil
	}
	rule := IntegrateRule{Method: a.Method, RequireCheck: a.RequireCheck || b.RequireCheck}
	for _, branch := range a.Into {
		if slices.Contains(b.Into, branch) {
			rule.Into = append(rule.Into, branch)
		}
	}
	if len(rule.Into) == 0 {
		return nil
	}
	return &rule
}

// lowerLimit returns the lower of two limits where zero means no limit.
func lowerLimit(a, b int) int {
	if a == 0 || (b != 0 && b < a) {
		return b
	}
	return a
}
