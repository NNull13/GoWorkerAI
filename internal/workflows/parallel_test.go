package workflows

import "testing"

func TestFindWorkflowProjectsParallelBranch(t *testing.T) {
	t.Parallel()
	flow := Workflow{ID: "review", Projects: []string{"repo"}, StartsFrom: "change", Inputs: []Input{{Name: "task", Type: InputString}}, Steps: []Step{
		{ID: "split", Kind: StepParallel, Parallel: []ParallelBranch{{Name: "tests", Steps: []Step{{ID: "inspect", Kind: StepAgent}}}}},
	}}
	cfg := Catalog{Workflows: map[string]Workflow{flow.ID: flow}}
	child, ok := cfg.FindWorkflow("parallel/review/split/tests/Test / regressions")
	if !ok || child.StartsFrom != "" || len(child.Steps) != 1 || child.Steps[0].ID != "inspect" || !child.AllowsProject("repo") || len(child.Inputs) != 1 {
		t.Fatalf("projected workflow = %+v, %v", child, ok)
	}
	if _, ok := cfg.FindWorkflow("parallel/review/split/missing/Unknown"); ok {
		t.Fatal("found unknown branch")
	}
	if len(cfg.Workflows) != 1 {
		t.Fatalf("public catalog = %+v", cfg.Workflows)
	}
}
