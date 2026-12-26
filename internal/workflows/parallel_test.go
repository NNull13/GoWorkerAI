package workflows

import (
	"slices"
	"testing"
	"time"
)

func branchCatalog() Catalog {
	return Catalog{
		Projects: map[string]Project{"repo": {}},
		Workflows: map[string]Workflow{"parallel": {
			ID: "parallel", Projects: []string{"repo"}, StartsFrom: "change", FreshSession: true,
			Inputs: []Input{{Name: "task", Type: InputString}},
			Rails:  Rails{Approval: ApprovalRails{Timeout: time.Hour}, Budgets: BudgetRails{TasksPerDay: 3}},
			Steps: []Step{
				{ID: "pick", Kind: StepDecision, Decision: &Decision{Paths: []Path{{Name: "big"}, {Name: ElsePath}}}},
				{ID: "a.b", Kind: StepParallel, In: Branch{"pick", "big"}, Parallel: []ParallelBranch{
					{Name: "c", Steps: []Step{{ID: "one", Kind: StepAgent}}},
					{Name: "c.d", Steps: []Step{{ID: "two", Kind: StepAgent}, {ID: "test", Kind: StepCheck}}},
				}},
				{ID: "a", Kind: StepParallel, Parallel: []ParallelBranch{{Name: "b.c", Steps: []Step{{ID: "three", Kind: StepAgent}}}}},
			},
		}},
	}
}

func TestFindWorkflow(t *testing.T) {
	t.Parallel()
	cat := branchCatalog()
	for _, tt := range []struct{ id, first string }{
		{"parallel", "pick"},
		{"parallel/parallel/a.b/c/C", "one"},
		{"parallel/parallel/a.b/c.d/Tests / regressions", "two"},
		{"parallel/parallel/a/b.c/", "three"},
		{"parallel/parallel/a.b/c", ""},
		{"parallel/parallel/a.b/other/C", ""},
		{"parallel/parallel/pick/big/C", ""},
		{"parallel/parallel/other/c/C", ""},
		{"parallel/other/a.b/c/C", ""},
		{"other/parallel/a.b/c/C", ""},
		{"parallel/", ""},
		{"", ""},
	} {
		flow, ok := cat.FindWorkflow(tt.id)
		if ok != (tt.first != "") || ok && (flow.ID != tt.id || flow.Steps[0].ID != tt.first) {
			t.Errorf("FindWorkflow(%q) = %+v, %v, want the workflow that starts with %q", tt.id, flow, ok, tt.first)
		}
	}
}

func TestBranchKeepsTheSettingsOfItsWorkflow(t *testing.T) {
	t.Parallel()
	const id = "parallel/parallel/a.b/c.d/D"
	cat := branchCatalog()
	branch, _ := cat.FindWorkflow(id)
	if branch.StartsFrom != "" || !branch.FreshSession || !branch.AllowsProject("repo") || len(branch.Inputs) != 1 {
		t.Errorf("branch = %+v", branch)
	}
	if got := EffectiveRails(cat, "repo", id).Approval.Timeout; got != time.Hour {
		t.Errorf("approval timeout = %s", got)
	}
	if got, want := BudgetLimits(cat, "repo", id), BudgetLimits(cat, "repo", "parallel"); len(got) != 1 || !slices.Equal(got, want) {
		t.Errorf("budgets = %+v, want those of the workflow, %+v", got, want)
	}
	if steps := cat.TaskWorkflow("repo", id).Steps; steps[0].Omitted || !steps[1].Omitted {
		t.Errorf("steps of a project without a check = %+v", steps)
	}
	if branch.Steps[1].Omitted {
		t.Error("the catalog changed")
	}
}

func TestAllSteps(t *testing.T) {
	t.Parallel()
	var ids []string
	for _, step := range branchCatalog().Workflows["parallel"].AllSteps() {
		ids = append(ids, step.ID)
	}
	if want := []string{"pick", "a.b", "one", "two", "test", "a", "three"}; !slices.Equal(ids, want) {
		t.Errorf("steps = %v, want %v", ids, want)
	}
}
