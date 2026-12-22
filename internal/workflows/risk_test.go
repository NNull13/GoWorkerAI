package workflows

import (
	"reflect"
	"slices"
	"testing"
)

func TestDecideRisk(t *testing.T) {
	t.Parallel()
	block := RiskFact{Level: RiskBlock, Rule: "secrets", Detail: "AWS access key in a.go"}
	require := RiskFact{Level: RiskRequire, Rule: "paths.require_approval", Detail: "go.mod matches go.mod"}
	elevated := RiskFact{Level: RiskElevated, Rule: "dependencies", Detail: "go.mod"}
	approve := &Judgement{Verdict: VerdictApprove}
	for _, tt := range []struct {
		name    string
		in      RiskInput
		want    string
		wantWhy []string
	}{
		{"block goes back while revisions remain", RiskInput{Policy: ApprovalNever, Facts: []RiskFact{block, require}, Judge: approve, CheckPassed: true, CanRevise: true},
			GateRequestChanges, []string{"block secrets: AWS access key in a.go"}},
		{"block waits for a person once revisions are spent", RiskInput{Policy: ApprovalNever, Facts: []RiskFact{block}, Judge: approve, CheckPassed: true},
			GateHuman, []string{"block secrets: AWS access key in a.go"}},
		{"require needs a person even under never", RiskInput{Policy: ApprovalNever, Facts: []RiskFact{require}, Judge: approve, CanRevise: true},
			GateHuman, []string{"require paths.require_approval: go.mod matches go.mod"}},
		{"judge asks for a person", RiskInput{Policy: ApprovalNever, Judge: &Judgement{Verdict: VerdictApprove, NeedsHuman: true, RiskReasons: "auth change"}},
			GateHuman, []string{"the judge asks for a person: auth change"}},
		{"judge asks for changes", RiskInput{Policy: ApprovalByRisk, Judge: &Judgement{Verdict: "changes"}, CheckPassed: true, Confined: true},
			GateHuman, []string{`the judge verdict is "changes"`}},
		{"judge gave no verdict", RiskInput{Policy: ApprovalNever, Judge: &Judgement{}},
			GateHuman, []string{"the judge verdict is missing"}},
		{"always asks a person", RiskInput{Policy: ApprovalAlways, Judge: approve, CheckPassed: true, Confined: true},
			GateHuman, []string{"the approval policy is always"}},
		{"unknown policy asks a person", RiskInput{Judge: approve, CheckPassed: true},
			GateHuman, []string{"the approval policy is always"}},
		{"by_risk approves a judged, checked change", RiskInput{Policy: ApprovalByRisk, Judge: approve, CheckPassed: true},
			GateApprove, nil},
		{"by_risk approves a confined, checked run without a judge", RiskInput{Policy: ApprovalByRisk, CheckPassed: true, Confined: true},
			GateApprove, nil},
		{"by_risk without a judge needs confinement", RiskInput{Policy: ApprovalByRisk, CheckPassed: true},
			GateHuman, []string{"no judge, and the run was not confined"}},
		{"by_risk needs a passed check", RiskInput{Policy: ApprovalByRisk, Judge: approve},
			GateHuman, []string{"no check passed on the reviewed workspace"}},
		{"by_risk stops at elevated facts", RiskInput{Policy: ApprovalByRisk, Facts: []RiskFact{elevated}, Judge: approve, CheckPassed: true},
			GateHuman, []string{"elevated dependencies: go.mod"}},
		{"never ignores elevated facts and the check", RiskInput{Policy: ApprovalNever, Facts: []RiskFact{elevated}},
			GateApprove, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := DecideRisk(tt.in)
			if got.Outcome != tt.want || !slices.Equal(got.Why, tt.wantWhy) {
				t.Fatalf("DecideRisk = %+v, want %s %q", got, tt.want, tt.wantWhy)
			}
		})
	}
}

func TestReadJudgement(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, handoff string
		want          Judgement
	}{
		{"all fields", `{"verdict":"approve","needs_human":true,"risk_reasons":"schema"}`, Judgement{"approve", true, "schema"}},
		{"verdict only", `{"verdict":"changes"}`, Judgement{Verdict: "changes"}},
		{"not a handoff", `report text`, Judgement{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ReadJudgement(tt.handoff); got != tt.want {
				t.Fatalf("ReadJudgement = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestGatePolicyAndWidening(t *testing.T) {
	t.Parallel()
	catalog := func(railsPolicy, stepPolicy string) Catalog {
		return Catalog{
			Projects: map[string]Project{"repo": {ID: "repo"}},
			Workflows: map[string]Workflow{"demo": {ID: "demo", Projects: []string{"repo"},
				Rails: Rails{Approval: ApprovalRails{Policy: railsPolicy}},
				Steps: []Step{{ID: "gate", Kind: StepApproval, Policy: stepPolicy}}}},
		}
	}
	for _, tt := range []struct {
		name        string
		prior, next Catalog
		wantPolicy  string
		wantWidened []string
	}{
		{"default is by_risk", catalog("", ""), catalog("", ""), ApprovalByRisk, nil},
		{"step policy wins over rails", catalog("never", ""), catalog("never", "always"), ApprovalAlways, nil},
		{"less strict step policy is a widening", catalog("", "always"), catalog("", "never"), ApprovalNever,
			[]string{"rails/demo/repo/steps.gate.policy"}},
		{"rails widening reaches the gate", catalog("always", ""), catalog("by_risk", ""), ApprovalByRisk,
			[]string{"rails/demo/repo/approval.policy", "rails/demo/repo/steps.gate.policy"}},
		{"stricter is not a widening", catalog("", "never"), catalog("", "always"), ApprovalAlways, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gate := tt.next.Workflows["demo"].Steps[0]
			if got := GatePolicy(tt.next, "repo", "demo", gate); got != tt.wantPolicy {
				t.Fatalf("GatePolicy = %q, want %q", got, tt.wantPolicy)
			}
			if got := RailsWidened(tt.prior, tt.next); !slices.Equal(got, tt.wantWidened) {
				t.Fatalf("RailsWidened = %q, want %q", got, tt.wantWidened)
			}
		})
	}
}

func TestStricterPolicy(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ a, b, want string }{
		{ApprovalNever, ApprovalByRisk, ApprovalByRisk},
		{ApprovalByRisk, ApprovalAlways, ApprovalAlways},
		{ApprovalAlways, ApprovalNever, ApprovalAlways},
		{ApprovalNever, ApprovalNever, ApprovalNever},
	} {
		if got := StricterPolicy(tt.a, tt.b); got != tt.want {
			t.Errorf("StricterPolicy(%q, %q) = %q, want %q", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestStricterRails(t *testing.T) {
	t.Parallel()
	pinned := Rails{
		Approval: ApprovalRails{Policy: ApprovalNever},
		Paths:    PathRails{Deny: []string{".env*"}},
		Diff:     DiffRails{MaxLines: 100, MaxDeletedFiles: 5},
		Secrets:  SecretRails{Patterns: []string{SecretsBuiltin}},
	}
	active := Rails{
		Approval: ApprovalRails{Policy: ApprovalAlways},
		Paths:    PathRails{Deny: []string{"secrets/**"}, RequireApproval: []string{"go.mod"}},
		Diff:     DiffRails{MaxLines: 300, RequireApprovalOverLines: 50, MaxDeletedFiles: 2},
		Secrets:  SecretRails{Patterns: []string{`tok-[0-9]+`}},
	}
	got := StricterRails(pinned, active)
	want := Rails{
		Approval: ApprovalRails{Policy: ApprovalNever},
		Paths:    PathRails{Deny: []string{".env*", "secrets/**"}, RequireApproval: []string{"go.mod"}},
		Diff:     DiffRails{MaxLines: 100, RequireApprovalOverLines: 50, MaxDeletedFiles: 2},
		Secrets:  SecretRails{Patterns: []string{SecretsBuiltin, `tok-[0-9]+`}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("StricterRails = %+v, want %+v", got, want)
	}
}

func TestStricterRailsOnGit(t *testing.T) {
	t.Parallel()
	rule := func(method string, check bool, into ...string) *IntegrateRule {
		return &IntegrateRule{Into: into, Method: method, RequireCheck: check}
	}
	for _, tt := range []struct {
		name         string
		a, b, wanted *IntegrateRule
	}{
		{"only one side", rule(IntegrateMerge, true, "develop"), nil, nil},
		{"no common branch", rule(IntegrateMerge, true, "develop"), rule(IntegrateMerge, true, "next"), nil},
		{"common branches, either check, first method", rule(IntegrateSquash, false, "next", "develop"),
			rule(IntegrateMerge, true, "develop", "next", "other"), rule(IntegrateSquash, true, "next", "develop")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := StricterRails(Rails{Git: GitRails{ProtectedBranches: []string{"main"}, Integrate: tt.a}},
				Rails{Git: GitRails{ProtectedBranches: []string{"main", "release"}, Integrate: tt.b}})
			want := GitRails{ProtectedBranches: []string{"main", "release"}, Integrate: tt.wanted}
			if !reflect.DeepEqual(got.Git, want) {
				t.Fatalf("StricterRails git = %+v, want %+v", got.Git, want)
			}
		})
	}
}

func TestDecideRiskGivesACodePerReason(t *testing.T) {
	t.Parallel()
	block := RiskFact{Level: RiskBlock, Rule: "secrets"}
	for _, tt := range []struct {
		name string
		in   RiskInput
		want []string
	}{
		{"block", RiskInput{Facts: []RiskFact{block, block}}, []string{RailBlocked, RailBlocked}},
		{"required", RiskInput{Facts: []RiskFact{{Level: RiskRequire}}}, []string{CodeRailsRequire}},
		{"judge asks", RiskInput{Judge: &Judgement{NeedsHuman: true}}, []string{CodeJudgeNeedsHuman}},
		{"judge verdict", RiskInput{Judge: &Judgement{}}, []string{CodeJudgeVerdict}},
		{"always", RiskInput{Policy: ApprovalAlways}, []string{CodePolicyAlways}},
		{"by risk", RiskInput{Policy: ApprovalByRisk, Facts: []RiskFact{{Level: RiskElevated}}}, []string{CodeElevatedRisk, CodeCheckNotPassed, CodeUnconfined}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := DecideRisk(tt.in); !slices.Equal(got.Codes, tt.want) || len(got.Why) != len(got.Codes) {
				t.Errorf("DecideRisk = %+v, want codes %q", got, tt.want)
			}
		})
	}
}
