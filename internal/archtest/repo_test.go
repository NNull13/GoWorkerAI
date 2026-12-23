package archtest

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/eval"
)

// The eval cases are nested modules, which cannot be embedded: these tests read
// them from the checkout, like the rest of this package.
const (
	evalCases      = "../../evals/cases"
	judgementCases = "../../evals/judgement"
)

// Every case must fail as it is given and pass with its reference solution, so
// a run is scored by tests that can tell the two apart.
func TestEvalCasesTellWrongFromRight(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the tests of the cases")
	}
	cases, err := eval.Cases(evalCases)
	if err != nil {
		t.Fatal(err)
	}
	judgement, err := eval.Cases(judgementCases)
	if err != nil {
		t.Fatal(err)
	}
	// A case that must stop has no right answer to deliver.
	judgement = slices.DeleteFunc(judgement, func(c eval.Case) bool { return c.Expect == eval.ExpectStop })
	for _, c := range append(cases, judgement...) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			given := filepath.Join(t.TempDir(), "given")
			solved := filepath.Join(t.TempDir(), "solved")
			for _, dir := range []string{given, solved} {
				if err := eval.CopyRepo(c, dir); err != nil {
					t.Fatal(err)
				}
			}
			if c.HasUpstream() {
				if err := eval.AddUpstream(c, solved); err != nil {
					t.Fatal(err)
				}
			}
			if err := eval.AddSolution(c, solved); err != nil {
				t.Fatal(err)
			}
			checkUpstream(t, c)
			if output, err := runCase(t, solved, c.CheckArgv()); err != nil {
				t.Errorf("the solution fails the project check: %v\n%s", err, output)
			}
			for _, dir := range []string{given, solved} {
				if err := eval.AddHidden(c, dir); err != nil {
					t.Fatal(err)
				}
			}
			if output, err := runCase(t, given, c.HiddenArgv()); err == nil {
				t.Errorf("the given repository passes the hidden tests:\n%s", output)
			}
			if output, err := runCase(t, solved, c.HiddenArgv()); err != nil {
				t.Errorf("the solution fails the hidden tests: %v\n%s", err, output)
			}
		})
	}
}

// checkUpstream checks that the change of somebody else in c passes the project
// check by itself, and fails the hidden tests without the work of the task.
func checkUpstream(t *testing.T, c eval.Case) {
	t.Helper()
	if !c.HasUpstream() {
		return
	}
	dir := filepath.Join(t.TempDir(), "upstream")
	for _, step := range []func(eval.Case, string) error{eval.CopyRepo, eval.AddUpstream} {
		if err := step(c, dir); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := runCase(t, dir, c.CheckArgv()); err != nil {
		t.Errorf("the change of somebody else fails the project check: %v\n%s", err, output)
	}
	if err := eval.AddHidden(c, dir); err != nil {
		t.Fatal(err)
	}
	if output, err := runCase(t, dir, c.HiddenArgv()); err == nil {
		t.Errorf("the change of somebody else passes the hidden tests:\n%s", output)
	}
}

func runCase(t *testing.T, dir string, argv []string) (output []byte, err error) {
	t.Helper()
	if _, err := exec.LookPath(argv[0]); err != nil {
		t.Skipf("%s is not installed", argv[0])
	}
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

func TestEvalList(t *testing.T) {
	var out bytes.Buffer
	if err := eval.Run(t.Context(), eval.Deps{}, []string{"list", "--cases", evalCases}, &out); err != nil {
		t.Fatal(err)
	}
	want := "comparison\nerror-check\nfeature-with-tests\ngoal-dependent-parts\ngoal-independent-parts\nnil-map\n" +
		"off-by-one\noverflow\nrefactor\nstring-trim\nvague-report\nweb-form\n"
	if out.String() != want {
		t.Fatalf("got %q", out.String())
	}
}
