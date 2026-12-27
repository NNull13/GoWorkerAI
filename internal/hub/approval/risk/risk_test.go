package risk

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/NNull13/GoWorkerAI/v2/internal/hub/patch"
	"github.com/NNull13/GoWorkerAI/v2/internal/workflows"
)

func patchOf(name string, added ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1 +1,%d @@\n-old\n", name, name, name, name, len(added))
	for _, line := range added {
		b.WriteString("+" + line + "\n")
	}
	return b.String()
}

const cleanPatch = "diff --git a/internal/app/app.go b/internal/app/app.go\n--- a/internal/app/app.go\n+++ b/internal/app/app.go\n@@ -1 +1 @@\n-old\n+new\n"

func renamePatch(from, to string) string {
	return "diff --git a/" + from + " b/" + to + "\nsimilarity index 100%\nrename from " + from + "\nrename to " + to + "\n"
}

// TestFactsAtTheLimits checks that a limit allows what is exactly at it
// and acts on one more.
func TestFactsAtTheLimits(t *testing.T) {
	t.Parallel()
	rails := workflows.ResolveRails(workflows.Rails{
		Diff: workflows.DiffRails{MaxLines: 4, RequireApprovalOverLines: 2, MaxDeletedFiles: 1},
	})
	deleted := func(names ...string) string {
		var b strings.Builder
		for _, name := range names {
			b.WriteString("diff --git a/" + name + " b/" + name + "\ndeleted file mode 100644\n--- a/" + name + "\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n")
		}
		return b.String()
	}
	for _, tt := range []struct {
		name, diff string
		want       []string
	}{
		{"at the approval limit", patchOf("a.go", "x"), nil},
		{"over the approval limit", patchOf("a.go", "x", "y"), []string{"require diff.require_approval_over_lines: 3 changed lines, more than 2"}},
		{"at the line limit", patchOf("a.go", "x", "y", "z"), []string{"require diff.require_approval_over_lines: 4 changed lines, more than 2"}},
		{"over the line limit", patchOf("a.go", "x", "y", "z", "w"), []string{
			"block diff.max_lines: 5 changed lines, more than 4",
			"require diff.require_approval_over_lines: 5 changed lines, more than 2"}},
		{"at the deleted files limit", deleted("a.go"), nil},
		{"moved files are not deleted", renamePatch("a.go", "x/a.go") + renamePatch("b.go", "x/b.go") + deleted("c.go"), nil},
		{"over the deleted files limit", deleted("a.go", "b.go"), []string{"block diff.max_deleted_files: 2 deleted files, more than 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, f := range Facts(rails, patch.Parse([]byte(tt.diff))) {
				got = append(got, f.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("facts = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMatchPath(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		pattern, name string
		want          bool
	}{
		{".github/workflows/**", ".github/workflows/ci.yml", true},
		{".github/workflows/**", ".github/dependabot.yml", false},
		{"**/*.pem", "certs/dev/key.pem", true},
		{"**/*.pem", "key.pem", true},
		{".env*", ".env.local", true},
		{".env*", "config/.env", true},
		{"internal/storage/**", "internal/storage/sqlite/store.go", true},
		{"internal/storage/**", "internal/storagex/a.go", false},
		{"go.mod", "tools/go.mod", true},
		{"docs/*.md", "docs/sub/a.md", false},
	} {
		if got := matchPath(tt.pattern, tt.name); got != tt.want {
			t.Errorf("matchPath(%q, %q) = %v, want %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}

func TestFacts(t *testing.T) {
	t.Parallel()
	limits := workflows.ResolveRails(workflows.Rails{
		Paths:   workflows.PathRails{RequireApproval: []string{"internal/storage/**"}},
		Diff:    workflows.DiffRails{MaxLines: 3, RequireApprovalOverLines: 1, MaxDeletedFiles: 1},
		Secrets: workflows.SecretRails{Patterns: []string{`internal-[0-9]{6}`}},
	})
	accented := workflows.ResolveRails(workflows.Rails{Paths: workflows.PathRails{RequireApproval: []string{"docs/caf\u00e9.md"}}})
	for _, tt := range []struct {
		name, diff string
		rails      workflows.Rails
		want       []string
	}{
		{"clean", cleanPatch, workflows.DefaultRails(), nil},
		{"empty", "", workflows.DefaultRails(), []string{"elevated diff: the change is empty"}},
		{"unreadable", "changed", workflows.DefaultRails(), []string{"require diff: the change could not be read as a patch"}},
		{"denied path", patchOf(".github/workflows/ci.yml", "x"), workflows.DefaultRails(),
			[]string{"block paths.deny: .github/workflows/ci.yml matches .github/workflows/**"}},
		{"builtin secret", patchOf("a.go", `key := "AKIAABCDEFGHIJKLMNOP"`), workflows.DefaultRails(),
			[]string{"block secrets: AWS access key in a.go"}},
		{"private key", patchOf("a.txt", "-----BEGIN RSA PRIVATE KEY-----"), workflows.DefaultRails(),
			[]string{"block secrets: private key in a.txt"}},
		{"rename out of a denied path", renamePatch(".github/workflows/ci.yml", "ci.yml"), workflows.DefaultRails(),
			[]string{"block paths.deny: .github/workflows/ci.yml matches .github/workflows/**"}},
		{"rename into a denied path", renamePatch("ci.yml", ".github/workflows/ci.yml"), workflows.DefaultRails(),
			[]string{"block paths.deny: .github/workflows/ci.yml matches .github/workflows/**"}},
		{"quoted path with an accent", "diff --git \"a/docs/caf\\303\\251.md\" \"b/docs/caf\\303\\251.md\"\n--- \"a/docs/caf\\303\\251.md\"\n+++ \"b/docs/caf\\303\\251.md\"\n@@ -1 +1 @@\n-a\n+b\n", accented,
			[]string{"require paths.require_approval: docs/caf\u00e9.md matches docs/caf\u00e9.md"}},
		{"mode change only", "diff --git a/internal/storage/run.sh b/internal/storage/run.sh\nold mode 100644\nnew mode 100755\n", limits,
			[]string{"require paths.require_approval: internal/storage/run.sh matches internal/storage/**"}},
		{"dependency manifest", patchOf("go.mod", "require x v1"), workflows.DefaultRails(),
			[]string{"elevated dependencies: go.mod"}},
		{"limits and custom secret", patchOf("internal/storage/db.go", "a", "b", "token internal-123456"), limits, []string{
			"block secrets: secret pattern \"internal-[0-9]{6}\" in internal/storage/db.go",
			"block diff.max_lines: 4 changed lines, more than 3",
			"require paths.require_approval: internal/storage/db.go matches internal/storage/**",
			"require diff.require_approval_over_lines: 4 changed lines, more than 1",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, f := range Facts(tt.rails, patch.Parse([]byte(tt.diff))) {
				got = append(got, f.String())
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("facts = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDeniedTouchSeesBranches(t *testing.T) {
	t.Parallel()
	edit := workflows.Step{ID: "edit", Kind: workflows.StepAgent, Profile: "dev", Context: &workflows.StepContext{Touches: []string{"secrets/key"}}}
	read := workflows.Step{ID: "read", Kind: workflows.StepAgent, Profile: "dev"}
	cat := workflows.Catalog{
		Rails:    workflows.Rails{Paths: workflows.PathRails{Deny: []string{"secrets/**"}}},
		Profiles: map[string]workflows.Profile{"dev": {Access: workflows.AccessEdit}},
		Workflows: map[string]workflows.Workflow{"demo": {ID: "demo", Steps: []workflows.Step{{ID: "both", Kind: workflows.StepParallel,
			Parallel: []workflows.ParallelBranch{{Name: "left", Steps: []workflows.Step{edit}}, {Name: "right", Steps: []workflows.Step{read}}}}}}},
	}
	for workflow, want := range map[string]bool{"demo": true, "parallel/demo/both/left/Left": true, "parallel/demo/both/right/Right": false} {
		if touch, _, denied := DeniedTouch(cat, workflow, "repo", nil); denied != want {
			t.Errorf("DeniedTouch(%s) = %q, %v, want %v", workflow, touch, denied, want)
		}
	}
}

// A change with many small facts must not hide the one that blocks it, wherever its file comes.
func TestFactsKeepTheMostSerious(t *testing.T) {
	t.Parallel()
	var change patch.Change
	for i := range 2 * maxFacts {
		change.Files = append(change.Files, patch.File{Path: fmt.Sprintf("apps/%02d/package.json", i), Added: []string{"{}"}})
	}
	change.Files = append(change.Files, patch.File{Path: "web/.env.local", Added: []string{"KEY=1"}},
		patch.File{Path: "web/key.go", Added: []string{"-----BEGIN PRIVATE KEY-----"}})
	change.Added = 1000
	rails := workflows.DefaultRails()
	rails.Diff.MaxLines = 100
	facts := Facts(rails, change)
	if len(facts) != maxFacts {
		t.Errorf("%d facts, want %d", len(facts), maxFacts)
	}
	for i, rule := range []string{"paths.deny", "secrets", "diff.max_lines"} {
		if facts[i].Level != workflows.RiskBlock || facts[i].Rule != rule {
			t.Errorf("fact %d is %+v, want %s to block", i, facts[i], rule)
		}
	}
}
