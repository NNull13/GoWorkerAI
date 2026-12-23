package archtest

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/eval"
)

// The eval cases are nested modules, which cannot be embedded: these tests read
// them from the checkout, like the rest of this package.
const evalCases = "../../evals/cases"

func TestEvalGoldenCasesFail(t *testing.T) {
	if testing.Short() {
		t.Skip("runs Go tests in fixtures")
	}
	cases, err := eval.Cases(evalCases)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 6 {
		t.Fatalf("got %d cases", len(cases))
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			if err := eval.CopyRepo(c, repo); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("go", "test", "./...")
			cmd.Dir = repo
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("fixture unexpectedly passed: %s", output)
			}
		})
	}
}

func TestEvalList(t *testing.T) {
	var out bytes.Buffer
	if err := eval.Run(t.Context(), nil, "", nil, []string{"list", "--cases", evalCases}, &out); err != nil {
		t.Fatal(err)
	}
	want := "comparison\nerror-check\nnil-map\noff-by-one\noverflow\nstring-trim\n"
	if out.String() != want {
		t.Fatalf("got %q", out.String())
	}
}
