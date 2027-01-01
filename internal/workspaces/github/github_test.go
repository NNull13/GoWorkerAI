//go:build unix

package github

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/clitest"
	"github.com/NNull13/GoWorkerAI/v2/internal/workspaces"
)

// fakeCLI puts a gh in the PATH that writes down its arguments and its input,
// and then runs body. It returns what it wrote down.
func fakeCLI(t *testing.T, body string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	clitest.Write(t, filepath.Join(dir, "gh"), `printf '%s\n' "$@" >> '`+log+"'\ncat >> '"+log+"'\n"+body)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
}

func TestFindLeavesForksOut(t *testing.T) {
	calls := fakeCLI(t, `echo '[{"number":1,"isCrossRepository":true},{"number":2,"url":"https://git.test/o/r/pull/2","headRefName":"work","headRefOid":"abc","isDraft":true,"state":"OPEN"}]'`)
	pr, err := PullRequests{}.Find(t.Context(), t.TempDir(), "work")
	if err != nil || pr == nil || pr.Number != 2 || !pr.Draft || pr.Commit != "abc" || pr.State != workspaces.PullRequestOpen {
		t.Fatalf("pull request = %+v: %v", pr, err)
	}
	if !strings.Contains(calls(), "--head\nwork\n") {
		t.Errorf("calls = %q", calls())
	}
	fakeCLI(t, `echo '[]'`)
	if pr, err := (PullRequests{}).Find(t.Context(), t.TempDir(), "work"); pr != nil || err != nil {
		t.Errorf("without any = %+v: %v", pr, err)
	}
}

func TestViewTakesOnlyPullRequests(t *testing.T) {
	calls := fakeCLI(t, `echo '{"number":7,"state":"MERGED","statusCheckRollup":[{"status":"COMPLETED","conclusion":"SUCCESS"},{"status":"IN_PROGRESS"}]}'`)
	for _, ref := range []string{"7", "#7", " https://git.test/o/r/pull/7 "} {
		pr, err := PullRequests{}.View(t.Context(), t.TempDir(), ref)
		if err != nil || pr.Number != 7 || pr.State != "merged" || pr.Checks != workspaces.ChecksPending {
			t.Errorf("%q = %+v: %v", ref, pr, err)
		}
	}
	before := calls()
	for _, ref := range []string{"", "--web", "main", "http://git.test/o/r/pull/7", "https://git.test/o/r"} {
		if _, err := (PullRequests{}).View(t.Context(), t.TempDir(), ref); err == nil {
			t.Errorf("%q was read", ref)
		}
		if err := (PullRequests{}).Ready(t.Context(), t.TempDir(), ref); err == nil {
			t.Errorf("%q was changed", ref)
		}
	}
	if calls() != before {
		t.Error("gh got a name that is not a pull request")
	}
}

func TestOpenPassesTextsAsTheyAre(t *testing.T) {
	calls := fakeCLI(t, "")
	err := PullRequests{}.Open(t.Context(), t.TempDir(), workspaces.PullRequest{Title: "--web", Body: "one\n$(two)", Branch: "work", Into: "main", Draft: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "pr\ncreate\n--head=work\n--base=main\n--title=--web\n--body-file=-\n--draft\none\n$(two)"; calls() != want {
		t.Errorf("calls = %q, want %q", calls(), want)
	}
}

func TestReadySaysWhatFailed(t *testing.T) {
	calls := fakeCLI(t, "echo 'not  signed in' >&2; exit 4")
	if err := (PullRequests{}).Ready(t.Context(), t.TempDir(), "#3"); err == nil || err.Error() != "gh pr ready failed: not signed in" {
		t.Errorf("error = %v", err)
	}
	if calls() != "pr\nready\n3\n" {
		t.Errorf("calls = %q", calls())
	}
	t.Setenv("PATH", t.TempDir())
	if err := (PullRequests{}).Ready(t.Context(), t.TempDir(), "3"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("without gh: %v", err)
	}
}

func TestStateOfChecks(t *testing.T) {
	t.Parallel()
	done := func(conclusion string) check { return check{Status: "COMPLETED", Conclusion: conclusion} }
	for _, tt := range []struct {
		name   string
		checks []check
		want   string
	}{
		{"none", nil, ""},
		{"passed", []check{done("SUCCESS"), done("SKIPPED"), {State: "SUCCESS"}}, workspaces.ChecksPassed},
		{"running", []check{{Status: "QUEUED"}, done("SUCCESS")}, workspaces.ChecksPending},
		{"failed", []check{{State: "PENDING"}, done("TIMED_OUT")}, workspaces.ChecksFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := stateOf(tt.checks); got != tt.want {
				t.Errorf("state = %q, want %q", got, tt.want)
			}
		})
	}
}
